# Project Status

**Last Updated:** 2026-12-01 (main @ `ad0497a`)

The provider provisions **fully functional, kubectl-reachable workload clusters
on real OTC**. The milestones below have been exercised end-to-end against live
OTC infrastructure (kubeadm control plane, workers + Cilium, NAT egress,
opt-in ELB-fronted control plane, concurrent worker creates, the Flatcar node
image, the external-mode OTC CCM with working `Service type=LoadBalancer`,
the CSI driver's dynamic EVS PVs, ClusterClass-driven topologies including a
live 3-CP HA version upgrade, and clean teardown). The provider is public at
github.com/d-velop/cluster-api-provider-otc with a tagged `v0.1.0` release.
Remaining work is release engineering (automated real-OTC e2e, branch
protection, community docs — see `docs/ROADMAP.md` M3), not core functionality.

**Not yet re-verified live:** the 2026-12-01 dependency update (CAPI v1.14.4,
controller-runtime v0.24.1, k8s v0.36.7, OTC SDK v0.9.10) passed the unit,
envtest and Kind e2e suites only. The last real-OTC runs predate it.

## Completed

### Project structure
- ✅ Kubebuilder scaffolding (Go 1.26, cluster-api v1.14.4 (v1beta2 Go types, v1beta1 contract), controller-runtime v0.24.1)
- ✅ API definitions: OTCCluster, OTCMachine, OTCMachineTemplate,
  OTCClusterTemplate (the ClusterClass infra-cluster-template contract)
- ✅ CRD generation, validation markers, printer columns (Ready, Endpoint)
- ✅ Controller reconciliation loops with finalizers

### OTC integration
- ✅ OTC client wrapper (`pkg/cloud/client.go`) — compute, network, ELB v2 + v3
  clients; wire retries (idempotent methods only, body rewind), bounded timeouts
- ✅ Credential loading from a Kubernetes Secret (AK/SK + domainName + projectName)
- ✅ Authentication via gophertelekomcloud SDK (AK/SK)
- ✅ Service layer: `services/networking` and `services/compute` own BOTH the
  primitives and the orchestration (`networking.Service`: control-plane FIP,
  NAT gateway, one LB state machine over shared/dedicated backends,
  `DeleteNetwork` teardown; `compute.Service`: LB pool membership, machine
  FIP, EIP-on-node). Controllers keep only the CAPI contract + typed-error →
  requeue mapping; status persistence via CAPI `patch.Helper`
  (`scope.PatchObject`/`Close`). Reconcile-flow tests run against an
  `httptest` fake OTC (§5 refactor, 2026-07-08)
- ✅ RBAC for Secret access

### Networking
- ✅ VPC reconciliation (create/lookup/delete)
- ✅ Subnet reconciliation (create/lookup/delete), DNS + SSH ingress for cloud-init
- ✅ Security groups with default control-plane / worker rules; node-to-node
  etcd (`2379-2380`) **and kubelet (`10250`)** confined to the control-plane SG
  via a `self` group reference (`RemoteGroupID`). The `10250` rule is required
  for multi-CP behind the ELB: KCP's per-member etcd health check port-forwards
  `apiserver → kubelet:10250 → etcd`, so without it extra CP members report
  Unhealthy/Unknown and KCP loops on preflight
- ✅ Worker least-privilege SG membership (2026-07-09): workers on the built-in
  default SGs no longer join the control-plane SG, removing their reach to the
  CP SG's `self`-scoped etcd/kubelet rules. Create-time only; explicit
  per-machine `securityGroups` and custom cluster SG lists unaffected
- ✅ Control-plane Elastic IP (cluster-scoped, idempotent allocate/recover/release)
- ✅ NAT gateway + dedicated EIP + SNAT rule for shared worker egress
  (own /28 gateway subnet to dodge OTC ghost-state); `SkipNATGateway` toggle
- ✅ Opt-in control-plane ELB (`ControlPlaneLoadBalancer.Enabled`) with two
  backends selected by `Type`: **shared** (default, Neutron LBaaS v2 — eu-de's
  v3 endpoint is dedicated-only) and **dedicated** (ELB v3, EIP bound at
  creation, AZs via `ControlPlaneLoadBalancer.AvailabilityZones`). One state
  machine drives both (LB → listener → pool → monitor, per-step settle on v2);
  CP nodes registered as pool members
- ✅ Neutron-ID field mapping follows terraform-provider-opentelekomcloud

