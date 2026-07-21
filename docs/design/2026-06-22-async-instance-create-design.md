# Async ECS Instance Create — Multi-Worker Scaling Design

**Date:** 2026-06-22
**Status:** Approved (approach A)
**Milestone:** Multi-worker scaling — fix the concurrency bottleneck

## Goal

Let a `MachineDeployment` with `replicas: N` (N ≥ 3) bring up all N workers
concurrently on real OTC, instead of strictly one at a time. Today each worker's
ECS create blocks the reconcile goroutine for the full provisioning time, and the
`OTCMachine` controller runs with the default `MaxConcurrentReconciles: 1`, so N
workers provision serially (~60–90 s each; 5 workers ≈ 7+ minutes before the last
one even starts building).

**Done when:** a `replicas: 3` worker `MachineDeployment` reaches all-`Ready` in
roughly the time of a single worker create (parallel), not the sum, on real OTC.

## Non-goals

- Scale-down correctness, worker rolling-update on template change, per-worker
  status conditions — deferred to a later "full worker lifecycle" milestone.
- Making the ECS **delete** path async. Delete still calls `WaitForJobSuccess`;
  the concurrency bump (below) is enough to parallelize deletions for now. Noted
  as a known follow-up, not designed here.
- Any change to control-plane or NAT/EIP logic.

## Root cause (already investigated)

Two independent facts combine into the bottleneck:

1. `compute.ReconcileInstance` (`pkg/cloud/services/compute/instance.go:108`) calls
   `cloudservers.WaitForJobSuccess(..., ecsJobTimeoutSeconds=300, jobID)`, which
   **blocks the calling goroutine** until the OTC create job finishes (or 300 s).
2. `OTCMachineReconciler.SetupWithManager` (`internal/controller/otcmachine_controller.go:419`)
   sets no `MaxConcurrentReconciles`, so controller-runtime defaults it to **1**.

Everything else is already per-machine-safe: instance name is the unique CAPI
`Machine.Name`; keypair, subnet, and NAT/SNAT (CIDR-based) are shared cluster
resources that N workers reference without contention; `reconcileDelete` is
independent per machine. So this is purely a throughput problem.

## Approach (A): async create + poll, plus a concurrency multiplier

Convert instance creation from one blocking call into a **submit → poll** loop that
mirrors the controller's existing `BUILD → ACTIVE` poll (which already requeues
every 30 s). The reconcile goroutine returns promptly at every step; OTC does the
slow work asynchronously. A modest `MaxConcurrentReconciles` bump ensures no single
slow OTC job throttles the whole MachineDeployment.

### State machine (per OTCMachine)

```text
no JobID, no InstanceID
        │  submit cloudservers.Create → JobID
        ▼
JobID set, no InstanceID
        │  GET /jobs/{JobID}
        │   ├─ RUNNING/INIT → requeue (poll)
        │   ├─ FAIL         → error (reconcile retries / surfaces)
        │   └─ SUCCESS      → read server_id → set InstanceID, clear JobID
        ▼
InstanceID set
        │  GET cloudserver status (existing path)
        │   ├─ BUILD/REBUILD → requeue
        │   └─ ACTIVE        → addresses + Ready (existing path)
        ▼
Ready
```

### API change

Add one field to `OTCMachineStatus` (`api/v1beta1/otcmachine_types.go`):

```go
// JobID is the in-flight OTC ECS create job. Set when a create is submitted
// and cleared once the job succeeds and InstanceID is recorded. Lets the
// reconcile poll job completion without blocking the goroutine.
// +optional
JobID *string `json:"jobID,omitempty"`
```

Run `make manifests generate` after — do not hand-edit the generated CRD or
`zz_generated.deepcopy.go`.

### `pkg/cloud/services/compute/instance.go`

Split the single blocking `ReconcileInstance` into non-blocking primitives:

- `SubmitInstanceCreate(scope, input) (jobID string, err error)` — builds
  `CreateOpts` exactly as today, calls `cloudservers.Create(...).ExtractJobResponse()`,
  returns `JobID`. **No** `WaitForJobSuccess`. Keeps the existing pre-flight checks
  (status short-circuit, `findInstanceByName` orphan recovery, required-field
  validation).
- `GetCreateJob(scope, jobID) (JobStatus, error)` — non-blocking GET against
  `client.ComputeV1.ServiceURL("jobs", jobID)` (replicating the SDK's unexported
  `jobURL`), extracting `cloudservers.JobStatus`. Returns a small result the caller
  switches on: `Status` (`SUCCESS`/`RUNNING`/`INIT`/`FAIL`), `ServerID` (from
  `Entities.SubJobs[0].Entities["server_id"]` when SUCCESS), and `FailReason`.

