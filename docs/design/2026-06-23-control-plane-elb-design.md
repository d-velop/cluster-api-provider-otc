# Control-Plane ELB Endpoint — Design

**Date:** 2026-06-23
**Status:** Approved (brainstorm)
**Milestone:** Front the control-plane API with an OTC dedicated ELB instead of a single node EIP — single CP first.

## Goal

Make the workload-cluster API server reachable through an OTC **dedicated Load Balancer (ELB v3)** instead of an Elastic IP bound directly to one control-plane node. The control-plane endpoint becomes the LB's public address; control-plane nodes are registered as backend pool members on `:6443`.

This is the first increment toward HA control planes. It is scoped to **one CP node behind the LB** to de-risk the ELB plumbing; scaling to 3 CP nodes is a later milestone and requires no further design once membership registration works.

**Done when:** with the ELB toggle on, a 1-CP cluster comes up on real OTC, the API server is reachable through the LB's EIP (workers join, `kubectl` works via the generated kubeconfig), and `kubectl delete cluster` tears down the LB + EIP cleanly.

## Non-goals

- Multi-CP HA / surviving CP node loss (next milestone — this lays the groundwork).
- Private (internal-only) LB. The k3d management cluster is off-cloud, so the endpoint must be internet-reachable → public, EIP-bound LB.
- Replacing the existing EIP-on-node path. It stays the default; ELB is opt-in (see below).
- Configurable LB flavor/AZ/algorithm via the API. Sensible defaults now (YAGNI); add fields when a need appears.
- Shared/classic ELB (v2). The pinned SDK (`gophertelekomcloud v0.9.5`) ships only `openstack/elb/v3` (dedicated).

## Background — current control-plane endpoint

`OTCCluster` reconcile today (`internal/controller/otccluster_controller.go`):
- `reconcileControlPlaneFIP` allocates a cluster-scoped EIP → `Status.Network.ControlPlaneFIP`.
- `spec.controlPlaneEndpoint.Host` is set to that EIP address (unless an operator set it manually).
- The OTCMachine controller associates that EIP to the CP node's primary port when the node is ACTIVE, and re-associates it to the new node during a KCP rolling update.

That model cannot front more than one CP node (an EIP binds to a single port). The ELB replaces the node-binding with a load balancer whose VIP carries the EIP and whose pool holds the CP nodes.

## Approach — opt-in dedicated ELB, machine-registered membership

A spec toggle selects ELB vs the proven EIP-on-node path; both coexist. The **OTCCluster** controller owns the LB and its sub-resources; the **OTCMachine** controller registers/deregisters each CP node as a pool member (mirroring how it associates the EIP today). The endpoint-setting code is unchanged — the endpoint host stays `ControlPlaneFIP.Address`; the EIP simply fronts the LB instead of a node.

## API surface

### Spec (`api/v1beta1/otccluster_types.go`)

```go
// ControlPlaneLoadBalancerSpec configures an OTC dedicated ELB as the
// control-plane endpoint instead of an EIP bound to a single CP node.
type ControlPlaneLoadBalancerSpec struct {
	// Enabled fronts the control plane with a dedicated ELB. When false (the
	// default), the control-plane endpoint is an EIP associated directly to
	// the control-plane node.
	// +optional
	Enabled bool `json:"enabled,omitempty"`
}
```

Add to `OTCClusterSpec`:
```go
	// ControlPlaneLoadBalancer optionally fronts the control plane with a
	// dedicated ELB. +optional
	ControlPlaneLoadBalancer *ControlPlaneLoadBalancerSpec `json:"controlPlaneLoadBalancer,omitempty"`
```

A nil pointer or `Enabled: false` keeps today's behavior exactly.

### Status (`api/v1beta1/otccluster_types.go`)

```go
// LoadBalancerStatus records the OTC dedicated ELB fronting the control plane.
type LoadBalancerStatus struct {
	ID         string `json:"id,omitempty"`
	ListenerID string `json:"listenerID,omitempty"`
	PoolID     string `json:"poolID,omitempty"`
	MonitorID  string `json:"monitorID,omitempty"`
	VIPAddress string `json:"vipAddress,omitempty"`
	VIPPortID  string `json:"vipPortID,omitempty"`
}
```

Add `ControlPlaneLoadBalancer *LoadBalancerStatus` to `NetworkStatus`. The bound EIP reuses the existing `ControlPlaneFIP` field. Add `PoolMemberID *string` to `OTCMachineStatus` for the CP member.

Run `make manifests generate` after — never hand-edit generated files.

## Components

