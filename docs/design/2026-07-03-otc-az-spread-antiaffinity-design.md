# OTC AZ Spread — Subnet-per-AZ Correlation + Soft Anti-Affinity Design

**Date:** 2026-07-03
**Status:** Approved design — pending implementation plan
**Backlog:** `docs/BACKLOG.md` P0 (subnet-per-AZ correlation, ECS anti-affinity)

## Goal

Make the provider's AZ-spread claim real for HA clusters: place each machine's
NIC on a subnet matching its resolved availability zone (when AZ-scoped subnets
are declared), and keep replicas of the same pool off the same physical host via
OTC ECS (Nova) server groups with a best-effort anti-affinity policy.

## Background

The failure-domain path already resolves a machine's AZ from
`Machine.Spec.FailureDomain` (stamped by KCP/MachineDeployment spreading),
falling back to `OTCMachine.Spec.AvailabilityZone`
(`pkg/cloud/services/compute/image.go:53`, applied at `instance.go:117`). Two
gaps remain (see `docs/BACKLOG.md`):

1. The machine reconcile always attaches `Status.Network.Subnets[0]`
   (`internal/controller/otcmachine_controller.go:352`, and again for LB member
   registration at `:513`), regardless of the machine's AZ.
2. Nothing prevents OTC from co-locating same-pool replicas on one host — there
   is no server-group / scheduler-hint logic anywhere.

### OTC subnet reality (decided scope)

Unlike AWS, an **OTC VPC subnet is region-wide**: its `availability_zone` is
advisory and an ECS instance in any AZ can attach to it. The only hard
AZ-locked resource is the root EVS volume, which OTC auto-creates in the
instance's AZ. Therefore machines already spread across AZs correctly on the
single default subnet today. This design does **not** auto-create per-AZ
subnets; it only **correlates** a machine to a matching subnet *when the user
has declared AZ-scoped subnets*, preserving today's single-subnet behavior
exactly when they have not.

## Non-Goals

- Auto-creating one subnet per failure domain (correlate-only was chosen).
- Hard anti-affinity or per-pool configurable policy. Soft (best-effort) only;
  a cluster/template opt-out field is deferred.
- Regrouping or rescheduling already-running machines. Grouping is applied at
  instance-create time only.
- Changes to control-plane LB AZ handling (tracked separately in the backlog).

## Architecture

Two independent, composable changes plus one status field.

### 1. Subnet-per-AZ correlation

Two **exported** helpers in `pkg/cloud/services/compute` (exported because
`internal/controller` calls them across the package boundary):

```go
// SelectSubnetForAZ returns the subnet whose AvailabilityZone matches az.
// Falls back to subnets[0] when az is empty or no subnet matches (the caller
// logs the fallback). Returns a zero SubnetSpec only when subnets is empty.
func SelectSubnetForAZ(subnets []infrav1.SubnetSpec, az string) infrav1.SubnetSpec

// ResolveAvailabilityZone is the existing resolveAvailabilityZone, renamed to
// exported so the controller can compute the AZ once and reuse it for subnet
// selection. instance.go's internal call site and image_test.go update to the
// new name.
func ResolveAvailabilityZone(machineFailureDomain *string, specAZ string) string
```

- The controller computes `resolvedAZ := compute.ResolveAvailabilityZone(...)`
  once, then `subnet := compute.SelectSubnetForAZ(Status.Network.Subnets, resolvedAZ)`.
- Both `Subnets[0]` call sites in `otcmachine_controller.go` (NIC attach at
  `:352`; LB pool-member subnet at `:513`) use the selected subnet. The NIC path
  sets `ReconcileInstanceInput.SubnetID = subnet.ID` (no new create-signature
  churn beyond the `ServerGroupID` field below); the LB path resolves the
  selected subnet's neutron IDs as it does today.
- The default auto-created subnet has `AvailabilityZone == ""`, so it never
  matches a real AZ → fall back to `subnets[0]` → **behavior identical to
  today** for single-subnet clusters.
- No API change. No new user-facing field.

### 2. Soft anti-affinity via ECS (Nova) server groups