### Compute
- ✅ ECS instance lifecycle via the ECS v1 cloudservers API
- ✅ Async, non-blocking create (`SubmitInstanceCreate` + job polling via
  `OTCMachine.Status.JobID`); `MaxConcurrentReconciles: 5` → workers provision
  in parallel
- ✅ SSH keypair generation; private key stored in `<cluster>-ssh-private-key` Secret
- ✅ Security-group assignment, user-data/cloud-init, bootstrap-data fetching
- ✅ CAPI machine contract: providerID, EIP, rolling-update / orphan recovery
- ✅ Machine address reporting and Ready marking after ACTIVE

### Control plane
- ✅ kubeadm bootstrap end-to-end (control plane forms on real OTC)
- ✅ Cluster-scoped control-plane endpoint via EIP (default) or ELB (opt-in)
- ✅ Endpoint TLS without provider intervention — kubeadm's built-in
  `controlPlaneEndpoint` SAN covers it (the former KCP certSAN patching was
  live-proven redundant and deleted, 2026-07-07)

### Status & lifecycle
- ✅ `OTCCluster.Status.Ready` set once the control-plane endpoint is established
- ✅ Per-resource status conditions on OTCCluster (VPCReady, SubnetsReady,
  SecurityGroupsReady, NATGatewayReady, ControlPlaneLoadBalancerReady) + a
  summary `Ready` condition (apimachinery `meta.SetStatusCondition`)