### `pkg/cloud/services/networking/loadbalancer.go` (new)

Idempotent create/find/delete wrappers over `openstack/elb/v3`, following the existing `natgateway.go` shape (create returns IDs; find-by-name for recovery; 404-tolerant delete). Functions:

- `CreateLoadBalancer(client, name, vpcID, vipSubnetID string, azs []string, eipID string) (LoadBalancer, error)` — `loadbalancers.Create` with `VpcID`, `VipSubnetCidrID: vipSubnetID`, `AvailabilityZoneList: azs`, `PublicIpIDs: []string{eipID}` (binds the cluster EIP at creation). `L4Flavor` omitted (elastic default); if OTC rejects the create requiring a flavor, fall back to `flavors.List` and pick the smallest l4 flavor — tracked as the one implementation-time unknown.
- `FindLoadBalancerByName`, `GetLoadBalancer` — recovery + status polling (LB provisioning is async; poll `provisioning_status == ACTIVE`).
- `CreateListener(client, lbID, name string) (id string, error)` — `listeners.Create`, `Protocol: TCP`, `ProtocolPort: 6443`.
- `CreatePool(client, listenerID, name string) (id string, error)` — `pools.Create`, `Protocol: TCP`, `LBMethod: ROUND_ROBIN`, bound to the listener.
- `CreateHealthMonitor(client, poolID string) (id string, error)` — `monitors.Create`, `Type: TCP`, `Delay: 5`, `Timeout: 3`, `MaxRetries: 3`.
- `RegisterPoolMember(client, poolID, address, subnetID string, port int) (id string, error)` — `members.Create`, `Address`, `ProtocolPort: 6443`, `SubnetID: subnetID`.
- `DeregisterPoolMember(client, poolID, memberID string) error` — `members.Delete`, 404-tolerant.
- `DeleteHealthMonitor`/`DeletePool`/`DeleteListener`/`DeleteLoadBalancer` — 404-tolerant.

The OTC client already exposes the ELB service client, or add one to `pkg/cloud/client.go` (`openstack.NewELBV3`) alongside the existing service clients — verified at implementation time.

### OTCCluster controller — `reconcileControlPlaneLoadBalancer` (new step)

Gated on `Spec.ControlPlaneLoadBalancer != nil && .Enabled`. Runs after `reconcileControlPlaneFIP` (which allocates the EIP) and after subnets exist. Single-shot, persist-each-ID-immediately (the NAT-gateway pattern — write the LB ID to status before creating sub-resources so a crash never double-creates):