New service file `pkg/cloud/services/compute/servergroup.go` using the Nova v2
client (`cloud.Client.Compute`) and
`openstack/compute/v2/extensions/servergroups`:

```go
// FindOrCreateServerGroup returns the ID of the server group named `name`,
// creating it with the soft-anti-affinity policy if absent. Idempotent by name.
func FindOrCreateServerGroup(client *cloud.Client, name string) (string, error)

// DeleteServerGroupsByPrefix best-effort deletes every server group whose name
// starts with prefix (used for cluster teardown: prefix "<cluster>-").
// 404-tolerant; returns the first non-404 error encountered after attempting all.
func DeleteServerGroupsByPrefix(client *cloud.Client, prefix string) error
```

Implementation notes:

- `servergroups.List(client.Compute)` takes **no filter** — list all, then match
  `Name` / `strings.HasPrefix(Name, prefix)` in Go.
- Create with `servergroups.CreateOpts{Name: name, Policies: []string{"soft-anti-affinity"}}`.
- Guard `client == nil || client.Compute == nil` (mirrors the LB service preamble).

**Group naming**, derived from CAPI labels on the owner `Machine`:

| Owner | Label | Group name |
|---|---|---|
| Control plane | `cluster.x-k8s.io/control-plane` present | `<cluster>-control-plane` |
| Worker pool | `cluster.x-k8s.io/deployment-name=<md>` | `<cluster>-md-<md>` |
| Standalone (neither) | — | no group, no scheduler hint |

```go
// serverGroupNameForMachine returns the server-group name for the owner Machine,
// or "" when the machine belongs to no pool (standalone → no anti-affinity).
func serverGroupNameForMachine(clusterName string, machine *clusterv1.Machine) string
```

```go
// ServerGroupNameForMachine returns the server-group name for the owner Machine,
// or "" when the machine belongs to no pool (standalone → no anti-affinity).
func ServerGroupNameForMachine(clusterName string, machine *clusterv1.Machine) string
```

`<cluster>` is the **CAPI `Cluster.Name`** — the same value the teardown prefix
`"<cluster>-"` is built from (`OTCCluster.reconcileDelete` uses
`clusterScope.Cluster.Name`, the machine path uses `machineScope.Cluster.Name`).
Both sides MUST use the CAPI Cluster name, not the OTCCluster object name, or
teardown will miss the groups. A group of one (standalone machine) is pointless,
so those get no hint. Exported for the same cross-package reason as above.

### 3. API change

One field on `OTCMachineStatus` (observability + skip re-lookup on requeue):

```go
// ServerGroupID is the OTC ECS (Nova) server group this instance was placed in
// for anti-affinity, when the machine belongs to a pool. Empty for standalone
// machines. Set once at create time.
// +optional
ServerGroupID *string `json:"serverGroupID,omitempty"`
```

Regenerate CRDs/deepcopy via `make manifests generate` (do not hand-edit
generated files, per `AGENTS.md`).

## Data Flow (machine create)

In `otcmachine_controller.go`, before `SubmitInstanceCreate`:

```
resolvedAZ = compute.ResolveAvailabilityZone(Machine.Spec.FailureDomain, spec.AvailabilityZone)
subnet     = compute.SelectSubnetForAZ(Status.Network.Subnets, resolvedAZ)   // NIC + LB member

if Status.ServerGroupID == nil:
    name = compute.ServerGroupNameForMachine(Cluster.Name, Machine)
    if name != "":
        id = FindOrCreateServerGroup(client, name)   // error → return, requeue
        Status.ServerGroupID = &id                   // persist before submit
groupID = deref(Status.ServerGroupID)                // "" when standalone

SubmitInstanceCreate(..., subnetID, groupID)          // sets SchedulerHints.Group when groupID != ""
```

`compute.SubmitInstanceCreate` / `ReconcileInstanceInput` gains a
`ServerGroupID string` input; when non-empty it sets
`cloudservers.CreateOpts.SchedulerHints = &cloudservers.SchedulerHints{Group: groupID}`.

## Teardown

