# Shared control-plane LB via Neutron LBaaS v2 (dual-path)

**Date:** 2026-07-03
**Status:** Approved design, pending implementation plan

## Context

The control-plane load balancer is created by `OTCClusterReconciler.reconcileControlPlaneLoadBalancer`
via `pkg/cloud/services/networking/loadbalancer.go`. Both the `shared` and `dedicated`
branches currently call the **dedicated ELB v3** API (`openstack/elb/v3/*`, client
`openstack.NewELBV3`, endpoint `/v3/{project}/elb/loadbalancers`).

The `shared` branch is broken on eu-de: it POSTs to v3 with `guaranteed:false`, which the
eu-de v3 endpoint rejects with `SYS.0400 "'guaranteed' is invalid, the valid value is [true]"`.
eu-de's v3 ELB is dedicated-only. A real shared/classic load balancer is the **Neutron
LBaaS v2** product (`/v2.0/lbaas/...`, SDK `openstack/networking/v2/extensions/lbaas_v2/*`,
client `openstack.NewELBV2`), authorized by the `elb_adm` system role now assigned to the
controller's IAM group (`hack/terraform/dev-credentials`). The `dedicated` branch
(`guaranteed:true`) is accepted by v3 and works.

Verified empirically 2026-07-03: with `elb_adm` granted, the reconcile clears
VPCReady/SubnetsReady/SecurityGroupsReady and the LB call is no longer the Neutron 403;
it now fails only on the v3 `guaranteed` payload bug.

## Goals

- Create the shared control-plane LB against the Neutron LBaaS v2 API so `type: shared` works on eu-de.
- Keep the working dedicated ELB v3 path; select by `OTCCluster.Spec.ControlPlaneLoadBalancer.Type`.
- Preserve the existing idempotent, requeue-based, adopt-on-retry reconcile behavior.

## Non-goals

- No change to the dedicated v3 path's behavior beyond removing the dead shared branch from its create function.
- No kube-vip / EIP-only endpoint work (tracked separately).
- No new LB features (L7, TLS termination, multiple listeners) — TCP:6443 only, as today.

## Key behavioral difference: v2 is serialized through PENDING_UPDATE

Classic Neutron LBaaS v2 transitions the load balancer to `provisioning_status=PENDING_UPDATE`
after **every** child mutation (create/delete of listener, pool, monitor, member) and rejects
the next mutation until the LB returns to `ACTIVE`. The v3 path only waits for `ACTIVE` once
(after LB create). Therefore the shared path must wait for `ACTIVE` **between every step**,
including member add/remove in the machine controller and every delete in teardown.

## Architecture

Parallel v2 implementation with type dispatch — no interface abstraction. The reconcile is a
stateful requeue flow that persists resource IDs to status between steps and gates on
`provisioning_status`; this does not fit cleanly behind a single interface method, and with
only two backends an interface is over-abstraction. v2 twins mirror the existing free
functions and reuse the existing result/status types.

### 1. Client wiring — `pkg/cloud/client.go`

Add a second ELB client alongside the existing v3 one:

```go
LoadBalancer   *golangsdk.ServiceClient // v3 (dedicated), existing
LoadBalancerV2 *golangsdk.ServiceClient // v2 (shared), new: openstack.NewELBV2
```

Both are built at client construction. `NewELBV2` failure is fatal to client init, same as `NewELBV3` today.

### 2. Service layer — new file `pkg/cloud/services/networking/loadbalancer_shared.go`

v2 twins using `openstack/networking/v2/extensions/lbaas_v2/{loadbalancers,listeners,pools,monitors}`,
returning the existing `LoadBalancer` result struct (ID/ProvisioningStatus/VIPAddress/VIPPortID):

- `CreateSharedControlPlaneLB(client, name, neutronSubnetID string) (LoadBalancer, error)`
  — v2 `loadbalancers.CreateOpts{Name: name, VipSubnetID: neutronSubnetID}`. **No EIP inline.**
- `GetSharedLoadBalancer(client, id)` — v2 `loadbalancers.Get`, for provisioning polling.
- `FindSharedLoadBalancerByName(client, name)` — v2 list + name match, for adopt-on-retry.
- `CreateSharedListener(client, lbID, name)` — v2 `listeners.CreateOpts{Protocol: TCP, ProtocolPort: 6443, LoadbalancerID: lbID}`.
- `CreateSharedPool(client, listenerID, name)` — v2 `pools.CreateOpts{Protocol: TCP, LBMethod: ROUND_ROBIN, ListenerID: listenerID}`.
- `CreateSharedHealthMonitor(client, poolID)` — v2 `monitors.CreateOpts{Type: TCP, Delay: 5, Timeout: 3, MaxRetries: 3, PoolID: poolID}`.
- `RegisterSharedPoolMember(client, poolID, address, neutronSubnetID)` — v2 `members.CreateOpts{Address, ProtocolPort: 6443, SubnetID: neutronSubnetID}`.
- `FindSharedListenerByLB`, `FindSharedPoolByLB`, `FindSharedHealthMonitorByPool`, `FindSharedPoolMemberByAddress` — v2 adopt helpers.
- `DeleteSharedHealthMonitor/PoolMember/Pool/Listener/LoadBalancer` — v2, 404-tolerant (reuse `isNotFoundOTCError`).