`ReconcileInstance` is removed (or kept as a thin wrapper only if something else
calls it — it does not). `WaitForJobSuccess` is no longer used on the create path.

### `internal/controller/otcmachine_controller.go`

In `reconcileNormal`, the current "no `InstanceID` → create" tail (lines ~270–318)
becomes:

1. If `Status.JobID != nil` and `Status.InstanceID == nil`: poll via
   `GetCreateJob`.
   - `SUCCESS` → set `Status.InstanceID = serverID`, set `Status.JobID = nil`,
     patch status, requeue (falls into the existing BUILD/ACTIVE poll next time).
   - `RUNNING`/`INIT` → `RequeueAfter: 15s`.
   - `FAIL` → return error including `FailReason` (surfaces in events/logs; CAPI
     remediation handles the failed Machine).
2. Else (no `JobID`, no `InstanceID`): keep the existing bootstrap-data wait, then
   call `SubmitInstanceCreate`, set `Status.JobID`, patch status, `RequeueAfter: 15s`.

The `findInstanceByName` orphan-recovery check stays in `SubmitInstanceCreate` so a
lost-status mid-create still adopts the existing VM rather than duplicating it.

In `SetupWithManager`, set concurrency:

```go
return ctrl.NewControllerManagedBy(mgr).
    For(&infrav1.OTCMachine{}).
    WithOptions(controller.Options{MaxConcurrentReconciles: 5}).
    WithEventFilter(...).
    Named("otcmachine").
    Complete(r)
```

5 is a conservative default for a dev/test provider — enough to parallelize a
small MachineDeployment without hammering the OTC API. (Could be made configurable
via a manager flag later; hardcoded is fine for this milestone.)

## Idempotency & failure handling

- **Status persisted before the slow step.** `JobID` is written (status patch)
  immediately after submit, so a controller restart between submit and the next
  reconcile resumes polling rather than re-submitting. This is the same
  "persist-before-act" pattern already used for `FloatingIP` and the NAT gateway.
- **Crash after submit, before JobID patch.** Falls back to `findInstanceByName`
  on the next create attempt (orphan recovery), exactly as today.
- **Job FAIL.** Returned as an error with `FailReason`; the Machine surfaces the
  failure and CAPI's MachineSet replaces it. We do not auto-delete the (likely
  nonexistent) instance.
- **Poll interval.** 15 s (vs. the 30 s used for BUILD→ACTIVE) — create jobs
  typically complete faster than the OS reaches ACTIVE, so a tighter poll shortens
  the happy path without meaningful extra API load.

## Testing

- **Unit (`compute`):** `SubmitInstanceCreate` builds the same `CreateOpts` as
  before (assert fields); `GetCreateJob` parses a sample `JobStatus` JSON for each
  status into the right result. Use the existing fake/recorded-client style in
  `instance_test.go`.
- **Controller (envtest):** with a fake OTC client, drive an `OTCMachine` from
  no-state → `JobID` set (submit) → `InstanceID` set (job SUCCESS) → `Ready`
  (ACTIVE), asserting `JobID` is cleared on success and that a second reconcile
  while `JobID` is set polls instead of re-submitting.
- **Real OTC (manual, the acceptance test):** `test-cp-cluster.yaml` worker
  `MachineDeployment` `replicas: 1 → 3`; confirm all three workers create in
  parallel (overlapping BUILD in logs) and reach `Ready` in ~single-create time,
  with no duplicate VMs in the OTC console. Scale back to 1 and confirm clean
  delete.

## Files touched

- `api/v1beta1/otcmachine_types.go` — add `Status.JobID`.
- `api/v1beta1/zz_generated.deepcopy.go`, `config/crd/bases/*` — regenerated.
- `pkg/cloud/services/compute/instance.go` — split into submit + poll; drop
  `WaitForJobSuccess` on create.
- `pkg/cloud/services/compute/instance_test.go` — cover the two new primitives.
- `internal/controller/otcmachine_controller.go` — JobID poll branch in
  `reconcileNormal`; `MaxConcurrentReconciles: 5` in `SetupWithManager`.
- `internal/controller/otcmachine_controller_test.go` — submit→poll→active flow.

## Risks

- **OTC API rate limiting at higher concurrency.** 5 is conservative; the existing
  `retryRoundTripper` + ProviderClient backoff already handle transient
  429/5xx. If throttling appears, lower the number — no design change.
- **`server_id` extraction shape.** `GetJobEntity` reads
  `Entities.SubJobs[0].Entities["server_id"]`; `GetCreateJob` reuses the same path.
  Guard against an empty `SubJobs` slice (treat as still-RUNNING rather than
  panicking) — covered by a unit test.
