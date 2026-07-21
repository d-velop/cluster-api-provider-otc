# ClusterClass (managed topologies)

ClusterClass turns the ~300-line per-cluster YAML stack into class +
instance: `clusterclass-otc-default.yaml` is the reusable blueprint
(applied once), and each cluster is a ~30-line `Cluster` with
`spec.topology` (`cluster-template-topology.yaml`). CAPI's topology
controller stamps out and continuously manages the underlying
`OTCCluster`, `KubeadmControlPlane`, `MachineDeployment`, and template
objects — do not edit those directly on a topology-managed cluster;
change the topology (or the class) instead.

The classic templates (`cluster-template*.yaml`) remain the default,
fully supported path. ClusterClass pays off with fleet size: one place
to change versions/flavors, upgrades via a single `spec.topology.version`
field, schema-validated knobs for cluster authors.

Two classes ship:

| Class | Control-plane endpoint | Replicas | Base |
| --- | --- | --- | --- |
| `otc-default` | EIP (single node) | 1 | `clusterclass-otc-default.yaml` |
| `otc-ha` | Shared ELB, 3-AZ spread | 3 (odd numbers only, for etcd quorum) | `clusterclass-otc-ha.yaml` |

EIP mode has no multi-control-plane mechanism at all — exactly one node
ever holds the endpoint, with no failover (see
`docs/design/2026-06-23-control-plane-elb-design.md`). `otc-ha` exists
specifically for the HA case; it is additive, not a replacement for
`otc-default`.

## Enablement

The topology controller is behind CAPI core's `CLUSTER_TOPOLOGY` feature
gate, and the `otc-default` class bootstraps Flatcar via Ignition, which
needs the kubeadm bootstrap provider's Ignition format gate:

```bash
# fresh management cluster
CLUSTER_TOPOLOGY=true EXP_KUBEADM_BOOTSTRAP_FORMAT_IGNITION=true clusterctl init

# existing management cluster: the topology gate is checked independently by
# CAPI core AND the kubeadm control-plane provider — enable it on BOTH
kubectl -n capi-system set env deployment/capi-controller-manager CLUSTER_TOPOLOGY=true
kubectl -n capi-kubeadm-control-plane-system set env \
  deployment/capi-kubeadm-control-plane-controller-manager CLUSTER_TOPOLOGY=true
```