- ✅ Full delete path: SGs → NAT → ELB → subnets → control-plane EIP → VPC →
  keypair/Secret (orphan-tolerant where OTC platform bugs can wedge deletes;
  LB delete retries so it can't leak the LB + its EIP)

### Add-ons & tooling
- ✅ Workers + Cilium CNI auto-applied via ClusterResourceSet (label `cni=cilium`)
- ✅ CSI driver auto-applied via ClusterResourceSet (label `csi: otc`,
  `addon-otc-csi.yaml`) + automatic `csi-otc-cloud-config` writer, tracked by
  the `CSIConfigReady` condition — closes the CCM/CSI stack together with the
  external-mode CCM section below (see `docs/BACKLOG.md`)
- ✅ `hack/otc-cleanup` — list/force-delete stuck NAT gateways + VPCs (dev
  tool)
- ✅ `hack/terraform/bootstrap` — terraform project for dev AK/SK, SWR org/repos,
  and Flatcar image registration (supersedes `dev-credentials`/`swr`/`swr-publisher`, 2026-07-10)

### Management cluster (dev)
- ✅ k3d cluster `capi-mgmt` with CAPI core + kubeadm bootstrap/control-plane
  providers + cert-manager (`clusterctl init`). For Flatcar/Ignition, init with
  `EXP_KUBEADM_BOOTSTRAP_FORMAT_IGNITION=true` (see Flatcar prerequisites).

### Testing
- ✅ Unit + envtest suite passing (`make test`); Ginkgo v2 + Gomega
- ✅ Real-OTC E2E verified: kubeadm CP, workers + Cilium, NAT egress, ELB
  control plane (live kubectl through the LB EIP), concurrent worker creates,
  clean teardown
- ✅ Real-OTC E2E verified: Flatcar node image (1 CP + 1 worker Ready, kubelet
  from baked sysext, clean teardown)
- ✅ Real-OTC E2E re-verified on the refactored services (2026-07-08): EIP-mode
  and shared-LB runs, plus the external-mode CCM run (below)
- ✅ Real-OTC E2E re-verified after the 2026-07-21 quality refactor (`f3957d1`),
  two runs: default flavor (EIP-on-node CP, NAT, async create/delete jobs,
  cross-node CNI) and `elb-ha` + `ccm`/`csi` labels (shared ELB with 3 CP pool
  members, KCP 3/3, CCM+CSI cloud.conf written into the workload cluster).
  Both tore down leak-free (0 ECS/NAT/VPC/ELB, credentials finalizer released)
- ✅ Service-level reconcile-flow tests against a fake OTC API: NAT state
  machine, both LB backends (v2 settle-loop pinned), full teardown ordering
  incl. the transient SNAT-race retries

### Observability
- ✅ Prometheus metrics: `otc_api_request_duration_seconds` and
  `otc_ecs_job_duration_seconds` registered on the manager's `/metrics` endpoint;
  opt-in `ServiceMonitor` in `config/prometheus` (see README's Metrics section)

## Node image (Flatcar) — E2E-verified on real OTC

- ✅ Flatcar Linux node-image build + upload pipeline (`hack/flatcar-image`) and
  design spec
- ✅ Build → bucket → upload → IMS registration in one `terraform apply`
  (`hack/terraform/bootstrap`, opt-in via `obs_bucket`); image resolved
  **by name** in the OTCMachine spec (`capi-flatcar-k8s-<ver>`)
- ✅ **E2E verified 2026-06-24**: `cluster-template-flatcar.yaml` brought up a
  1 CP + 1 worker cluster, both nodes Ready running `Flatcar Container Linux
  4081.2.0`, kubelet v1.33.0 from the baked systemd-sysext (no apt/internet
  install), Cilium up, `/healthz=ok`
- Ubuntu 22.04 + cloud-init remains the default for samples that don't opt into
  Flatcar.

### Flatcar prerequisites (don't skip these)

1. **Ignition feature gate.** Flatcar boots via Ignition, so the Flatcar sample
   sets `format: ignition`. The kubeadm bootstrap **and** control-plane
   controllers reject that unless the `KubeadmBootstrapFormatIgnition` feature
   gate is enabled. Install the management cluster with it on:
   ```sh
   EXP_KUBEADM_BOOTSTRAP_FORMAT_IGNITION=true clusterctl init
   ```
   (or patch the `--feature-gates=...,KubeadmBootstrapFormatIgnition=true` arg on
   both `capi-kubeadm-{bootstrap,control-plane}-controller-manager` and restart).
2. **Image must be registered in the controller's project.** Private IMS images
   are project-scoped; the image must live in the same project the controller's
   `otc-credentials` secret uses (the `<region>_<project_suffix>` sub-project).
   The terraform handles this via the `capi_project` aliased provider — do not
   register it in the parent region project.

## Remaining gaps (operability / future)

None block bringing up a working cluster.

- ✅ **clusterctl packaging** — `metadata.yaml` + `make release-manifests` produce
  `out/{metadata,infrastructure-components}.yaml`; provider label
  `cluster.x-k8s.io/provider: infrastructure-otc`. Released as `v0.1.0`
  (2026-07-21): the tag-triggered release workflow pushes the image to
  `ghcr.io/d-velop/cluster-api-provider-otc` and attaches the clusterctl
  assets; the README quick start installs from the release
  (`clusterctl init --infrastructure otc:v0.1.0`). Local-overrides remains the
  dev path.
- ✅ **Public home** — github.com/d-velop/cluster-api-provider-otc, started
  from a fresh root commit (2026-07-21). No module rename was needed (the
  module path already matched). `main` has no branch protection yet.
- 🟡 **Automated E2E / CI** — GitHub Actions runs lint, unit/envtest and the
  Kind e2e suite on every PR and on pushes to `main`. The Kind suite is a
  smoke test (manager starts, metrics served) and doesn't exercise a
  provisioning path; real-OTC verification is still manual.
- ⬜ **Dependency automation** — no Dependabot/Renovate; the 2026-12-01
  update was done by hand.
- ✅ **Multi-control-plane HA behind the ELB** — 3 CP nodes across
  `eu-de-01/02/03` on 3 distinct hosts, verified live 2026-07-03.
- ✅ **Validating webhooks** — implemented 2026-07-05 (see below); CEL covers
  the spec-only rules.
- ✅ **Autoscaling integration** — cluster-autoscaler over `MachineDeployment`
  (`clusterapi` provider); docs + sample, no controller code (`docs/autoscaling.md`)
- ✅ **CCM / `Service type=LoadBalancer`** — closed via the sibling
  [`cloud-provider-otc`](https://github.com/d-velop/cloud-provider-otc) repo's OTC-native CCM; see the external-mode section
  below. Dedicated-LB-backend unit-flow tests remain backlog.
- ⬜ Volume management beyond root disk (data volumes landed; further work TBD)

## Landed since the previous status (all on `main`)

**Dependency update (2026-12-01, `8b7fc4b`):** cluster-api v1.13.4 → v1.14.4
(plus the now separately versioned `sigs.k8s.io/cluster-api/api` module),
controller-runtime v0.23.3 → v0.24.1, k8s.io/* v0.35.4 → v0.36.7,
gophertelekomcloud v0.9.5 → v0.9.10, Go 1.25 → 1.26, controller-gen v0.21.0.
controller-runtime and k8s deliberately stay one minor behind latest: CAPI
v1.14 is built against that pair. The SDK bump changed the ELB v3 function
signatures, so the dedicated LB backend was ported. Verified by the
unit/envtest suite (also with `-race`), the Kind e2e suite, a release-manifest
render and an image build — **not** by a real-OTC run; the ported dedicated-LB
path in particular is unit-tested only.

**LB/provisioning consolidation (2026-12-01, `cc5b776`):** LB backends renamed
to `loadbalancer_{shared,dedicated}.go`; `provisioning.go` holds the timeout
handling shared by the NAT gateway and control-plane LB stages, with a typed
`ProvisioningTimeoutError`; `OTCClusterSpec.ControlPlaneLBEnabled()` added;
the unused `status.loadBalancerID` field removed.

**Full-codebase quality refactor (2026-07-21, `f3957d1`):** behavior-preserving
restructuring from a strict whole-repo review. Highlights: one `addonConfig`
descriptor + `reconcileAddonConfig` owns the CCM/CSI cloud.conf write flow
(`internal/controller/addonconfig.go`); `scope.CredentialsFromSecret` is the
single credentials-Secret parser; both scopes share one patch-helper
(`scope/patch.go`); the shared-vs-dedicated LB dispatch happens exactly once
(`backendForType` — `lbBackend` now owns member registration/deregistration
and deletes, exported via the `*LBPoolMember` dispatchers); NAT "not ready"
states use the typed `RetryLaterError` (magic-token string matching removed);
`LoadBalancerType` is a typed enum (compiler-enforced constants); ECS job
polling lives in `compute/job.go` as `JobResult` with one create/delete
interpreter; the machine controller's delete path moved to
`otcmachine_controller_delete.go` with a shared `patchMachineStatus` helper;
compute leaf functions take `*cloud.Client`; `hack/internal/otcenv` unifies
the dev tools' credential env contract. Two deliberate behavior fixes:
control-plane FIP recovery lookups now propagate transient errors instead of
falling through to a (potentially duplicate) allocation, and an empty
`LoadBalancerStatus.Type` dispatches to shared (the spec default). Verified by
the full unit/envtest suite plus two live e2e runs (see Testing).

VPC/subnet/SG/NAT/ELB status conditions; ELB AZ configurable + leak-safe
teardown; OTCMachine `InstanceReady` condition + terminal-failure (MHC)
remediation; image lookup by name; failure domains (AZ spread); webhook-enforced template
immutability with the CAPI topology dry-run exemption (replaced the original
CEL `self == oldSelf` rule, which cannot see the topology controller's dry-run
annotation and broke ClusterClass upgrades — `e0ce4af`; field-level CEL bounds
remain); Flatcar node image (above);
node-to-node kubelet `10250` + etcd `2379-2380` scoped to the control-plane SG
(`RemoteGroupID: self`), fixing multi-CP etcd health checks behind the ELB.

**AZ spread + anti-affinity (multi-AZ spread E2E-verified 2026-07-03):**
subnet-per-AZ correlation (`compute.SelectSubnetForAZ` on both the NIC and the
ELB pool-member paths; region-wide-subnet fallback to first subnet) and per-pool,
opt-in hard `anti-affinity` via OTC ECS (Nova) server groups — one group per pool
(`<cluster>-control-plane`, `<cluster>-md-<name>`) when `OTCMachineSpec.serverGroupPolicy`
is set, passed as a scheduler hint on create and swept by exact pool-name shape on
teardown (`OTCMachineStatus.ServerGroupID`). OTC eu-de **rejects `soft-anti-affinity`**
(only `anti-affinity`/`affinity`/`fault_domain`/`cluster` are valid); `anti-affinity`
is proven accepted via a live create+delete probe. Server-group resolution is best-effort
(a permissions/API failure logs and creates the instance without the hint). Unit
tests green; 3-CP ELB sample spreads across `eu-de-01/02/03`, verified live on 3
distinct hosts. Live worker anti-affinity membership verified 2026-07-05 (one
group, both members, distinct hosts — see `docs/BACKLOG.md` P0).

**Review fixes (2026-07-04, `0f85470`):** three findings from the whole-branch
review of the AZ + shared-ELB work.
- `FindOrCreateServerGroup` now takes a per-group-name in-process mutex so a
  pool's concurrent-reconcile burst (`MaxConcurrentReconciles: 5`) converges on
  one group instead of creating duplicates that would fragment anti-affinity
  membership (race-tested). This unblocks the pending worker membership check.
- The control-plane LB wait-for-ACTIVE loop is now bounded on **both** backends:
  `LoadBalancerStatus.CreationAttemptedAt` + a 10-min `lbProvisioningTimeout`
  flip `ControlPlaneLoadBalancerReady=False (ProvisioningTimeout)` instead of
  requeuing forever, mirroring the NAT gateway timeout.
- Scrubbed stale "soft-anti-affinity" wording from docs/comments/CRD (code
  already used hard `anti-affinity`).

**Spurious control-plane rollout — fixed in samples (verified live 2026-07-05):**
KCP was rolling the first CP machine on every bring-up. Root cause: the CP samples
left `initConfiguration`/`joinConfiguration` nil on the KCP `kubeadmConfigSpec`,
but kubeadm **v1beta4** populates them in the bootstrap-generated `KubeadmConfig`,
so KCP's `matchesKubeadmBootstrapConfig` diff (`filters.go`) marked every CP machine
"outdated". Fix: set explicit `initConfiguration: {}` + `joinConfiguration: {}` on
the KCP in all CP samples (today's `cluster-template*.yaml`). Verified: fresh 1-CP
bring-up stayed at one CP machine through Running + 180s (no rollout). The earlier
`certSANs`-ordering hypothesis (commit `b3863b3`) was **not** the cause; the whole
certSAN-patching feature was later live-proven redundant and deleted (2026-07-07,
§5 refactor).

**Validating webhooks (2026-07-05):** two controller-runtime `CustomValidator`s
(`internal/webhook/v1beta1`) for checks CEL can't express. OTCCluster: IdentityRef
Secret must exist with `accessKey`/`secretKey`/`domainName`, and `region`/`vpc`/
`identityRef` are immutable once `Status.Ready`. OTCMachine: `flavor`/`image`/
`subnet`/`rootVolume` immutable once `Status.InstanceID` is set. `failurePolicy:
Fail`, cert-manager CA injection (matches CAPA/CAPZ). Cross-object subnet/SG
membership is checked at reconcile (`InvalidNetworkRef` condition + Event), not at
admission. **Requires cert-manager** (installed by `clusterctl init`).
Joined 2026-07-12 by OTCMachineTemplate/OTCClusterTemplate template-spec
immutability webhooks (see the ClusterClass section below).

**Data volumes + encryption (2026-07-05):** `OTCMachineSpec.dataVolumes []VolumeSpec`
attaches additional EVS disks at create (root disk was the only volume before);
`VolumeSpec.encrypted` + `kmsKeyID` enable KMS encryption on root and/or data
volumes via OTC's EVS metadata (`__system__encrypted`/`__system__cmkid`).
Attach-only — the node formats/mounts data disks via cloud-init/Ignition.
**Encryption prerequisite:** the project must have the EVS→KMS access grant
(agency); without it an encrypted ECS create fails (surfaced via the machine's
terminal-failure path). `dataVolumes` is immutable once the instance is provisioned.

**Pre-release review campaign (2026-07-05 → 07-06, `docs/review-2026-07-05.md`):**
full 5-dimension review vs CAPA/CAPZ, then all findings executed: 19 correctness
bugs fixed with tests (§1 — incl. ownership-tagged VPC deletion guards, async
instance delete via `Status.JobID`, idempotent-only wire retries, SG rule
reconciliation on adopt, credentials-Secret finalizer); breaking schema v2
while pre-release was cheap (§2 — structured `image`/`subnet`/`securityGroups`
refs with CEL, same-namespace-only `identityRef`, `template.metadata`,
`VolumeSpec` int64/enum bounds, categories/shortNames/printer columns);
public-release hygiene (§3 — Apache-2.0 LICENSE + headers, SECURITY.md,
scrubbed dev credentials/tenant IDs, fixed e2e constants, `make lint` green).
All live-verified on real OTC, including the teardown transient-race retries
(`RuleHasNotBeenDeleted`/`VPC.0210` → requeue instead of leaking a billable
NAT gateway).

**§5 architecture refactor (2026-07-07 → 07-08):** see the "Service layer"
bullet under OTC integration — orchestration behind `Service` structs,
`patch.Helper` persistence, certSAN deletion after live proof, one LB state
machine, zero `nolint:gocyclo`. Fully re-verified live (EIP + shared-LB runs).

**External-mode CCM E2E (2026-07-08) — `Service type=LoadBalancer` works:**
the `cloud-provider=external` flavor (`cluster-template-external-ccm.yaml`,
label `ccm: otc`) + the automatic cloud.conf writer (the controller renders
credentials/neutron IDs/cluster-name into `kube-system/otc-cloud-config` once
the workload API is reachable, tracked by the `CCMConfigReady` condition) +
the OTC-native CCM (`ghcr.io/d-velop/otc-cloud-controller-manager:v0.33.3`,
sibling [`cloud-provider-otc`](https://github.com/d-velop/cloud-provider-otc) repo)
delivered via ClusterResourceSet. Verified zero-manual-step: nodes
initialized by the CCM, a `type=LoadBalancer` Service got a public EIP in
~20 s and served internet traffic, and the CCM removed its ELB on Service
deletion. Operator rule: **delete LB Services before the cluster**, or the
CCM's ELB leaks.

**ClusterClass / managed topologies (2026-07-09 → 07-12, live-verified):**
new `OTCClusterTemplate` API type (infra-cluster-template contract, no
reconciler) plus two shipped classes: `clusterclass-otc-default.yaml`
(Flatcar/Ignition base, EIP + NAT, variables for flavors/image name) and
`clusterclass-otc-ha.yaml` (3-CP HA behind the shared ELB, `failureDomains`
across `eu-de-01/02/03`, anti-affinity workers). Template-spec immutability is
enforced by validating webhooks (`internal/webhook/v1beta1/
otcmachinetemplate_webhook.go`, `otcclustertemplate_webhook.go`) with the CAPI
topology dry-run exemption — the topology controller probes template changes
via an annotated server-side-apply dry-run to decide rotate-vs-patch, which
root-scope CRD CEL cannot see, so the original CEL rule broke every
ClusterClass-driven upgrade (`e0ce4af`); field-level CEL bounds remain in the
CRD. Enablement requires `CLUSTER_TOPOLOGY=true` on both the CAPI core and KCP
controllers. Live-verified: `otc-default` full demo rehearsal incl. worker
scaling via `spec.topology` (2026-07-10), and `otc-ha` 3-CP bring-up plus a
rolling in-place version upgrade `1.32.5 → 1.33.0` with zero downtime
(2026-07-12; see `docs/BACKLOG.md` and `demo/DEMO.md`). Usage docs:
`docs/clusterclass.md`.

## Cost warning

⚠️ Real OTC credentials create billable infrastructure (ECS ~€0.02–0.50/h, ELB
~€0.02/h, EIP ~€0.004/h, EVS ~€0.08/GB/mo; VPC free tier). **Always verify
resource deletion in the OTC console after testing.**

## Quick reference

### Dev loop
```bash
make docker-build IMG=localhost/cluster-api-provider-otc:dev
k3d image import localhost/cluster-api-provider-otc:dev -c capi-mgmt
make deploy IMG=localhost/cluster-api-provider-otc:dev   # namespace capotc-system
# rebuild iteration: reuse the :dev tag + `kubectl rollout restart` (unique
# tags pile build cache and have filled the disk / corrupted Docker mid-run)
```

### Status
```bash
kubectl get otccluster,otcmachine -A
kubectl describe otccluster <name>   # see per-resource conditions
kubectl logs -n capotc-system deployment/capotc-controller-manager -f
```

### Cluster shapes & samples
`templates/` is the single source for cluster shapes (clusterctl flavors):
`cluster-template.yaml` (EIP CP + shared NAT), `cluster-template-elb.yaml`
(shared-ELB-fronted CP; `-elb-ha` = 3 CP across 3 AZs),
`cluster-template-flatcar.yaml` (Flatcar node image — image resolved by name;
requires the Ignition feature gate), `cluster-template-external-ccm.yaml`
(external-mode OTC CCM, `Service type=LoadBalancer`),
`cluster-template-topology{,-ha}.yaml` (ClusterClass topology instances).
`config/samples/` keeps the non-shape pieces: `clusterclass-otc-*.yaml`,
the `addon-*.yaml` ClusterResourceSets (CNI/CCM/CSI),
`workers-autoscaler.yaml` (cluster-autoscaler annotations).

### Cleanup
```bash
kubectl delete cluster <name>
# then verify in the OTC console that no ECS/EIP/NAT/VPC resources remain
```