`OTCCluster.reconcileDelete` calls `DeleteServerGroupsByPrefix(client, "<cluster>-")`
as a **best-effort** step (log + continue on error), placed after the machine
instances are gone. CAPI deletes `Machine`/`OTCMachine` objects (and thus the
ECS instances) before deleting the `OTCCluster`, so the groups are empty by the
time this runs. Empty server groups are non-billable, so a leaked group is
harmless — consistent with the other orphan-tolerant teardown steps.

## Error Handling (sad paths)

| Case | Behavior |
|---|---|
| `FindOrCreateServerGroup` fails | Return error → requeue. Instance is **not yet** submitted, so nothing leaks; the create retries next reconcile. No silent loss of anti-affinity. |
| Concurrent creates double-create a group (≤5 parallel machines in a pool both see an empty list) | Benign for soft policy — worst case one machine isn't co-grouped. The orphan is free and swept by prefix on teardown. Documented, not guarded. |
| Machine's AZ has no matching subnet | Fall back to `subnets[0]` and log the mismatch (visible, non-fatal). |
| Teardown group delete fails | Log + continue (empty groups non-billable). |

## Testing

**Unit (httptest fake Nova, same pattern as `loadbalancer_shared_test.go`):**
- `selectSubnetForAZ`: match / no-match→first / empty list / empty az→first.
- `serverGroupNameForMachine`: CP label / deployment label / neither→"".
- `FindOrCreateServerGroup`: list-empty→create (asserts `soft-anti-affinity` in
  the POST body); list-hit→reuse (no POST); nil-client guard.
- `DeleteServerGroupsByPrefix`: deletes only prefix matches; 404-tolerant;
  returns first non-404 error.

**E2E / validation gate (real OTC — the P0 backlog item):**
- Bring up 3 control-plane nodes with `OTCCluster.Spec.FailureDomains:
  [eu-de-01, eu-de-02, eu-de-03]` and no per-template `availabilityZone`.
- Assert the 3 ECS instances report **distinct** `OS-EXT-SRV-ATTR:host` and
  **distinct** AZ.
- Update `config/samples/test-cp-cluster-elb-3cp.yaml` to actually spread
  (it currently pins all three to `eu-de-01`).

## Open Risk — `soft-anti-affinity` acceptance

OTC ECS groups have historically supported only the hard `anti-affinity`
policy; `soft-anti-affinity` is a Nova concept whose availability on OTC eu-de
is **unverified**. The E2E gate must confirm the create is accepted. If OTC
rejects `soft-anti-affinity`:

- **Fallback A (preferred):** use hard `anti-affinity` and change the create-fail
  handling — a create that fails for host exhaustion must be surfaced as a
  terminal/again-retryable condition rather than a hard loop, and the group
  policy must be documented as capacity-bounded.
- **Fallback B:** drop the scheduler hint entirely and rely on AZ spread alone
  for HA (subnet correlation still lands).

This decision is deferred to the validation result and must be raised with the
maintainer before the fallback path is implemented.

## Files Touched (summary)

- `api/v1beta1/otcmachine_types.go` — add `Status.ServerGroupID`.
- `api/v1beta1/zz_generated.deepcopy.go`, `config/crd/bases/*otcmachines*.yaml` —
  regenerated (`make manifests generate`).
- `pkg/cloud/services/compute/image.go` — add `SelectSubnetForAZ`; rename
  `resolveAvailabilityZone` → `ResolveAvailabilityZone` (update `image_test.go`).
- `pkg/cloud/services/compute/servergroup.go` — new: find-or-create + delete-by-prefix.
- `pkg/cloud/services/compute/instance.go` — thread `ServerGroupID` into `CreateOpts.SchedulerHints`.
- `internal/controller/otcmachine_controller.go` — subnet selection + group resolve/persist.
- `internal/controller/otccluster_controller.go` — teardown `DeleteServerGroupsByPrefix`.
- Tests: `pkg/cloud/services/compute/*_test.go`.
- `config/samples/test-cp-cluster-elb-3cp.yaml` — spread across AZs.
- `docs/BACKLOG.md` — tick the P0 items as landed.
