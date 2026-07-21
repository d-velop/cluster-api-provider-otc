# ClusterClass Support (`otc-default`) — Design

**Date:** 2026-07-09
**Status:** Approved (brainstorming session 2026-07-09)
**Amendment (2026-07-09, post-implementation):** the class base switched from
Ubuntu to **Flatcar/Ignition** (user decision for the demo): image
`capi-flatcar-k8s-1.33.0`, `format: ignition`, Flatcar preKubeadmCommands —
copied from `cluster-template-flatcar.yaml` instead of `cluster-template.yaml`.
Requires `EXP_KUBEADM_BOOTSTRAP_FORMAT_IGNITION=true` on CAPI core in addition
to `CLUSTER_TOPOLOGY=true` (and, as discovered below, on the KCP
controller/webhook too). Everything else (EIP+NAT base, variables, names)
unchanged.

**Amendment (2026-07-09, live verification):** the providerID mechanism
copied from `cluster-template-flatcar.yaml` (a pre-kubeadm-init
`/etc/kubeadm.yml` file patch via python3) turned out to be silently broken —
Flatcar's sysext bundles kubelet/kubeadm/kubectl but not python3. Fixed in
both files: moved to `postKubeadmCommands` (the proven Ubuntu `kubectl patch
node` pattern) with `grep`/`cut` replacing python3 for JSON extraction. Full
live E2E (cluster `test-otc-topo`) confirmed both CP and worker Machines
reach `phase=Running` with providerID correctly matched. `CLUSTER_TOPOLOGY`
must be enabled on **two** CAPI-core deployments independently
(`capi-controller-manager` and `capi-kubeadm-control-plane-controller-manager`
— the KCP webhook gates `KubeadmControlPlaneTemplate` separately). See
`docs/BACKLOG.md`'s ClusterClass entry for the full incident detail.

**Amendment (2026-07-10, HA extension):** added a second, additive class,
`otc-ha` (`config/samples/clusterclass-otc-ha.yaml` +
`cluster-template-topology-ha.yaml`) — 3-CP control plane on a shared ELB
with 3-AZ spread, since EIP mode has no multi-CP mechanism at all (see
`docs/design/2026-06-23-control-plane-elb-design.md`). Its `imageName`
default is deliberately one Kubernetes minor behind `otc-default`
(`capi-flatcar-k8s-1.32.5` vs. `1.33.0`), to demo a live version+image
upgrade via `spec.topology`. `otc-default` itself is unchanged and
live-rehearsed end-to-end (full demo script, Acts 1-7) the same day.
`otc-ha`'s own live rehearsal is blocked on registering the second Flatcar
image — a federated-identity IAM/OBS permission gap, not a bug in this
class or the provider. Full diagnosis in `docs/BACKLOG.md`'s ClusterClass
entry.
**Backlog item:** P3 "ClusterClass / managed-topology support"

## Problem

Every workload cluster today is a hand-wired stack of ~8 objects (~300 lines
of YAML), copied and renamed per cluster. Fleet-wide changes (Kubernetes
version, kubeadm flags, flavors) mean editing every stack. CAPI's ClusterClass
/ managed-topology feature turns this into class + instance: a reusable
`ClusterClass` blueprint plus a ~30-line `Cluster` with `spec.topology` that
CAPI's topology controller expands and continuously manages.

## Decisions (from brainstorming)

| Decision | Choice |
| --- | --- |
| Scope | Provider contract **+ one curated class**; classic templates stay the default path |
| Variables | Lean: `controlPlaneFlavor`, `workerFlavor`, `imageName` (SSH keypairs are provider-managed per cluster — no variable; CP/worker counts and k8s version are native topology fields) |
| Class base | Mirrors `cluster-template.yaml`: EIP control-plane endpoint + NAT gateway, Ubuntu image, eu-de / eu-de-01, `initConfiguration: {}` / `joinConfiguration: {}` (KCP rollout fix), providerID `preKubeadmCommands` patch. One deliberate deviation: the class selects the image by **name** (`Standard_Ubuntu_22.04_latest`) instead of the classic template's region-locked UUID — required for the `imageName` variable patch and more portable |
| Immutability | CEL `XValidation` (`self == oldSelf`) exactly like `OTCMachineTemplate` — no webhook |
| Verification | Envtest + `clusterctl alpha topology plan` (offline). **Live e2e deferred** — see Out of Scope |

