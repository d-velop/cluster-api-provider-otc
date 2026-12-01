# Roadmap: path to a production-grade provider

Prioritized TODO list for taking cluster-api-provider-otc from "functional,
live-verified evaluation project" to a provider someone can run production
workload clusters on. Synthesized from the 2026-07-13 comparative review
against CAPO v0.14.6, CAPH v1.1.7, and CAPA v2.12.1 plus the existing
[BACKLOG](BACKLOG.md). Ordered by milestone; within a milestone, by impact.

Legend: each item names the problem, not just the task — if the problem
stops existing some other way, the item is done.

## M1 — Correctness & safety (before anyone else runs this)

These are the items where the current behavior can destroy or leak paid
infrastructure or silently strand a cluster.

- [x] **Uniform ownership markers on every created resource** (2026-07-13,
  unit-tested; needs a live e2e pass — the ECS `server_tags` create and the
  new `ecs:cloudServerTags:*` IAM actions in `hack/terraform/bootstrap/iam.tf`
  are unverified live). What landed: VPC adoption by derived name now
  requires the `capotc-cluster=<ns>.<name>` tag and fails loud on an untagged
  same-name VPC (explicit `spec.network.vpc.name`/`.id` stays BYO-adopt); the
  SG description marker is namespace-qualified; CP-EIP, NAT-EIP, and LB names
  are namespace-qualified (`<ns>-<cluster>-cp` / `-nat`, mirroring
  KeyPairName); ECS creates stamp a `capotc-cluster` server tag that orphan
  recovery verifies before adopting. Subnet/NAT-gateway/SNAT/LB-children
  lookups were already parent-scoped. **Migration caveat:** resources created
  by earlier versions (old names / old SG marker / untagged instances) are no
  longer adopted — mid-life upgrades of existing clusters recreate them and
  leak the old ones; tear down before upgrading.
- [x] **`failureReason`/`failureMessage` on OTCClusterStatus** (2026-07-13).
  `ClusterStatusError`/`CreateError` + set-once failure fields, populated at
  the NAT and LB `ProvisioningTimeout` sentinels; machines already had this.
- [x] **Survive `clusterctl move` / etcd restore with in-flight jobs**
  (2026-07-13, partial). Instances are now server-tagged at submit and
  recovery verifies the tag (see ownership item above), and the 403 fallback
  logs a loud ERROR naming the duplicate-create consequence. Residual: a
  create job RUNNING at pivot time whose instance is not yet visible under
  the Machine name can still double-create — inherent to the async-job
  design; document in the move runbook.
- [x] **`clusterctl move` label on the SSH-key Secret** (2026-07-13). The
  keypair lifecycle note lives on storePrivateKey; existing clusters need the
  label added manually before their first pivot.
- [x] **Leak observability on best-effort teardown** (DONE 2026-07-21).
  Every log-and-continue leak site in `DeleteNetwork` (CP/NAT EIP, NAT
  gateway, SNAT rule, NAT subnet, LB children, in-use subnet, VPC) now also
  emits an `OrphanedResource` Warning event on the owning Cluster and bumps
  the `otc_orphaned_resources_total{resource}` counter (`recordOrphan` in
  `network_delete.go`); alert on non-zero. Unit-tested (events per leaked
  resource; counter series).
- [x] **Validate the bootstrap secret `format` key** (DONE 2026-07-21).
  `fetchBootstrapData` rejects any `format` other than
  cloud-config/ignition/absent; the machine controller withholds the ECS
  create with `InstanceReady=False (InvalidBootstrapFormat)` + Warning event
  (same shape as the InvalidNetworkRef guard) instead of booting a node that
  never joins. Unit-tested (all format cases).
- [x] **Move the residual `self == oldSelf` CEL on
  `controlPlaneLoadBalancer.type` out of the OTCClusterTemplate CRD** into
  the webhooks (DONE 2026-07-21; details in BACKLOG).
