# OTC Provider Metrics — Design

**P3 item.** Date: 2026-07-05. Repo: `cluster-api-provider-otc`.

> Design spec, not an implementation plan. Next step: `superpowers:writing-plans`.

## Goal

Expose OTC-specific operational metrics on the controller-manager's existing
metrics endpoint: **OTC API request latency + error counts**, and **ECS job
latency** (create/delete). Metrics register with controller-runtime's global
registry so they appear alongside the built-in `controller_runtime_*` series with no
new endpoint or server.

## Context / constraints

- The manager already runs a controller-runtime metrics server (`cmd/main.go`,
  `metricsserver.Options`), enabled via `config/default`. We add collectors, not a server.
- **controller-runtime already exports reconcile metrics** by default
  (`controller_runtime_reconcile_time_seconds`, `_reconcile_total`,
  `_reconcile_errors_total`, per controller). A custom reconcile-duration metric would
  duplicate these — **explicitly out of scope**.
- All OTC API calls flow through a single `retryRoundTripper` (`pkg/cloud/transport.go`)
  set as `provider.HTTPClient.Transport` — the one DRY instrumentation choke point.
- ECS create is async/poll-based (`SubmitInstanceCreate` → poll `GetCreateJob` via
  `OTCMachine.Status.JobID`); delete is blocking (`WaitForJobSuccess`).
- **Never** put credentials (`accessKey`/`secretKey`) or resource IDs into labels.
- Label cardinality must stay bounded.

## Global constraints

- Go 1.25; controller-runtime `v0.23.1`; use `sigs.k8s.io/controller-runtime/pkg/metrics`
  `Registry` (a `prometheus.Registerer`) — do **not** create a second registry or server.
- Gates: `make build`, `go vet ./...`, `gofmt -l .` (empty), `make test`, `make lint`
  (baseline 25 issues, **zero net-new**).
- Do **not** hand-edit generated files; if a CRD field is added, run `make manifests generate`.

## Metrics

| Name | Type | Labels | Meaning |
|---|---|---|---|
| `otc_api_request_duration_seconds` | Histogram | `method`, `service`, `status_class` | Latency of each OTC HTTP API attempt. Its `_count` series **is** the request/error count (sum over `status_class=~"4xx\|5xx\|error"` = errors). No separate counter. |
| `otc_ecs_job_duration_seconds` | Histogram | `operation`, `result` | Async ECS job wall-clock latency. |

**Label value sets (bounded):**
- `method`: HTTP verb (`GET`/`POST`/`PUT`/`DELETE`/…).
- `service`: first DNS label of the request host (`ecs`, `vpc`, `elb`, `iam`, `nat`,
  `ims`, `network`, …). Derived by `serviceFromHost`.
- `status_class`: `2xx`, `3xx`, `4xx`, `5xx`, or `error` (connection failure, `resp==nil`).
- `operation`: `create`, `delete`. `result`: `success`, `failed`.

Bucket defaults: use `prometheus.DefBuckets` for API latency; a coarser
seconds-scale bucket set (e.g. `[1,5,15,30,60,120,300]`) for job latency (jobs run
tens of seconds to minutes).

## Components

### `pkg/metrics/` (new package)
- `metrics.go` — declares the two collectors and `Register()` (idempotent; registers
  with `ctrlmetrics.Registry`). Called once from `cmd/main.go` (or package `init`).
- Unexported pure helpers (unit-testable, no I/O), used **internally** by the observe
  wrappers so callers never touch labels or collectors directly:
  - `serviceFromHost(host string) string` — first DNS label; `"unknown"` if empty.
  - `statusClass(statusCode int) string` — maps to `2xx…5xx`.
- Exported wrappers (the only surface `pkg/cloud`/compute call):
  - `ObserveAPIRequest(method, host string, statusCode int, d time.Duration)` — derives
    `service`/`status_class` internally (`serviceFromHost`, `statusClass`).
  - `ObserveAPIError(method, host string, d time.Duration)` — the connection-failure
    path (`resp==nil`); records `status_class="error"`.
  - `ObserveJob(operation, result string, d time.Duration)`.
  This keeps the prometheus dependency and all label derivation inside `pkg/metrics`.