## Component 1: `OTCClusterTemplate` API type

The entire provider-side contract. New file
`api/v1beta1/otcclustertemplate_types.go`, mirroring the
`OTCMachineTemplate` pattern verbatim:

```go
// OTCClusterTemplateSpec defines the desired state of OTCClusterTemplate
type OTCClusterTemplateSpec struct {
	// Template is the OTCCluster template.
	Template OTCClusterTemplateResource `json:"template"`
}

// OTCClusterTemplateResource describes the data needed to create an OTCCluster from a template
type OTCClusterTemplateResource struct {
	// Standard object's metadata (labels/annotations) applied to OTCClusters
	// created from this template — required by the infra-cluster-template
	// contract for label/annotation propagation (ClusterClass topology).
	// +optional
	ObjectMeta clusterv1.ObjectMeta `json:"metadata,omitempty"`

	// Spec is the OTCClusterSpec. It is immutable per the CAPI contract:
	// change a cluster template by creating a new OTCClusterTemplate, not by
	// editing this one in place. Metadata above stays mutable.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="OTCClusterTemplate spec.template.spec is immutable"
	Spec OTCClusterSpec `json:"spec"`
}
```

Root type carries the same markers as the machine template
(`+kubebuilder:resource:path=otcclustertemplates,scope=Namespaced,categories=cluster-api`
and `+kubebuilder:metadata:labels=clusterctl.cluster.x-k8s.io/move=`),
registered in `SchemeBuilder`. No reconciler, no webhook — pure data
consumed by CAPI's topology controller. `make manifests generate` produces
the CRD and deepcopy.

Note: the template's inner `controlPlaneEndpoint` stays zero; our controller
sets it on the *stamped* `OTCCluster` as today. The existing OTCCluster
webhook (identityRef checks, immutable region/vpc once Ready) applies to
stamped objects unchanged.

## Component 2: curated class — `config/samples/clusterclass-otc-default.yaml`

One multi-document file (clusterctl naming convention `clusterclass-*.yaml`)
containing:

1. **`OTCClusterTemplate` `otc-default-cluster`** — region `eu-de`, VPC cidr
   `192.168.0.0/16`, `identityRef: otc-credentials`, EIP endpoint (no
   `controlPlaneLoadBalancer`), NAT gateway on (no `skipNATGateway`) — the
   values from `cluster-template.yaml`'s `OTCCluster`.
2. **`KubeadmControlPlaneTemplate` `otc-default-control-plane`** — the KCP
   `kubeadmConfigSpec` from `cluster-template.yaml` including
   `initConfiguration: {}`, `joinConfiguration: {}` and the providerID
   `preKubeadmCommands` patch. No `replicas`/`version` (topology fields).
3. **`OTCMachineTemplate` `otc-default-control-plane-machine`** — flavor
   `c3.large.2` (patched), `image.name` placeholder (patched),
   `availabilityZone: eu-de-01`.
4. **`OTCMachineTemplate` `otc-default-worker-machine`** — same shape.
5. **`KubeadmConfigTemplate` `otc-default-worker-bootstrap`** — the worker
   `joinConfiguration` + providerID patch from `cluster-template.yaml`.