- [x] **CCM/CSI config hardening** (DONE 2026-07-21; details in BACKLOG):
  workload `cloud.conf` Secrets re-sync on credential rotation (keyed on the
  credentials Secret's `resourceVersion`), and the addon tail runs the CSI
  writer even when the CCM writer errors.

## M2 — Ecosystem contract & day-1 UX

Everything CAPI users expect from any provider; mostly small, high-leverage.

- [x] **clusterctl flavor templates** (DONE 2026-07-21). `templates/` ships
  7 flavors (default/elb/elb-ha/external-ccm/flatcar/topology/topology-ha)
  converted from the static samples: `${CLUSTER_NAME}`/`${KUBERNETES_VERSION}`
  /machine-count vars plus required OTC vars (CAPO-style, no defaults —
  clusterctl errors listing missing ones: `OTC_REGION`, `OTC_IMAGE_ID`,
  flavors, AZ); the apt repo minor series is derived from
  `${KUBERNETES_VERSION}` at boot so one variable stays authoritative;
  runtime shell vars are `$$`-escaped against clusterctl's envsubst.
  `make release-manifests` copies templates + the ClusterClass assets into
  `out/`; README documents `clusterctl generate cluster --flavor`. All 7
  verified rendering via `clusterctl generate cluster --from`. Since
  resolved: the templates ship as release assets (M3, `v0.1.0`), and
  `templates/` is the single source for cluster shapes — the
  `config/samples` cluster-template copies were removed, so there is no
  drift risk. `config/samples/` keeps the add-ons and ClusterClasses.
- [x] **Scale-from-zero auto-capacity** (DONE 2026-07-21). New
  `OTCMachineTemplateReconciler` resolves the template's ECS flavor (Nova
  flavors GET; OTC flavor IDs equal names) into
  `OTCMachineTemplate.status.capacity` {cpu, memory} once (spec is
  immutable, so set-once). Credentials come via the template's owner
  Cluster → OTCCluster identityRef; templates without an owner are skipped
  until CAPI core sets the ownerRef. `capacity.*` annotations demoted to
  optional overrides in docs/autoscaling.md + the sample. `nodeInfo`
  deliberately not populated (needs image OS/arch introspection — add if a
  mixed-OS pool ever materializes). Live autoscaler scale-from-zero run
  still pending (costs money), tracked with M3's e2e work.
- [x] **Respect `cluster.x-k8s.io/managed-by` + BYO-VPC verified live**
  (DONE 2026-07-21). Annotated OTCClusters are skipped entirely (no
  finalizer, no status writes; deletion releases our finalizer without
  cloud teardown — the check is in-reconcile, not a builder predicate,
  precisely so that deletion path still runs). Unit-tested. BYO-VPC
  live-verified (run `byo0721`, new `hack/vpc-create` tool): external
  VPC+subnet adopted by ID, cluster Ready, machine Running, teardown left
  the user's VPC/subnet untouched (twice), zero other leaks. Two BYO
  prerequisites discovered and documented: user subnets MUST carry DNS
  resolvers (a DNS-less subnet hangs cloud-init in apt — the node boots
  but nothing listens), and with `skipNATGateway` machines need
  `floatingIP: true` for boot-time egress. Bonus: the same run live-proved
  the race-free kubelet `--provider-id` mechanism — the node registered
  with its providerID already set.