### `pkg/cloud/transport.go` (instrument)
In `RoundTrip`, wrap **each** `lrt.Rt.RoundTrip(req)` attempt:
```
start := time.Now()
resp, err := lrt.Rt.RoundTrip(req)
if resp != nil {
    metrics.ObserveAPIRequest(req.Method, req.URL.Host, resp.StatusCode, time.Since(start))
} else {
    metrics.ObserveAPIError(req.Method, req.URL.Host, time.Since(start))
}
```
Both the initial call and each retry attempt are observed, so connection failures show
up as `status_class="error"` and retried calls are counted per attempt. `pkg/cloud`
imports `pkg/metrics` (no cycle); label derivation stays inside `pkg/metrics`.

### `pkg/cloud/services/compute/instance.go` (instrument)
- **Delete** (blocking): time `WaitForJobSuccess` with `time.Since`; on return
  `ObserveJob("delete", result, elapsed)` where `result` = success/failed.
- **Create** (poll-based): **preferred** — read begin/end timestamps from the OTC
  `cloudservers.JobStatus` record when `GetCreateJob` observes terminal SUCCESS, and
  `ObserveJob("create", "success", end-begin)` (no CRD change). **Fallback** (only if
  `JobStatus` lacks usable timestamps): add `OTCMachine.Status.JobStartedAt *metav1.Time`
  set at submit, observe elapsed on success (`make manifests generate`). The plan
  resolves which after inspecting the SDK's `JobStatus` fields. Record failed creates
  as `result="failed"` when the job reaches a terminal failure.

### ServiceMonitor (`config/prometheus`)
- Stays **opt-in** — `config/default/kustomization.yaml` keeps `../prometheus`
  commented. Verify the ServiceMonitor selector labels still match
  `config/manager/manager.yaml` (`control-plane: controller-manager`,
  `app.kubernetes.io/name`). Add README/STATUS docs on enabling it (requires
  prometheus-operator CRDs). Metrics export regardless of the ServiceMonitor.

## Data flow
Reconcile → service call → gophertelekomcloud → `retryRoundTripper.RoundTrip`
(observes API histogram per attempt). ECS create/delete jobs → compute service
(observes job histogram on terminal state). Both feed `ctrlmetrics.Registry` → the
existing `/metrics` endpoint → (optionally) the ServiceMonitor scrape.

## Error handling
- Instrumentation is best-effort and must **never** alter control flow or fail a
  request — observe, then return the original result/err unchanged.
- Registration is idempotent; a duplicate-registration panic must be avoided (register
  exactly once).

## Testing (unit only; no envtest, no live OTC)
- `serviceFromHost` / `statusClass`: table tests (incl. empty host, 199/200/302/404/503).
- Transport: a fake `RoundTripper` returning a scripted 200, a 500, and a connection
  error; use `sigs.k8s.io/controller-runtime/pkg/metrics` Registry + `prometheus/testutil`
  (`CollectAndCount` / `ToFloat64`) to assert observations land in
  `status_class` `2xx`/`5xx`/`error` with the right `method`/`service`.
- Job latency: a unit test around the observe wrapper for `create`/`delete` ×
  `success`/`failed`.
- Keep net-new lint at zero (baseline 25).

## Out of scope
Reconcile-duration (built-in), per-cluster/per-resource labels (cardinality), request
tracing, enabling the ServiceMonitor by default, dashboards/alerts.

## Reference files
- `pkg/cloud/transport.go` — `retryRoundTripper.RoundTrip` (API instrumentation site).
- `pkg/cloud/client.go` — where the transport is installed.
- `pkg/cloud/services/compute/instance.go` — `SubmitInstanceCreate`, `GetCreateJob`,
  `DeleteInstance`/`WaitForJobSuccess` (job instrumentation sites).
- `cmd/main.go` — metrics server options; call site for `metrics.Register()`.
- `config/prometheus/monitor.yaml`, `config/default/kustomization.yaml` — ServiceMonitor.
