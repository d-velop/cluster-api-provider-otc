# Autoscaling

This provider uses **cluster-autoscaler** with its `clusterapi` cloud provider to
scale worker `MachineDeployment`s. cluster-autoscaler adjusts a
`MachineDeployment`'s replica count through the Cluster API `scale` subresource;
the OTC provider then provisions or removes `OTCMachine`s to match. **No
provider-side configuration or code is involved** — enabling autoscaling is
purely a matter of annotating the `MachineDeployment` and deploying
cluster-autoscaler.

> **Why not `MachinePool`?** `MachinePool` is only idiomatic for clouds with a
> native scaling-group primitive (AWS ASG, Azure VMSS, GCP MIG). OTC has no such
> primitive that fits the Cluster API `MachinePool` contract — the same gap
> upstream OpenStack (CAPO) has, which is why CAPO ships no native
> `OpenStackMachinePool` either. We follow that convention: elastic node pools
> come from cluster-autoscaler over `MachineDeployment`, not a bespoke
> `OTCMachinePool`. See
> `docs/design/2026-07-05-autoscaler-vs-machinepool-design.md`.

## Annotating a MachineDeployment

Annotations go on the **`MachineDeployment`** (the scalable resource), never on
`OTCMachineTemplate`. See `config/samples/workers-autoscaler.yaml` for a
complete example.

| Annotation | When | Meaning |
|---|---|---|
| `cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size` | always | Lower bound; autoscaler never scales below it. |
| `cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size` | always | Upper bound; autoscaler never scales above it. |
| `capacity.cluster-autoscaler.kubernetes.io/cpu` | optional override | vCPU of a node from this pool's flavor. |
| `capacity.cluster-autoscaler.kubernetes.io/memory` | optional override | RAM of a node (e.g. `4G`). |
| `capacity.cluster-autoscaler.kubernetes.io/ephemeral-disk` | optional | Ephemeral storage (e.g. `100Gi`). |
| `capacity.cluster-autoscaler.kubernetes.io/maxPods` | optional | Max pods per node. |

**Omit `spec.replicas`** on an autoscaler-managed `MachineDeployment` so the
autoscaler is the sole writer of the count. If you pin `replicas`, a provider
reconcile will fight the autoscaler.

**Scale-from-zero** (`min-size: "0"`): with no running nodes the autoscaler has
nothing to inspect, so it simulates scheduling against a virtual node. The
provider populates that node's cpu/memory automatically: the
OTCMachineTemplate controller resolves the pool's ECS flavor once and writes
`OTCMachineTemplate.status.capacity` (CAPI's opt-in infra-template contract;
requires the template's owning Cluster to exist, since the flavor lookup uses
that cluster's credentials). The `capacity.*` annotations are no longer
required — set them only to **override** the resolved values (annotations win
over `status.capacity` in the autoscaler), or for `ephemeral-disk`/`maxPods`,
which the provider does not populate.

## Availability zones

A `MachineDeployment` is single-failure-domain: all its nodes land in one AZ. For
elastic capacity across AZs, create **one autoscaling `MachineDeployment` per AZ**
(each is its own autoscaler node group). See `STATUS.md` for AZ-spread details.

## Anti-affinity vs. max-size

If a pool sets `serverGroupPolicy: anti-affinity` on its `OTCMachineTemplate`,
each node lands on a distinct host. A hard anti-affinity group cannot grow beyond
the number of available hosts in the AZ, so set `max-size` accordingly.

## Deploying cluster-autoscaler

Deploy cluster-autoscaler with `--cloud-provider=clusterapi`. It needs access to
**both** the management cluster (to read/scale Cluster API objects) and the
workload cluster (to see pending pods and nodes). Follow the upstream Cluster API
autoscaling guide for the full deployment manifest and kubeconfig wiring:
<https://cluster-api.sigs.k8s.io/tasks/automated-machine-management/autoscaling>.

The one OTC-specific requirement: the autoscaler's ServiceAccount must be able to
read this provider's machine templates. Add these rules to its `ClusterRole` (on
the management cluster):

```yaml
- apiGroups: ["infrastructure.cluster.x-k8s.io"]
  resources: ["otcmachinetemplates"]
  verbs: ["get", "list", "watch"]
```

(The `clusterapi` provider's default RBAC already covers `machinedeployments`,
`machinesets`, and their `scale` subresources.)

## Try it

```bash
# With a cluster from cluster-template-flatcar.yaml already applied:
kubectl apply -f config/samples/workers-autoscaler.yaml
# Deploy cluster-autoscaler (see link above), then create a workload that
# exceeds current capacity and watch the MachineDeployment scale out:
kubectl get machinedeployment test-otc-autoscale-md -w
```