6. **`ClusterClass` `otc-default`** wiring 1–5:
   - `infrastructure.ref` → OTCClusterTemplate
   - `controlPlane.ref` → KubeadmControlPlaneTemplate,
     `controlPlane.machineInfrastructure.ref` → CP OTCMachineTemplate
   - `workers.machineDeployments[0].class: default-worker` → worker
     bootstrap + machine templates
   - **Variables** (OpenAPI-schema'd, with defaults):
     - `controlPlaneFlavor` (string, default `c3.large.2`)
     - `workerFlavor` (string, default `c3.large.2`)
     - `imageName` (string, default `Standard_Ubuntu_22.04_latest` —
       `ImageRef.Name` resolves to the newest active image of that name)
   - **Patches** (JSON patches with `valueFrom.variable`):
     - `controlPlaneFlavor` → CP OTCMachineTemplate
       `/spec/template/spec/flavor` (selector `matchResources.controlPlane: true`)
     - `workerFlavor` → worker OTCMachineTemplate
       `/spec/template/spec/flavor` (selector
       `machineDeploymentClass.names: [default-worker]`)
     - `imageName` → both OTCMachineTemplates
       `/spec/template/spec/image/name`

Everything not listed as a variable is fixed by the class; changing it means
editing the class (which rolls managed clusters) — that is the feature.

## Component 3: instance sample — `config/samples/cluster-template-topology.yaml`

```yaml
apiVersion: cluster.x-k8s.io/v1beta1
kind: Cluster
metadata:
  name: test-otc-topo
  namespace: default
spec:
  clusterNetwork:
    pods:
      cidrBlocks: ["10.244.0.0/16"]
    services:
      cidrBlocks: ["10.96.0.0/12"]
  topology:
    class: otc-default
    version: v1.33.0
    controlPlane:
      replicas: 1
    workers:
      machineDeployments:
        - class: default-worker
          name: md-0
          replicas: 1
    # variables:              # optional — defaults apply
    #   - name: workerFlavor
    #     value: c4.large.2
```

`ccm: otc` / `csi: otc` opt-in works unchanged: the labels go on
`Cluster.metadata.labels` as today (the config-writer watches the Cluster
object's labels; the topology controller manages `spec`, not the Cluster's
own metadata).

## Component 4: verification (no OTC cost)

- **Envtest** in `internal/controller/cel_validation_test.go` (where the
  OTCMachineTemplate CEL immutability tests live): create an
  `OTCClusterTemplate`; update the inner `spec.template.spec` (e.g. region)
  → rejected with the CEL message; update `spec.template.metadata.labels` →
  accepted.
- **`clusterctl alpha topology plan`** — runs the real topology engine
  offline against the class + instance YAML and prints the objects it would
  create:

  ```bash
  clusterctl alpha topology plan \
    -f config/samples/clusterclass-otc-default.yaml \
    -f config/samples/cluster-template-topology.yaml \
    -o /tmp/topology-plan
  ```

  Gate: the output contains a valid `OTCCluster`, `KubeadmControlPlane`, and
  `MachineDeployment` with variables substituted (flavors, image name).
- Full gate suite: `make manifests generate` diff-clean, `go build ./...`,
  `go vet ./...`, `make lint`, `go test ./...`.

## Component 5: docs

- `docs/clusterclass.md` — what ClusterClass is (short), enablement
  (`CLUSTER_TOPOLOGY=true clusterctl init` or enabling the feature gate on an
  existing capi-controller-manager), the variables table, how upgrades and
  scaling flow through `spec.topology`, the topology-plan verification
  command, and the note that classic templates remain the default path.
- `README.md` — add `cluster-template-topology.yaml` +
  `clusterclass-otc-default.yaml` to the template overview list with a
  one-liner and a pointer to `docs/clusterclass.md`.
- `docs/BACKLOG.md` — check off the P3 item, note live e2e deferred.

## Out of scope (deliberate)

- **Live e2e** — deferred by decision. Recipe when wanted: mgmt cluster needs
  `CLUSTER_TOPOLOGY=true`; apply class + instance sample via the standard
  `/verify` flow (unique cluster name), expect the same timeline as
  `cluster-template.yaml`; teardown = `kubectl delete cluster` (topology
  controller owns the children).
- A second class (ELB base) — add later if needed; additive.
- Migrating classic `cluster-template*.yaml` samples to topologies.
- Webhook-based template validation (CEL suffices, proven pattern).
- MachinePool classes (we deliberately have no OTCMachinePool).