- [x] **`allowedCIDRs` for the control-plane endpoint** (DONE 2026-07-21).
  `spec.controlPlaneAllowedCIDRs`: the default CP security group's 6443
  rule becomes one rule per CIDR instead of 0.0.0.0/0 (both endpoint
  modes; the ELB health-probe rule stays). Empty = open (opt-in).
  Create-time only (SG rules aren't re-diffed on spec change); ignored
  when spec.network.securityGroups brings custom groups; CIDR syntax
  validated at admission (webhook — CEL has no CIDR parser). Documented
  caveat: behind a shared ELB the filter only bites when the listener
  preserves client source IPs. Unit + envtest covered; live check rides
  the next bring-up.
- [x] **`--watch-filter` predicates + concurrency flags** (DONE 2026-07-21).
  `--watch-filter` (CAPI `cluster.x-k8s.io/watch-filter` label, enforced via
  `predicates.ResourceNotPausedAndHasFilterLabel` on all three controllers) +
  `--otccluster-concurrency` (default 1) / `--otcmachine-concurrency`
  (default 5, was hardcoded). Caveat documented in the flag help: with a
  filter set, label every watched object incl. the credentials Secret, or
  rotation loses its immediate re-reconcile.
- [x] **CAPI version strategy — decided + bumped (2026-07-21).** Dependency
  bumped v1.7.8 → **v1.13.4** (controller-runtime v0.23.3, k8s.io/* v0.35.4)
  while still pre-public, so the breaks were free. Strategy: **Go types on
  `api/core/v1beta2`** (forced — v1.13 removed the v1beta1-typed util/
  predicates helpers), **our CRDs stay on contract `v1beta1`**
  (metadata.yaml unchanged; supported upstream until ~v1.19), and our
  provider-local `metav1.Condition`s are already v1beta2-shaped — no
  conversion needed when we adopt contract v1beta2 as a deliberate,
  pre-1.0 API change (tracked for the public release). Migration notes:
  predicates take a scheme and `ClusterUnpausedAndInfrastructureReady` →
  `ClusterPausedTransitionsOrInfrastructureProvisioned`;
  `Cluster.Status.InfrastructureReady` →
  `Status.Initialization.InfrastructureProvisioned *bool`;
  `Machine.Spec.FailureDomain` `*string`→`string`;
  `Spec.InfrastructureRef` is now a value-typed
  `ContractVersionedObjectReference` (`IsDefined()`, no apiVersion);
  `topology.ShouldSkipImmutabilityChecks` → `topology.IsDryRunRequest`;
  template `metadata` embeds need `omitzero` (v1beta2 ObjectMeta carries
  CEL `MinProperties=1`). Operational floor: the mgmt cluster's CAPI core
  must serve `cluster.x-k8s.io/v1beta2` (CAPI ≥ v1.11; current `clusterctl
  init` does). **Live-verified 2026-07-21** (run `e2e0721`, mgmt core
  upgraded to v1.13.4 first): infra Ready ~2.5 min, both machines Running,
  cross-node CNI OK, capacity controller populated both templates
  (`c3.large.2` → cpu:2/memory:4Gi), clean teardown, zero leaks. One
  pre-existing bug surfaced and fixed: the samples' providerID self-patch
  raced node registration (single-shot `kubectl patch` right after
  `kubeadm join`, before the kubelet registers the Node — 404s and
  cloud-init moves on; the worker lost the race on v1.34.9). Fix: the
  Ubuntu samples/templates (default/elb/elb-ha) now set providerID
  race-free via the kubelet `--provider-id` flag (`/etc/default/kubelet`
  in preKubeadmCommands, the external-ccm mechanism); the Flatcar sample +
  ClusterClasses keep the self-patch wrapped in a 2-min retry loop
  (whether the Flatcar sysext kubelet sources /etc/default/kubelet is
  unverified — convert once proven live).
  **Bumped again 2026-12-01** to CAPI **v1.14.4** (controller-runtime
  v0.24.1, k8s.io/* v0.36.7; `sigs.k8s.io/cluster-api/api` is now a separate
  module required at the same tag). controller-runtime v0.25 / k8s v0.37 are
  held back until a stable CAPI release targets them. Contract stays
  `v1beta1`. Not yet live-verified on real OTC.
- [x] **Shrink Secrets RBAC — scoped to actual use (2026-07-21).** Dropped
  `update` (nothing used it: the SSH Secret is Create-once, finalizers use
  Patch, the CCM/CSI writers hit the workload cluster's own client);
  the OTCMachine marker is now `get` only. Remaining verbs are each
  load-bearing and documented at the markers: get/list/watch (credentials
  + rotation watch + bootstrap/kubeconfig reads), create/delete
  (`<cluster>-ssh-private-key`), patch (credentials teardown finalizer).
  Residual (deliberate): reaching peers' read-only posture means dropping
  the generated-keypair feature for CAPO-style `sshKeyName` and the
  credentials finalizer — a feature trade-off, not a cleanup; decide with
  the public-release API pass.

## M3 — Release engineering & trust

What makes strangers willing to run it. **Decisions settled 2026-07-21**
(joint review): public home is **github.com/d-velop/cluster-api-provider-otc**
(module path already matches — no rename); the public repo starts from a
**fresh root commit** (private repo keeps full history internally; nothing
old can leak, incl. the Cilium sample TLS keys in history);
`docs/review-2026-07-05.md` is **excluded** from the public tree (alongside
the already-gitignored `docs/superpowers/` and `demo*/`; `docs/design/`
ships deliberately, see BACKLOG); CI is
**GitHub Actions, PR-scope only** initially (build/lint/unit/envtest) —
nightly real-OTC e2e is a follow-up pending org security sign-off on cloud
credentials in Actions.

- [x] **Execute the migration** (DONE 2026-07-21): public repo created from
  a fresh root commit of the tree minus exclusions.
- [ ] **Branch protection on `main`**: not configured (checked 2026-12-01).
  Require the PR checks before merge.
- [x] **CI on every PR** (DONE 2026-07-21): GitHub Actions — lint,
  unit/envtest, and the Kind e2e smoke suite, on PRs and pushes to `main`.
- [x] **Tagged releases** (DONE 2026-07-21, `v0.1.0`): the tag-triggered
  release workflow pushes the controller image to
  `ghcr.io/d-velop/cluster-api-provider-otc` and attaches
  `infrastructure-components.yaml`, `metadata.yaml`, the flavor templates and
  the ClusterClass assets; the README quick start installs from the release.
  Next: a release carrying the 2026-12-01 dependency update (a minor bump
  needs a new `releaseSeries` entry in `metadata.yaml`).
- [ ] **Dependency automation**: no Dependabot/Renovate; the 2026-12-01
  update was manual.
- [ ] **CAPI e2e test framework**: QuickStart / Self-hosted /
  clusterctl-upgrade specs; ideally a nightly run against a real OTC tenant
  (CAPH does exactly this against Hetzner). The current `make test-e2e` is a
  scaffold-level smoke test.
- [ ] **Docs & community files** (partial): quick-start against a real
  release is done, and SECURITY.md routes reports through GitHub Security
  Advisories. Still missing: generated API reference, CONTRIBUTING.md,
  OWNERS/maintainers (or CODEOWNERS), version/compat matrix
  (provider ↔ CAPI ↔ k8s).
- [ ] **MachineHealthCheck remediation verified live** (out-of-band deletion
  detection currently rides on resync latency — document or fix).

## M4 — Feature depth (pull-driven; all reviewed + deliberately parked 2026-07-21)

- [ ] Bastion host — parked; `floatingIP: true` + `kubectl debug` cover
  current needs; build when a user forbids public node IPs.
- [ ] Identity-CRD tier for multi-tenancy — parked with design note: the
  future shape is `identityRef.kind` (defaulting `Secret`) + a
  cluster-scoped `OTCClusterIdentity` with `allowedNamespaces` selector,
  Secret in the controller namespace (CAPO/CAPA pattern). Additive later —
  no ossification risk in the current `identityRef {name}` shape.
- ~~Spot/interruptible ECS~~ — **moot, removed 2026-07-21**: verified (SDK
  + OTC pricing pages) that OTC offers no spot model at all — only
  Elastic/Reserved/Reserved-Upfront. The 2026-07-13 review's claim
  confused OTC with Huawei Cloud (its technology base, which does have
  spot). Revisit only if OTC ever launches a spot offering.
- [ ] Worker-only failure domains — parked; if an asymmetric topology ever
  materializes (e.g. per-AZ flavor availability), add an additive parallel
  field rather than breaking `failureDomains []string` — no ossification
  risk, so no pre-public pressure.
- [ ] Multi-NIC / additional networks (CAPO `ports`-style) — parked;
  cleanly additive; the support surface (per-NIC SGs, kubelet `--node-ip`,
  CNI interface detection) is only worth carrying for a concrete topology.
- [ ] Adopt-existing-LB / additional listener ports (CAPH-style) — parked;
  the BYO-adopt pattern (proven for VPC/subnets) extends naturally when an
  enterprise brings a pre-provisioned ELB.

## Explicitly not planned (documented decisions)

- **OTCMachinePool** — no native OTC scaling-group primitive; follows CAPO.
  See `docs/design/2026-07-05-autoscaler-vs-machinepool-design.md`.
- **Mutating webhooks** — defaulting stays in CRD markers (CAPO's model).
- **CCM/CSI as controller-managed addons beyond the config writers** —
  delivery stays CRS/CAAPH territory.
- **kube-vip as the control-plane endpoint** — closed won't-build
  (2026-07-21): the shared-ELB HA path is live-proven (incl. rolling
  upgrades) and near-free at this scale, while kube-vip on OTC would need
  provider-managed VIP ports + `allowed_address_pairs` maintenance on
  every CP NIC with no peer-provider precedent. Users can still deploy
  kube-vip themselves on BYO terms.