(Provider-side there is nothing to enable — `OTCClusterTemplate` is
installed with the provider's CRDs.)

## Usage

```bash
kubectl apply -f config/samples/clusterclass-otc-default.yaml   # once
clusterctl generate cluster test-otc-topo --from templates/cluster-template-topology.yaml \
  --kubernetes-version v1.34.9 | kubectl apply -f -   # per cluster; costs money!
```

The `otc-default` class encodes: EIP control-plane endpoint + NAT
gateway, Flatcar image with Ignition bootstrap (kubelet/kubeadm from the
baked-in sysext — no package installs at boot), region eu-de,
AZ eu-de-01, `otc-credentials` identity. `cni: cilium` and the
`ccm: otc` / `csi: otc` addon opt-ins work unchanged — they are plain
labels on the Cluster object's metadata.

For a 3-node HA control plane, use `otc-ha` instead:

```bash
kubectl apply -f config/samples/clusterclass-otc-ha.yaml         # once
clusterctl generate cluster test-otc-topo-ha --from templates/cluster-template-topology-ha.yaml \
  --kubernetes-version v1.34.9 --control-plane-machine-count 3 | kubectl apply -f -  # per cluster; costs money!
```

`otc-ha` encodes a shared ELB endpoint, `failureDomains` across
`eu-de-01/02/03` (KCP spreads the 3 control-plane replicas across them),
and `serverGroupPolicy: anti-affinity` on workers. Same variable/patch
shape as `otc-default` — a cluster author moving between classes doesn't
need to relearn anything.

## Variables

Both classes expose the same three variables:

| Variable | `otc-default` default | `otc-ha` default | Effect |
| --- | --- | --- | --- |
| `controlPlaneFlavor` | `c3.large.2` | `c3.large.2` | ECS flavor of control-plane machines |
| `workerFlavor` | `c3.large.2` | `c3.large.2` | ECS flavor of `default-worker` machines |
| `imageName` | `capi-flatcar-k8s-1.34.9` | `capi-flatcar-k8s-1.34.9` | IMS image name for all machines (newest active image with that name); must be a Flatcar image with the kubernetes sysext (built by `hack/flatcar-image` + registered via `hack/terraform/bootstrap`) |

Control-plane/worker counts and the Kubernetes version are native
topology fields (`spec.topology.controlPlane.replicas`,
`spec.topology.workers.machineDeployments[].replicas`,
`spec.topology.version`), not variables. Everything else (region, VPC,
LB mode, AZ) is fixed by the class — changing it means a new or edited
class, which rolls the clusters using it. SSH keypairs are
provider-managed per cluster; there is no key variable.

## Upgrading a cluster's Kubernetes version

Flatcar bakes kubelet/kubeadm/kubectl into the image itself (systemd-sysext,
see `hack/flatcar-image`) — there is no apt-get install at boot. That means
a Kubernetes version bump is **also** an image swap, and the two must move
together in one patch:

```bash
kubectl patch cluster <name> --type=json -p '[
  {"op": "replace", "path": "/spec/topology/version", "value": "v1.35.6"},
  {"op": "replace", "path": "/spec/topology/variables", "value": [
    {"name": "imageName", "value": "capi-flatcar-k8s-1.35.6"}
  ]}
]'
```

KCP and the MachineDeployment then roll every replica one at a time (etcd
quorum preserved on `otc-ha`'s 3-CP control plane throughout). See
`demo/DEMO.md`'s Act 8 for a full walkthrough, live-rehearsed on
`otc-default` (single-CP) 2026-07-10; the `otc-ha` 3-CP version of this
walkthrough is written but not yet live-verified — see Limitations below.

## Validating class changes offline

`clusterctl alpha topology plan` runs the real topology engine without a
management cluster and prints the objects it would create:

```bash
clusterctl alpha topology plan \
  -f config/samples/clusterclass-otc-default.yaml \
  -f <(clusterctl generate cluster test-otc-topo --from templates/cluster-template-topology.yaml --kubernetes-version v1.34.9) \
  -o /tmp/topology-plan
```

If a live `ClusterClass` of the same name is already applied, this can trip
an unrelated CAPI indexer bug (`no index with name spec.topology.class`) —
delete the live copy first, or validate via
`kubectl apply --dry-run=server` against the live class instead (exercises
the real admission webhook, arguably stronger evidence anyway).

## Limitations

- `otc-default` (single-CP, EIP): live-verified on real OTC 2026-07-10,
  including the providerID fix (see `docs/BACKLOG.md`'s ClusterClass entry)
  and a full live rehearsal of the demo script (apply → scale to 3 workers
  → teardown).
- `otc-ha` (3-CP, shared ELB): live-verified on real OTC 2026-07-12 — 3-CP
  bring-up on `capi-flatcar-k8s-1.32.5` followed by a live in-place upgrade
  to `1.33.0` (see `docs/BACKLOG.md` for the two real bugs this rehearsal
  found and fixed).
- Template rotation: `OTCClusterTemplate`/`OTCMachineTemplate` specs are
  immutable — to change fixed infrastructure, create a new template and
  point the class at it (standard CAPI practice). Enforced by a Go
  validating webhook (`internal/webhook/v1beta1/otcmachinetemplate_webhook.go`,
  `otcclustertemplate_webhook.go`), not CRD CEL — CAPI's topology controller
  probes template changes via a server-side-apply dry-run marked with the
  `topology.cluster.x-k8s.io/dry-run` annotation, and CRD CEL cannot read
  that annotation to exempt it (root-scoped `x-kubernetes-validations` only
  exposes `name`/`generateName`/`namespace`/`labels` via `self.metadata`).
