# OTCCluster Status Conditions — Design

**Date:** 2026-06-23
**Status:** Approved (design); implementation pending

## Goal

Surface each infrastructure provisioning stage (VPC, subnets, security groups,
NAT gateway, control-plane load balancer) as a Kubernetes status condition on
`OTCCluster`, plus a summary `Ready` condition, so operators can see *what* is
provisioned and *why* a cluster is stuck via `kubectl get/describe otccluster`.

## Background / current state

- `OTCClusterStatus.Conditions` is already typed `[]metav1.Condition`
  (k8s-native condition type).
- Only **one** condition is set today: `NATGatewayReady`, and only on the
  provisioning-timeout *failure* path, via a hand-rolled replace-or-append loop
  in `setNATGatewayTimeoutCondition` (`otccluster_controller.go`). There are no
  positive or in-progress conditions anywhere.
- `Status.Ready` (bool) is the only success signal; it flips `true` at the end
  of a fully successful reconcile once `ControlPlaneEndpoint.Host` is set.
- `reconcileNormal` proceeds in clear stages: VPC → Subnets → SecurityGroups →
  KeyPair → ControlPlaneFIP → ControlPlaneLoadBalancer → NATGateway → KCP
  certSANs → Ready. The FIP/NAT/LB sub-reconcilers each call `Status().Patch`
  incrementally (single-shot durability + stale-pointer re-reads); the trailing
  `Status().Patch` in `reconcileNormal` persists the rest, but it is **not**
  reached on early error/requeue returns.

## Approach

Use apimachinery `k8s.io/apimachinery/pkg/api/meta`:
`meta.SetStatusCondition(&otcCluster.Status.Conditions, cond)` and
`meta.FindStatusCondition`. Idempotent; manages `LastTransitionTime` and
`ObservedGeneration`. The existing hand-rolled `NATGatewayReady` loop is
replaced with `meta.SetStatusCondition`, preserving the `ProvisioningTimeout`
short-circuit semantics.

**Rejected alternatives:**
- CAPI `sigs.k8s.io/cluster-api/util/conditions` (v1.7.8) operates on the
  deprecated `clusterv1.Condition` type (with `Severity`), not
  `metav1.Condition`. Adopting it would force changing the field type and fight
  the existing schema. The v1beta2 metav1-based helpers are not in v1.7.8.
- A generalized hand-rolled condition manager — reinvents
  `meta.SetStatusCondition`.

## Condition set

Condition `Type` and `Reason` values are defined as exported string constants in
`api/v1beta1` (e.g. `ConditionVPCReady = "VPCReady"`).

| Condition `Type` | True when | False `Reason`(s) | Emitted |
|---|---|---|---|
| `VPCReady` | `ReconcileVPC` succeeded | `ReconcileFailed` | always |
| `SubnetsReady` | `ReconcileSubnets` succeeded | `ReconcileFailed` | always |
| `SecurityGroupsReady` | `ReconcileSecurityGroups` succeeded | `ReconcileFailed` | always |
| `NATGatewayReady` | SNAT path fully reconciled | `Provisioning`, `ProvisioningTimeout` | only when `!Spec.Network.SkipNATGateway` |
| `ControlPlaneLoadBalancerReady` | LB ACTIVE + listener/pool/monitor set | `Provisioning`, `ReconcileFailed` | only when `Spec.ControlPlaneLoadBalancer.Enabled` |
| `Ready` (summary) | all *active* per-resource conditions are True | `<FirstFailingStageType>` | always |

**Reason value semantics:**
- `ReconcileFailed` — the OTC API call for that stage returned an error.
- `Provisioning` — resource accepted by OTC but not yet ACTIVE (the reconcile
  requeued); for NAT this corresponds to the existing not-yet-ACTIVE requeue.
- `ProvisioningTimeout` — terminal stuck state (existing NAT semantics:
  ERROR / PENDING_CREATE past the 10-minute timeout). Keep verbatim — the
  reconcile's short-circuit guard matches on this exact reason string.