EIP association reuses the existing `AssociateEIP(client, eipID, portID)` (floatingip.go) to bind the
control-plane EIP to the LB's `VIPPortID` after the LB is ACTIVE.

`loadbalancer.go` changes: remove the `sharedLBCreateOpts` type and the `else` (shared) branch from
`CreateControlPlaneLB`, and drop its `dedicated bool` parameter — the function becomes v3/dedicated-only
(always `guaranteed:true`). Update the single call site in `reconcileControlPlaneLoadBalancer` (v3 path).

### 3. Cluster controller — `internal/controller/otccluster_controller.go`

Dispatch on `otcCluster.Spec.ControlPlaneLoadBalancer.Type` (empty → `shared`):

- `dedicated` → existing `reconcileControlPlaneLoadBalancer` (v3), unchanged.
- `shared` → new `reconcileControlPlaneLoadBalancerShared` (v2). Steps, each preceded by a
  `waitActiveOrRequeue` gate that returns `RequeueAfter: 15s` when `provisioning_status != ACTIVE`:
  1. Create/adopt LB → persist `ID`, `VIPPortID`.
  2. `AssociateEIP(ControlPlaneFIP.ID, lbStatus.VIPPortID)`.
  3. Create/adopt listener → persist `ListenerID`.
  4. Create/adopt pool → persist `PoolID`.
  5. Create/adopt health monitor → persist `MonitorID`.

  Reuses the current adopt-on-retry + `persistNetworkStatus` + re-read-lbStatus pattern verbatim.
  Field mapping: `neutronSubnetID` from `GetSubnetNeutronIDs` maps to v2 `VipSubnetID` (the IPv4
  neutron subnet id, not the VPC subnet id).

`spec.controlPlaneEndpoint` continues to be set to the EIP address (line ~247), unchanged — the
EIP is bound to the LB VIP port for the shared path, so the endpoint remains correct.

### 4. Machine controller — `internal/controller/otcmachine_controller.go`

Member registration (`~L475-496`) branches by LB type (from new `LoadBalancerStatus.Type`):
shared uses `RegisterSharedPoolMember` / `FindSharedPoolMemberByAddress` via the v2 client and
requeues if the LB is not ACTIVE before adding the member. Dedicated path unchanged.

### 5. API — `api/v1beta1` `LoadBalancerStatus`

Add `Type string` to `LoadBalancerStatus` so the machine controller (and delete path) can select
the correct client/functions without re-reading the spec. Populated when the LB is created.
Run `make manifests generate` after the field addition.

### 6. Delete — `reconcileDelete` (`~L885-904`)

Shared path tears down monitor → member(s) → pool → listener → LB, each followed by a
wait-for-ACTIVE (v2 serializes deletes too). Best-effort / orphan-tolerant and 404-tolerant,
matching current behavior; LB delete remains a fatal-if-failing step per existing doctrine.
Dedicated path unchanged.

## Error handling

- Per-step `provisioning_status != ACTIVE` → `RequeueAfter: 15s` (not an error), matching current LB polling.
- EIP bound to a different port (`AssociateEIPIfFree` returns false) → requeue; the old CP frees it on deletion.
- OTC 404 on delete → tolerated via `isNotFoundOTCError`.
- Credentials never logged (unchanged).

## Testing

- Unit tests in `loadbalancer_shared_test.go` mirroring `loadbalancer_test.go`: a fake OTC ELB v2
  HTTP server asserts create/find/delete request shapes and the ACTIVE-gating requeue logic.
- Live E2E: apply `config/samples/test-cp-cluster-elb-3cp.yaml` (`type: shared`) and confirm the LB
  reaches ACTIVE, listener/pool/monitor/members form, and the control plane comes up behind the EIP.
  This creates real, billable OTC resources.

## Rollout / verification order

1. Service layer + client wiring + unit tests (no live cost).
2. Controller dispatch + status field + `make manifests generate`.
3. Live E2E on the shared sample.

## Open considerations (resolved)

- Default `Type == ""` → `shared` (per CLAUDE.md "shared is decided").
- `LoadBalancerStatus.Type` added so the machine/delete paths pick the right client.
