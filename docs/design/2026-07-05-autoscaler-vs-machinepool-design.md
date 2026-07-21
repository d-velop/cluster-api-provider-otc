# Autoscaling: cluster-autoscaler vs. OTCMachinePool — Decision & Design

**Decision date:** 2026-07-05. Repo: `cluster-api-provider-otc`.
Resolves the P2 "Autoscaling" and P3 "MachinePool" backlog items.

> Design spec, not an implementation plan. Next step: `superpowers:writing-plans`.

## Decision

**Adopt cluster-autoscaler over `MachineDeployment`/`MachineSet` (the `clusterapi`
cloud provider). Do NOT build `OTCMachinePool`.**

This follows the CAPI ecosystem convention rather than a bespoke choice:

- **MachinePool pays off only with a native cloud scaling-group primitive** — AWS Auto
  Scaling Groups (`AWSMachinePool`), Azure VMSS (`AzureMachinePool`), GCP MIGs, OCI,
  Scaleway. Providers *without* one (bare metal, vSphere, Docker) do not ship it.
- **CAPO — our exact OpenStack analog — ships no native scaling-group
  `OpenStackMachinePool`** (only a `development-mp` flavor, not a first-class
  ASG-backed infra type). OTC's Auto Scaling groups carry their own
  lifecycle/health/rolling-update semantics that don't line up with the CAPI
  MachinePool contract — the same mismatch OpenStack has. Building `OTCMachinePool`
  would be a new subsystem the convention explicitly steers away from.
- **cluster-autoscaler over `MachineDeployment` is the universal path** every CAPI
  provider supports. It drives the CAPI-core `scale` subresource on
  `MachineDeployment`/`MachineSet`; the infra provider contributes **no controller
  code**. This is the "elastic node pool" capability the P2 item actually asked for.

MachinePool being enabled by default since CAPI v1.7 (we run v1.7.8) does **not**
change this — the feature gate being on is irrelevant without an `OTCMachinePool`
infra type to back it, and we are choosing not to provide one.

## Scope

Because the autoscaler needs no controller code, this is a **documentation + sample**
deliverable. No Go code, no API changes, no CRD regeneration.

**In scope:**
1. An autoscaling `MachineDeployment` sample in `config/samples/`.
2. Operator documentation: deploying cluster-autoscaler against this management
   cluster, the RBAC it needs, and the annotation reference.
3. Backlog resolution (close MachinePool as "won't build"; mark autoscaling done).

**Explicitly out of scope (YAGNI):**
- `OTCMachinePool` / `OTCMachinePoolTemplate` — decided against (above).
- **Provider-supplied scale-from-zero capacity** (populating
  `OTCMachineTemplate.status.capacity` from the ECS flavor). This is the only piece
  that would be real controller code. Deferred as an optional future enhancement;
  see "Future enhancement" below. Until then, scale-from-zero uses the documented
  annotation approach, which needs no provider code.
- Deploying/bundling cluster-autoscaler itself (operator concern; we document it).
- Vertical Pod Autoscaler, custom metrics-driven scaling.

## Background: how the `clusterapi` autoscaler works

cluster-autoscaler is deployed (in or against the management cluster) with
`--cloud-provider=clusterapi`. It discovers scalable node groups by reading CAPI
`MachineDeployment`/`MachineSet` objects and adjusts their `spec.replicas` through the
`scale` subresource. Two annotation families drive it — **both applied to the
`MachineDeployment`** (the scalable resource), never to `OTCMachineTemplate`:

- **Bounds (always required):**
  - `cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size`
  - `cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size`
- **Scale-from-zero capacity (required only when `min-size: "0"`):** with zero
  replicas there are no real nodes to inspect, so the autoscaler simulates scheduling
  against a virtual node built from these annotations. Minimum `cpu` + `memory`;
  optional `ephemeral-disk`, `maxPods`, `labels`, `taints`:
  - `capacity.cluster-autoscaler.kubernetes.io/cpu: "<vcpus>"`
  - `capacity.cluster-autoscaler.kubernetes.io/memory: "<ram>"` (e.g. `8G`)
  - `capacity.cluster-autoscaler.kubernetes.io/ephemeral-disk: "<size>Gi"` (optional)
  - `capacity.cluster-autoscaler.kubernetes.io/maxPods: "<n>"` (optional)

These capacity values must match the node size produced by the pool's `OTCMachine`
flavor (e.g. `s3.large.2` → 2 vCPU / 4 GB). If min-size ≥ 1, they are unnecessary.

The autoscaler's own ServiceAccount needs read access to our infra template:
`infrastructure.cluster.x-k8s.io` / `otcmachinetemplates` (get/list/watch). This is
RBAC on the **autoscaler deployment**, not the provider's `config/rbac`.

## Components

### 1. Sample: `config/samples/test-cp-autoscale-workers.yaml`
A worker `MachineDeployment` + `OTCMachineTemplate` + `KubeadmConfigTemplate`
mirroring the existing worker samples (e.g. `test-cp-workers-flatcar.yaml`), with the
autoscaler annotations added to the `MachineDeployment.metadata.annotations`:

```yaml
apiVersion: cluster.x-k8s.io/v1beta1
kind: MachineDeployment
metadata:
  name: test-otc-autoscale-md
  namespace: default
  annotations:
    cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size: "1"
    cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size: "5"
    # Scale-from-zero (only if min-size is "0"); values must match the flavor below.
    # capacity.cluster-autoscaler.kubernetes.io/cpu: "2"
    # capacity.cluster-autoscaler.kubernetes.io/memory: "4G"
spec:
  clusterName: <cluster>
  # NOTE: no spec.replicas — omit it so the autoscaler owns the replica count.
  ...
```

Design notes captured as comments in the sample:
- **Omit `spec.replicas`** on an autoscaler-managed `MachineDeployment` so the
  autoscaler is the sole writer of replica count (otherwise a reconcile of a pinned
  `replicas` fights the autoscaler).
- The pool stays within a single AZ (a `MachineDeployment` is single-failure-domain);
  multi-AZ elasticity = one autoscaling `MachineDeployment` per AZ, each its own node
  group. Cross-reference the AZ-spread notes in `STATUS.md`.
- Worker pools may set `serverGroupPolicy: anti-affinity` on the `OTCMachineTemplate`
  as usual; anti-affinity capacity limits interact with `max-size` (a hard
  anti-affinity group can't exceed available hosts) — note this in docs.

### 2. Documentation
A new `docs/autoscaling.md` (linked from `README.md`), covering:
- The decision summary (autoscaler, not MachinePool) with a one-line rationale.
- Deploying cluster-autoscaler with `--cloud-provider=clusterapi` against the k3d/CAPI
  management cluster (management-cluster-side deployment; the autoscaler reads CAPI
  objects and the workload cluster's scheduling state via its kubeconfig).
- The RBAC snippet granting read on `otcmachinetemplates`.
- Annotation reference table (bounds + capacity), with an OTC-flavor worked example.
- Scale-from-zero caveat: capacity annotations required; must match the flavor.
- Interaction notes: omit `spec.replicas`; one node group per AZ; anti-affinity vs.
  `max-size`.
- A short "why not MachinePool" paragraph pointing at this spec.

`STATUS.md` line 141 ("autoscaling integration") flips from ⬜ to ✅ (docs + sample).

### 3. Backlog resolution (`docs/BACKLOG.md`)
- P2 autoscaling item → `[x]` (delivered as docs + sample; no controller code needed).
- P3 MachinePool item → `[x]` **decided: won't build**, following CAPO; link this spec.

## Verification

No unit tests (no code). Gates that still apply: `gofmt`/`make build`/`make lint`
are unaffected (Markdown + YAML only). Validation is:

- **Sample lints as valid CAPI YAML** — `kubectl apply --dry-run=client -f
  config/samples/test-cp-autoscale-workers.yaml` (or `--dry-run=server` against the
  mgmt cluster) parses and the annotations are well-formed.
- **Manual E2E (documented, not automated), deferred to a bring-up:** deploy
  cluster-autoscaler with `--cloud-provider=clusterapi`, create the autoscaling MD at
  min-size, apply a pending workload exceeding capacity, observe the autoscaler bump
  `MachineDeployment.spec.replicas` and a new `OTCMachine` provision; scale the
  workload down and observe scale-in. This proves the path but is not required to land
  the docs+sample (it costs real OTC resources; batch it with the next bring-up).

## Future enhancement (deferred, not part of this work)

**Provider-supplied scale-from-zero.** Populate `OTCMachineTemplate.status.capacity`
(a `ResourceList` of cpu/memory) by looking up the ECS flavor at reconcile, so
operators get scale-from-zero without hand-maintaining capacity annotations that can
drift from the flavor. Requires: a flavor→capacity lookup in
`pkg/cloud/services/compute`, a `status.capacity` field + subresource on
`OTCMachineTemplate` (`make manifests generate`), and a small template reconciler.
The MachineDeployment annotations override provider-supplied capacity when both are
present, so this is purely additive and backward-compatible. Pursue only if annotation
drift becomes a real operational pain.

## References
- CAPI Autoscaling task — annotation families, scale-from-zero, RBAC:
  https://cluster-api.sigs.k8s.io/tasks/automated-machine-management/autoscaling
- CAPI MachinePools — native-scaling-group prerequisite:
  https://cluster-api.sigs.k8s.io/tasks/experimental-features/machine-pools
- CAPO getting-started (`development-mp` flavor; no native MachinePool infra type):
  https://cluster-api-openstack.sigs.k8s.io/getting-started.html
- Existing worker sample to mirror: `config/samples/test-cp-workers-flatcar.yaml`
- AZ-spread / single-failure-domain-per-MD context: `STATUS.md`, `docs/BACKLOG.md`.