- Summary `Ready` False reason is the `Type` of the first per-resource
  condition that is not True (e.g. `SubnetsReady`), so the failing stage is
  named without parsing messages.

**Disabled/skipped stages are omitted entirely** (no condition row), and the
summary `Ready` aggregation only considers conditions that are present. This
keeps status reflecting only what the controller is actually managing.

## Persistence mechanism

Per-resource conditions are set inline:
- True immediately after the stage's reconcile call succeeds.
- False (with `Reason` and the error string as `Message`) on failure, just
  before the stage's early return.

To make a False condition durable on the early-return paths (which today bypass
the trailing patch), convert the trailing `Status().Patch` at the end of
`reconcileNormal` into a **deferred** patch using a named return error:

```go
func (r *OTCClusterReconciler) reconcileNormal(ctx context.Context, clusterScope *scope.ClusterScope) (res ctrl.Result, reterr error) {
    otcCluster := clusterScope.OTCCluster
    // ... finalizer handling ...
    beforeMutation := otcCluster.DeepCopy()
    defer func() {
        if err := r.Status().Patch(ctx, otcCluster, client.MergeFrom(beforeMutation)); err != nil && reterr == nil {
            res = ctrl.Result{}
            reterr = fmt.Errorf("failed to patch status: %w", err)
        }
    }()
    // ... stages set conditions, return early on error/requeue ...
}
```

Notes:
- The closure captures the `beforeMutation` *variable*, so it observes the
  reassignment at the existing "advance the snapshot" line after the core
  network patch. The diff is computed against that snapshot; fields already
  persisted by inner patches are re-sent harmlessly.
- `MergeFrom` (non-optimistic) sends no `resourceVersion`, so it will not 409
  against the inner FIP/NAT/LB patches.
- The existing explicit final `Status().Patch` call is removed (replaced by the
  deferred one). The existing mid-reconcile core-network patch and the
  inner-sub-reconciler patches stay unchanged.
- The summary `Ready` condition is computed and set just before the function
  returns on the success path (after all active stages are True). On error
  returns the per-resource False condition is what carries the signal; the
  summary is recomputed on the next reconcile.

A small helper centralizes the summary computation:

```go
// setReadyCondition sets the summary Ready condition from the currently present
// per-resource conditions. Ready=True iff every per-resource condition (those
// actually emitted this reconcile) is True; otherwise False with Reason set to
// the Type of the first non-True condition.
func setReadyCondition(otcCluster *infrav1.OTCCluster) { ... }
```

## Observability extras

Add kubebuilder printer columns on the `OTCCluster` type so the CLI is useful:

```go
// +kubebuilder:printcolumn:name="Ready",type=boolean,JSONPath=`.status.ready`
// +kubebuilder:printcolumn:name="Endpoint",type=string,JSONPath=`.status.controlPlaneEndpoint.host`
```

Conditions are visible via `kubectl describe otccluster`. Regenerate CRDs with
`make manifests generate`.

## Testing

- **envtest** (extend `internal/controller/otccluster_controller_test.go`):
  drive a reconcile and assert that the expected per-resource conditions appear
  with the correct `Status`/`Reason`. (Full OTC calls are not exercised in
  envtest; assert the conditions reachable without live OTC — at minimum the
  failure/early-stage conditions and the aggregation behavior.)
- **unit** (pure): `setReadyCondition` — all-true → `Ready` True; one false →
  `Ready` False with `Reason` = the failing stage's `Type`; inactive
  (absent) stages are ignored.

## Out of scope (YAGNI)

- Conditions on `OTCMachine`.
- Conditions for the control-plane FIP and SSH keypair stages (not part of the
  VPC/subnet/NAT/LB ask).
- Migrating to CAPI v1beta2 condition tooling.
- Deriving the `Status.Ready` bool from conditions — the bool remains the CAPI
  infra-contract field, set as it is today; the `Ready` condition is the
  human-facing aggregate mirror.
