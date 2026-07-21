# §5 Architecture Refactor — Design

Date: 2026-07-07
Source: `docs/review-2026-07-05.md` §5 ("Architecture & maintainability") and §7 item 4.

## Goal

Move the LB/NAT/instance orchestration out of the controllers into
`pkg/cloud/services` behind a real seam, replace the hand-rolled status
persistence with CAPI's `patch.Helper`, delete the KCP certSAN patching if a
live run proves it redundant, and retire all four `nolint:gocyclo` markers plus
the `pkg/cloud` import-shadowing exclusion in `.golangci.yml`. Behavior is
preserved throughout — the only intentional behavior change is the certSAN
deletion, and it is gated on live proof.

## Decisions (settled with the operator)

1. **certSAN**: live-verify first (paid run #1), delete only on proof.
2. **Scope**: cluster controller extraction + `patch.Helper` + LB backend
   interface + machine-controller extraction. Small ride-alongs included;
   IAM client cache, steady-state churn early-exit, SG-membership redesign,
   and docs drift stay in the backlog.
3. **Verification**: full live e2e (paid run #2) after the refactor lands, in
   addition to the certSAN run.
4. **Seam**: domain service structs over the scope, tested via the repo's
   proven `golangsdk` + `httptest` fake-OTC pattern. No mock generation. One
   small interface only where duplication actually exists (`lbBackend`).

## Phasing

Each phase is a separately reviewable, gate-passing unit
(`make build && go vet ./... && gofmt -l . && make test && make lint`).

- **Phase 0** — certSAN live-verify (paid run #1).
- **Phase 1** — conditions move to `api/v1beta1` + `patch.Helper` on the scopes.
- **Phase 2** — `networking.Service`: FIP/NAT/LB orchestration + `DeleteNetwork`.
- **Phase 3** — `lbBackend`: one LB state machine over v2/v3 backends.
- **Phase 4** — machine controller: ECS lifecycle into `compute.Service`.
- **Phase 5** — lint cleanup + ride-alongs.
- **Phase 6** — final live e2e (paid run #2).

## Phase 0 — certSAN live-verify

Hypothesis (review §5): kubeadm automatically includes
`ClusterConfiguration.controlPlaneEndpoint` in the apiserver serving-cert SANs,
and KCP populates that field from `Cluster.spec.controlPlaneEndpoint`, which
this provider publishes *before* flipping `Status.Ready`. If true, the
provider's `patchKubeadmControlPlaneCertSANs` (~150 lines including the
settled-gate, bug #1's nil-guard, cross-controller RBAC on
`kubeadmcontrolplanes`) is redundant.

Procedure:

1. Build a dev image from a temporary branch with the
   `patchKubeadmControlPlaneCertSANs` call skipped (call-site commented, not
   deleted — the branch is throwaway).
2. Provision the default sample (shared LB / NAT / 1 CP + 1 worker) per
   `.claude/skills/verify/SKILL.md`.
3. Proof of redundancy — ALL of:
   - CAPI's generated kubeconfig targets the control-plane endpoint (EIP);
     `kubectl` against it succeeds, which already fails on a missing SAN.
   - `openssl s_client -connect <endpoint>:6443` SAN dump lists the endpoint
     host (for the record).
   - The worker joins; no perpetual KCP rollout (the settled-gate hazard the
     current code works around).
4. Teardown + leak check as usual.

Outcome A (proven redundant): the refactor deletes the patch function, its
call-site gate in `reconcileNormal`, the KCP RBAC verbs, and the related
tests. Outcome B (SAN missing): keep the code, document in code and
`docs/review-2026-07-05.md` §5 exactly why kubeadm's built-in SAN is
insufficient on OTC, and carry it through the refactor unchanged.

**Outcome (2026-07-07): A — proven redundant.** Live run `certsan0707`
(patching disabled): apiserver cert SANs included the EIP
(`IP Address:164.30.17.89`) via kubeadm's built-in controlPlaneEndpoint
handling; `kubectl` over the EIP passed TLS; worker joined; KCP stable at
1/1 ready/updated (no rollout churn); clean teardown, zero leaks.
Task 8 executes the deletion.

## Phase 1 — conditions + `patch.Helper` foundation

**Conditions move.** Services must set per-resource conditions
(`NATGatewayReady`, `ControlPlaneLoadBalancerReady`, `ProvisioningTimeout`
reasons, …), but the helpers live in `internal/controller/conditions.go`,
which `pkg/cloud` cannot import without a cycle. `SetCondition` / a find
helper move to `api/v1beta1/conditions.go` (the API package already owns the
condition type constants; it stays dependency-free). The `setReadyCondition`
summary logic stays controller-side — Ready aggregation is the controller's
job. `internal/controller` keeps thin wrappers or call sites are updated
mechanically.

**`patch.Helper` on the scopes.**

- `ClusterScope` gains a `*patch.Helper` (CAPI `util/patch`), created in
  `NewClusterScope`, plus:
  - `PatchObject(ctx) error` — persist spec+status now and refresh the
    helper's baseline;
  - `Close(ctx) error` — final persist.
- The controller's snapshot choreography (`beforeMutation := DeepCopy()`,
  deferred `Status().Patch(..., MergeFrom(beforeMutation))`, mid-function
  snapshot reassignment) collapses to one `defer` running
  `setReadyCondition(otcCluster)` then `clusterScope.Close(ctx)`. Semantics
  stay non-optimistic merge-patch, matching today's `MergeFrom` behavior.
- The six `persist*Status` helpers (`persistFIPStatus`, `persistNATEIPStatus`,
  `persistNATGatewaySubnetStatus`, `persistNATGatewayIDStatus`,
  `persistNATCreationAttemptStatus`, `persistSNATRuleIDStatus`) and the
  explicit `persistNetworkStatus` disappear: code mutates `Status` in memory
  and calls `PatchObject(ctx)` at exactly the durability points that exist
  today — immediately after learning an EIP/NAT/SNAT/LB identifier and before
  the next non-idempotent cloud call. The pointer-re-read-after-patch trap
  (the documented ELB.8907 409-loop cause) disappears because the helper owns
  its baseline.
- `MachineScope` gets the same treatment; `Status.JobID` persistence points
  become `PatchObject` calls.

## Phase 2 — `networking.Service`

```go
// pkg/cloud/services/networking
type Service struct {
    scope *scope.ClusterScope
}
func NewService(s *scope.ClusterScope) *Service
```

Moves in from `otccluster_controller.go`, behavior-preserving (ordering
comments and OTC-quirk knowledge move verbatim):

- `ReconcileControlPlaneFIP` (with its immediate persist).
- `ReconcileNATGateway` + the NAT timeout condition logic.
- `ReconcileControlPlaneLB` (both paths; single state machine arrives in
  Phase 3 — Phase 2 may move the two existing machines as-is if that keeps
  the diff reviewable).
- `DeleteNetwork` — the whole teardown: server groups → SGs → NAT
  (SNAT rule → gateway → EIP → gateway subnet) → LB children/LB → subnets →
  CP EIP → VPC, including the user-provided-ID skip map and the
  fatal-vs-best-effort policy per step.

**Error protocol (no `ctrl.Result` in `pkg/cloud`):** service steps return
errors. Flow-control cases stay typed/sentinel errors the controller maps:

- transient teardown races (`IsNATGatewayRuleNotDeletedError`,
  `IsSubnetUsedByRoutesError`) → controller requeues after 10 s;
- LB provisioning timeout: `networking.ErrLoadBalancerTimedOut`, an exported
  sentinel (replacing the controller-private `errLoadBalancerTimedOut`),
  matched via `errors.Is` → controller stops reconciling, leaves
  `Ready=false` (unchanged operator contract);
- LB still provisioning → a typed "in progress" error (or sentinel) → the
  controller's existing poll requeue interval.

The existing package-level primitives (`ReconcileVPC`, `ReconcileSubnets`,
`DeleteSecurityGroup`, …) stay package functions; the service is the
orchestration layer over them. Converting primitives to methods is churn
without benefit — the httptest seam fakes the HTTP layer either way.

## Phase 3 — `lbBackend` (one LB state machine)

```go
// unexported, pkg/cloud/services/networking
type lbBackend interface {
    FindOrCreateLB(...)   // returns LB ID + VIP port
    EnsureListener(...)
    EnsurePool(...)
    EnsureMonitor(...)
    BindEIP(...)          // v2: bind to VIP port; v3: per current dedicated path
    Settle(...)           // v2: wait ACTIVE between mutations; v3: no-op
    // delete-children / delete-LB steps for DeleteNetwork
}
```

- `sharedV2Backend` (Neutron LBaaS v2 via `openstack.NewELBV2`) and
  `dedicatedV3Backend` (ELB v3 via `openstack.NewELBV3`) keep their exact
  current API call sequences from `loadbalancer_shared.go` /
  `loadbalancer.go`.
- What collapses to one copy: the step orchestration, status-ID bookkeeping
  (`LoadBalancer.ID/ListenerID/PoolID/MonitorID/AttemptedAt`),
  `loadBalancerProvisioningStuck` + `ProvisioningTimeout` condition, and the
  fatal-vs-best-effort delete blocks.
- Backend selection from `Spec.ControlPlaneLoadBalancer.Type` via the
  `infrav1.LoadBalancerType{Shared,Dedicated}` constants (immutability and
  eu-de v2/v3 constraints unchanged — see CLAUDE.md).

## Phase 4 — machine controller extraction

`compute.Service` over `*scope.MachineScope` takes the ECS lifecycle steps:

- adopt-or-submit instance create (incl. the uncached pre-create re-read),
- create-job resolution (poll `Status.JobID`),
- EIP attach,
- LB pool member join / drain,
- async delete submit + delete-job resolution.

The controller keeps genuine CAPI-contract logic: gates (Cluster
`InfrastructureReady`, bootstrap secret), phase/condition management,
providerID + addresses publication, `markFailed`, the Ready fast-path
re-verify. This split retires the fourth gocyclo marker.

## Phase 5 — lint cleanup + ride-alongs

- Delete certSAN code + `kubeadmcontrolplanes` RBAC (only if Phase 0 = Outcome A).
- Remove all four `nolint:gocyclo` markers (the functions they covered no
  longer exist in controller form).
- Remove the `.golangci.yml` revive import-shadowing exclusion for
  `pkg/cloud/*` — service methods hold the scope as `s.scope`, so the
  `scope` parameter-name collision disappears; remaining package functions
  get a mechanical param rename where needed.
- Replace deprecated `ctrl.Result{Requeue: true}` after finalizer add (the
  Update already triggers a watch event).
- Reword the misleading "concurrent reconciles" comments
  (`otccluster_controller.go`) to describe the real hazard: stale informer
  cache between sequential reconciles.

## Testing

- **Service-level reconcile-flow tests** (new — this is the point of the
  refactor) against an httptest fake OTC, extending the existing
  `golangsdk.ServiceClient{Endpoint: srv.URL}` pattern into a small reusable
  fake server fixture:
  - NAT: create ordering, persist points, timeout condition, teardown with
    transient `RuleHasNotBeenDeleted`/`VPC.0210` classification;
  - LB: both backends through the single state machine, including the v2
    settle loop and the timeout path;
  - `DeleteNetwork`: full ordering, fatal-vs-best-effort per step,
    user-provided-ID skips;
  - machine lifecycle: submit/poll/attach/drain/delete-job sequences.
- **Controller tests**: existing envtest suite unchanged; new unit tests for
  the typed-error → `ctrl.Result` mapping.
- TDD throughout (superpowers) — failing test first for every moved seam.
- Existing tests that target moved helpers are relocated with their code, not
  rewritten.

## Verification

- Gates after every phase: `make build && go vet ./... && gofmt -l .`
  (empty) `&& make test && make lint`.
- **Paid run #1** (Phase 0): certSAN verify, procedure above.
- **Paid run #2** (Phase 6): full provision + teardown e2e with the default
  shared-LB/NAT sample per `.claude/skills/verify/SKILL.md`, watching
  specifically for teardown ordering and the NAT-race requeue behavior.
- The dedicated-LB path is covered by the new httptest tests; an optional
  third paid run with a dedicated LB is the operator's call at execution
  time.

**Outcome (2026-07-08): Phase 6 PASSED — two live runs on the refactored
build.** Run `e2e0708f` (EIP mode, 1 CP + 1 worker): infra Ready 38 s, NAT
via networking.Service, machines via the split controller, nodes Ready,
cross-node DNS OK, teardown 24 s, zero leaks. Run `e2e0708lb` (shared LB —
the plan's "default sample" turned out to be EIP-mode, so the shared-ELB
sample was used to actually cover the Task 6 machine): single state machine
provisioned LB/listener/pool/monitor, compute.Service registered the CP pool
member, kubectl through the LB EIP (also re-proving the certSAN deletion in
LB mode), teardown 15 s, zero leaks, credentials finalizer released, 0 ECS
instances tenant-wide. The NAT SNAT-race retry did not fire in either run
(it remains covered by unit tests and the 2026-07-06 live repros).

## Out of scope

IAM client/session cache, steady-state LB reconcile early-exit, SG-membership
redesign (workers in the CP SG), `clusterv1.Conditions` migration, docs-drift
cleanup, module rename. All remain tracked in `docs/review-2026-07-05.md` /
`docs/BACKLOG.md`.

## Success criteria

1. Phase 0 answered definitively; certSAN code deleted or its necessity
   documented.
2. `otccluster_controller.go` well under 1000 lines; no orchestration state
   machines in `internal/controller`.
3. Zero `nolint:gocyclo` in the repo; import-shadowing exclusion gone;
   `make lint` green without new exclusions.
4. Reconcile-flow ordering/requeue/delete-policy covered by service-level
   tests that run in `make test` (no cloud access).
5. Final live e2e passes: provision, nodes Ready, cross-node DNS, clean
   teardown, zero leaks.