1. LB absent → `CreateLoadBalancer` (VIP in CP subnet, AZ from the cluster's CP machine AZ or region default `eu-de-01`, EIP bound via `PublicIpIDs`); persist `Status.Network.ControlPlaneLoadBalancer.{ID,VIPAddress,VIPPortID}`. Requeue until `ACTIVE`.
2. Listener absent → `CreateListener`; persist `ListenerID`.
3. Pool absent → `CreatePool`; persist `PoolID`.
4. Monitor absent → `CreateHealthMonitor`; persist `MonitorID`.

The endpoint code is unchanged: `spec.controlPlaneEndpoint.Host` stays the `ControlPlaneFIP.Address`, which now routes to the LB VIP. When the toggle is off, this step is skipped entirely.

**Security group:** add an ingress rule to the control-plane SG allowing TCP `:6443` from OTC's load-balancer health-check source range `100.125.0.0/16` (in addition to the existing `:6443` ingress), so the LB health monitor and forwarded traffic reach the node. Added in the SG reconcile only when the toggle is on.

### OTCMachine controller — CP pool membership

In `reconcileNormal`, for a control-plane machine that is ACTIVE, **when the cluster's ELB toggle is on** (read from `OTCCluster.Spec.ControlPlaneLoadBalancer` + `Status.Network.ControlPlaneLoadBalancer.PoolID`):
- If `Status.PoolMemberID` is unset: `RegisterPoolMember(poolID, internalIP, cpSubnetID, 6443)`, persist `Status.PoolMemberID`. Persist-before-is-not-needed since member create is idempotent by (pool,address); but persist immediately after for clean deregister.
- **Skip** the EIP-to-node association block (the EIP is on the LB).

When the toggle is off, the existing EIP-association path runs unchanged. `reconcileDelete` deregisters the member (`Status.PoolMemberID`) before removing the finalizer, 404-tolerant.

## Delete path (OTCCluster `reconcileDelete`)

Order, all 404-tolerant, each logging `"continuing — orphan in OTC"` on failure (the NAT pattern), so one stuck resource never blocks freeing the rest:
1. (CP members are removed by the OTCMachine delete, which CAPI runs before the cluster delete.)
2. monitor → pool → listener → load balancer.
3. release the control-plane EIP (existing code) — now unbinds from the LB rather than a node.

(OTC v3 also supports cascade LB delete; explicit ordered deletes are used to match the rest of the codebase and give precise orphan logging.)

## Error handling

- LB provisioning is async; reconcile requeues (~15s) until `provisioning_status == ACTIVE`, like the ECS create poll.
- Each sub-resource create is single-shot guarded by its persisted status ID, so concurrent/retried reconciles never duplicate.
- Find-by-name recovery for the LB (and pool members by address) closes the create-succeeded-but-status-lost gap, as with the NAT gateway and EIP.

## Testing

- **Unit (`networking`):** pure-ish builders — assert `CreateLoadBalancer`/`CreateListener`/`CreatePool`/`CreateHealthMonitor`/`RegisterPoolMember` populate the SDK CreateOpts with the expected protocol/port/algorithm/subnet/EIP fields. httptest-backed where a wrapper does a GET (LB status poll), matching the `GetCreateJob` test style.
- **Controller (envtest):** with the toggle **off**, OTCCluster/OTCMachine behavior is byte-for-byte unchanged (regression guard). With the toggle **on** and a fake LB status, the endpoint derives from `ControlPlaneFIP.Address` and the CP machine path takes the membership branch (not the EIP branch).
- **Real-OTC acceptance (the done-when gate):** a 1-CP cluster with `controlPlaneLoadBalancer.enabled: true` reaches `Running`; `kubectl --kubeconfig <workload> get nodes` works through the LB EIP; worker joins; `kubectl delete cluster` removes the LB, listener, pool, monitor, member, and EIP (verify via console / read-only inventory). A new `config/samples/test-cp-cluster-elb.yaml` (the existing sample + the toggle) drives it.

## Files touched

- `api/v1beta1/otccluster_types.go` — `ControlPlaneLoadBalancerSpec`, `LoadBalancerStatus`, `NetworkStatus.ControlPlaneLoadBalancer`.
- `api/v1beta1/otcmachine_types.go` — `OTCMachineStatus.PoolMemberID`.
- `api/v1beta1/zz_generated.deepcopy.go`, `config/crd/bases/*` — regenerated.
- `pkg/cloud/client.go` — ELB v3 service client (if not already present).
- `pkg/cloud/services/networking/loadbalancer.go` (+ `_test.go`) — new ELB service.
- `internal/controller/otccluster_controller.go` — `reconcileControlPlaneLoadBalancer`, SG health-check rule, delete path.
- `internal/controller/otcmachine_controller.go` — CP pool-membership register/deregister, gated on the toggle.
- `config/samples/test-cp-cluster-elb.yaml` — opt-in sample.
- `hack/terraform/dev-credentials/iam.tf` — add `elb:*` (or scoped `elb:loadbalancers:*` etc.) so the dev role can manage ELB resources.

## Risks

- **L4 flavor requirement.** Dedicated ELB may reject creation without an `l4_flavor_id` in some regions/projects. Mitigation: omit first; on failure, `flavors.List` and select the smallest l4 flavor. Decided at implementation against the real API.
- **`vip_subnet_cidr_id` vs `elb_virsubnet_ids` semantics (RESOLVED — follow terraform).** OTC distinguishes the IPv4 VIP subnet from the LB's attached network. Per terraform-provider-opentelekomcloud `lb_loadbalancer_v3`: `vip_subnet_cidr_id` = the subnet's **neutron_subnet_id**, `elb_virsubnet_ids` = the subnet's **neutron_network_id**; an ELB pool member's `subnet_cidr_id` = **neutron_subnet_id**. NONE of these is the VPC subnet id. Resolved via a `GetSubnetNeutronIDs` helper (same `getSubnet` lookup the NAT gateway uses for `neutron_network_id`). This is the same OTC id distinction that left NAT gateways stuck in PENDING_CREATE — mirror the terraform provider, not generic OpenStack/Neutron-LBaaS conventions.
- **Health-check SG range.** If `100.125.0.0/16` is wrong for the region, the monitor reports the member DOWN and the LB blackholes traffic. Verified in the acceptance run (member health + `kubectl` reachability).
- **IAM scope.** Mirrors the NAT 500: ELB create may need broad `elb:*` (and possibly `vpc:*` already granted). Surface the raw error body on failure, as `CreateNATGateway` does.
