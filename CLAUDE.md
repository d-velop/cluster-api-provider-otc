# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

Kubernetes Cluster API (CAPI) infrastructure provider for Open Telekom Cloud (OTC). Provisions workload clusters on OTC infrastructure (ECS, VPC, ELB, Security Groups) via declarative CRDs.

- **Module:** `github.com/d-velop/cluster-api-provider-otc`
- **Go:** 1.26 (`go.mod`)
- **CAPI:** `sigs.k8s.io/cluster-api v1.14.4` + the separately versioned `sigs.k8s.io/cluster-api/api` module at the same tag (Go types: `api/core/v1beta2`; our CRDs implement contract v1beta1, see `metadata.yaml`)
- **controller-runtime:** `v0.24.1` (k8s.io/* `v0.36.x` — the set CAPI v1.14 is built against; controller-runtime v0.25 needs k8s v0.37)
- **Scaffold:** kubebuilder v4, single-group layout (`api/v1beta1`, `internal/controller`)
- **OTC SDK:** `github.com/opentelekomcloud/gophertelekomcloud` (AK/SK auth)
- **Status:** Functional provider, evaluation project — workload clusters are E2E-verified on real OTC; public on GitHub with a tagged `v0.1.0` release; remaining work is release engineering (automated real-OTC e2e, branch protection, community docs), not core functionality. See `STATUS.md` for what's implemented vs. pending. Do not assume features listed in design docs are complete.

See also:
- `AGENTS.md` — kubebuilder rules (auto-generated files, scaffold markers, K8s logging conventions). Follow these when editing `api/`, `internal/controller/`, or `config/`.
- `README.md` — end-user install/usage.
- `STATUS.md` — current implementation state and known limitations.

## Architecture

### CRDs (api/v1beta1)
- **OTCCluster** — cluster-level infra: VPC, subnets, security groups, control-plane LB endpoint, credentials ref.
- **OTCMachine** — single ECS instance: flavor, image, subnet, security groups, root volume, optional floating IP.
- **OTCMachineTemplate** — template consumed by CAPI `MachineDeployment`/`MachineSet`.
- **OTCClusterTemplate** — infra-cluster template consumed by CAPI ClusterClass / managed topologies.

CAPI owner-reference flow: `Cluster` → `OTCCluster`, `Machine` → `OTCMachine`. Reconcilers wait for the core Cluster controller to set ownerRef before doing real work (search `otccluster_controller.go` for "Waiting for Cluster Controller to set OwnerRef" — line numbers drift).

### Controllers (internal/controller)
- `otccluster_controller.go` — reconciles VPC → subnets → security groups → control-plane EIP → NAT gateway (opt-out via `SkipNATGateway`) → opt-in control-plane ELB (shared or dedicated backend, selected by `Type` — see the LB constraint below) → addon config (CCM/CSI cloud.conf writers, driven by the `addonConfig` descriptors in `addonconfig.go`; per-addon specifics in `ccmconfig.go`/`csiconfig.go`). Sets `Status.Ready=true` once the endpoint is established (no certSAN patching — kubeadm's built-in `controlPlaneEndpoint` SAN covers the endpoint). Finalizer: `otccluster.infrastructure.cluster.x-k8s.io`. `reconcileDelete` tears everything down in dependency order (SGs → NAT/SNAT/EIP/gateway-subnet → LB children/LB → subnets → CP EIP → VPC → keypair+secret); see notes below.
- `otcmachine_controller.go` — reconciles ECS instance lifecycle. Async, non-blocking create (`SubmitInstanceCreate` + job polling via `OTCMachine.Status.JobID`); `MaxConcurrentReconciles: 5`. Fulfills the CAPI machine contract (providerID, addresses, Ready after ACTIVE). The delete path (drain LB member → async instance delete → FIP release → finalizer) lives in `otcmachine_controller_delete.go`.

### Cloud layer (pkg/cloud)
- `client.go` — thin wrapper producing authenticated `compute`, `network`, and ELB v3 service clients from AK/SK credentials. IAM endpoint derived per region: `iam.<region>.otc.t-systems.com/v3`.
- `scope/` — `ClusterScope` / `MachineScope`: bundle CAPI + OTC objects + OTC client for a reconcile. The constructors load credentials from the Kubernetes Secret referenced by `OTCCluster.Spec.IdentityRef` (required keys: `accessKey`, `secretKey`, `domainName`; optional `projectName` — falls back to `Spec.Region`) and fail without it, so `OTCClient` is never nil past construction and service code does not guard for it (externally managed clusters never reach scope construction). Tests inject a fake client via `ClusterScopeParams.OTCClient` / `MachineScopeParams.OTCClient`; a scope assembled by struct literal cannot persist (`PatchObject` errors).
- `services/networking/` — VPC, subnet, security group, floating IP (EIP), NAT gateway, and load balancer (ELB v3) reconcilers (idempotent create/lookup/delete).
- `services/compute/` — ECS instance, image lookup, and SSH keypair operations.

Controllers never call the OTC SDK directly — they go through a scope → service. New OTC operations belong in `pkg/cloud/services/<domain>/`.

## Common Commands

```bash
make build           # generate + fmt + vet + compile manager binary
make run             # run controller against current kubeconfig context
make test            # unit tests (envtest: downloads kubebuilder envtest binaries to bin/)
make test-e2e        # e2e (spins up Kind cluster `cluster-api-test-e2e`, tears down after)
make lint            # golangci-lint (custom build with logcheck plugin)
make lint-fix        # auto-fix
make manifests       # regenerate CRDs/RBAC from kubebuilder markers
make generate        # regenerate zz_generated.deepcopy.go
make docker-build IMG=...   # build container image
make deploy IMG=...         # kustomize build config/default | kubectl apply
```

**Run a single Go test:** `go test ./internal/controller/ -run TestControllers -v -ginkgo.focus="<describe text>"` (tests use Ginkgo v2 + Gomega; envtest needs `KUBEBUILDER_ASSETS` — set by `make test`, or run `make setup-envtest` first for IDE runs).

**After editing `*_types.go` or kubebuilder markers:** run `make manifests generate` — do **not** hand-edit `config/crd/bases/*.yaml`, `config/rbac/role.yaml`, or `zz_generated.*.go`.

## Local Dev Loop

Management cluster is **k3d** (see `README.md`); **e2e test clusters are Kind** (driven by Makefile). Don't conflate them.

```bash
# One-time: management cluster + CAPI core
k3d cluster create capi-mgmt --api-port 6550
clusterctl init                                   # CAPI core. For Flatcar add: EXP_KUBEADM_BOOTSTRAP_FORMAT_IGNITION=true
# clusterctl-installable as infrastructure-otc via `make release-manifests` (see README); make deploy is the dev path.

# Iterate (provider installs into namespace capotc-system as capotc-controller-manager)
make docker-build IMG=localhost/cluster-api-provider-otc:dev
k3d image import localhost/cluster-api-provider-otc:dev -c capi-mgmt
make deploy IMG=localhost/cluster-api-provider-otc:dev
kubectl logs -n capotc-system deployment/capotc-controller-manager -f
```

Credentials secret expected by `ClusterScope`:
```bash
kubectl create secret generic otc-credentials \
  --from-literal=accessKey=... --from-literal=secretKey=... --from-literal=domainName=OTC-EU-DE-...
```

## Important Constraints

- **Real OTC resources cost money.** Every created resource must have a corresponding delete path in its service package and be reachable from `reconcileDelete`. Delete order matters — OTC enforces dependencies (e.g. a NAT gateway or LB pins its subnet, so subnet delete 409s until they're gone). Most steps are best-effort (log + leak an orphan) rather than blocking the finalizer forever, to survive OTC platform bugs like NAT gateways stuck in `PENDING_CREATE`; LB and subnet deletes are the fatal exceptions. Read the ordering comments in `reconcileDelete` before changing sequence.
- **Control-plane LB has two supported backends, selected by `OTCCluster.Spec.ControlPlaneLoadBalancer.Type`.** Both implement the `lbBackend` interface in `loadbalancer.go` directly against the SDK; `loadbalancer_service.go` drives one state machine over either. OTC exposes shared and dedicated ELBs as two distinct products with separate APIs — terraform models them as separate resources (`opentelekomcloud_lb_loadbalancer_v2` for shared, `_v3` for dedicated); there is no in-resource "type" field to mirror, so the CRD's `Type` string is our own discriminator (idiomatic for a CAPI provider — cf. CAPA's `loadBalancerType`). Compare against the `infrav1.LoadBalancerType{Shared,Dedicated}` constants, never string literals. `Type` is immutable per-cluster (the backend client and built LB IDs differ).
  - **`shared`** (default) — classic Neutron LBaaS v2 (`openstack.NewELBV2`, `openstack/networking/v2/extensions/lbaas_v2/*`, code in `loadbalancer_shared.go`). Async: every child mutation drives the LB to `PENDING_UPDATE`, so the reconcile waits for `ACTIVE` between each step. EIP bound separately to the VIP port. Needs the Neutron LBaaS actions granted via the ELB FullAccess system role in `hack/terraform/bootstrap/iam.tf` (fine-grained `elb:*` does **not** satisfy the Neutron policy engine). **eu-de's v3 endpoint is dedicated-only** — it rejects a shared (`guaranteed=false`) create with `SYS.0400`, so shared MUST go through v2.
  - **`dedicated`** — single-tenant ELB v3 (`openstack.NewELBV3`, `openstack/elb/v3/*`, code in `loadbalancer_dedicated.go`), always created with `guaranteed=true`. Requires `availabilityZones` and the subnet's neutron network/subnet IDs.
  - If a create fails, treat it as a permissions/API-path bug for that backend — not a reason to silently switch `Type` (which is immutable anyway).
- **Credentials:** never log `accessKey`/`secretKey`. Don't add them to events or status fields.
- **`Status.Ready` is set** only once the control-plane endpoint (EIP or ELB) is established. On unrecoverable reconcile errors the code leaves `Status.Ready=false` and expects the operator to delete + retry, rather than looping. Don't flip Ready earlier in the flow.
- **Reference implementations:** terraform-provider-opentelekomcloud (github.com/opentelekomcloud) uses the same SDK — consult it for auth patterns, API quirks, and endpoint wiring before inventing new ones.

## Work Style

- Short, precise output. Show each step briefly.
- Verify APIs/markers before using them — kubebuilder scaffolding has strict expectations; see `AGENTS.md`.
- Ask when requirements are unclear rather than guessing.
- Write tests where feasible (unit for logic, envtest for reconciler behavior).
