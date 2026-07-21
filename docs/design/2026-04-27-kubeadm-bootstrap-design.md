# Kubeadm Bootstrap Design

**Goal:** Wire `bootstrap-kubeadm` and `controlplane-kubeadm` into the cluster-api-provider-otc so a workload Cluster reaches a usable, kubeadm-bootstrapped k8s state on OTC infrastructure. First milestone: 1 control plane, 0 workers, manual CNI.

**Status before this work:** `OTCCluster` + `OTCMachine` provision VPC + subnets + SGs + a single ECS instance end-to-end. The instance boots Ubuntu 22.04 with a no-op cloud-init. `OTCCluster.Status.Ready` only flips when `Spec.ControlPlaneEndpoint.Host` is set manually. `OTCMachine.Spec.FloatingIP` exists as a CRD field but is unimplemented. Only InternalIP appears in `Status.Addresses`.

---

## Scope

**In scope (this milestone):**
- Cluster-scoped Elastic IP allocation as the control-plane endpoint
- Attaching the cluster's EIP to the control-plane Machine after the ECS reaches ACTIVE
- Reporting the EIP as `ExternalIP` in `OTCMachine.Status.Addresses`
- Patching `KubeadmControlPlane.spec.kubeadmConfigSpec.clusterConfiguration.apiServer.certSANs` from the OTCCluster reconcile so the API-server cert covers the EIP
- A `test-cp-cluster.yaml` sample that drives 1-CP bringup
- Verifying `kubeadm init` runs to completion and `<cluster>-kubeconfig` is usable from outside the VPC

**Out of scope:**
- ELB-fronted HA control plane
- Multi-CP `KubeadmControlPlane.replicas > 1`
- Worker `MachineDeployment`s
- `ClusterResourceSet`-driven CNI
- Pre-baked images (`image-builder` for OTC)
- Per-machine FIPs for non-CP nodes

---

## Architecture

### EIP lifecycle ownership

The EIP is **cluster-scoped**. `OTCCluster` allocates and releases; `OTCMachine` only associates/disassociates an existing EIP to a port.

Reasons:
1. The control-plane endpoint must be known **before** `KubeadmControlPlane` scales up its first Machine, because `KubeadmConfig` is rendered from the patched certSANs.
2. The HA upgrade (multiple CP Machines behind one ELB) maps onto the same cluster-level slot — the EIP becomes the ELB's frontend instead of attaching to a single VM.
3. Delete ordering is natural: CAPI core deletes Machines first (which auto-disassociates EIPs from gone ports), then InfraCluster releases the EIP.

### API surface — OTC, not Neutron

All EIP operations go through OTC's VPC v1 API (`/v1/{project_id}/publicips`) using `gophertelekomcloud/openstack/networking/v1/eips`. Same family as our existing VPC and subnet code; same `Client.NetworkV1` service client. Port discovery comes from the `cloudservers.Get` response (`Addresses[net][i].PortID`), not from a separate Neutron `ports.List` call.

### Flow

```
1. User applies Cluster + OTCCluster + KubeadmControlPlane + OTCMachineTemplate
2. CAPI Cluster controller patches OTCCluster.metadata.ownerReferences
3. OTCCluster reconcile:
   a. VPC, subnets, security groups, keypair (existing)
   b. Allocate EIP                                                 (NEW)
   c. Patch KubeadmControlPlane.spec...apiServer.certSANs += FIP   (NEW)
   d. Set Status.ControlPlaneEndpoint = {FIP, 6443}, Status.Ready=true
4. CAPI Cluster controller flips Cluster.Status.InfrastructureReady=true
5. KubeadmControlPlane scales up its first Machine
   - Generates KubeadmConfig from kubeadmConfigSpec (with the patched SAN)
   - Bootstrap controller renders KubeadmConfig → cloud-init Secret
   - Machine.spec.bootstrap.dataSecretName populated
6. OTCMachine reconcile:
   a. Creates ECS via cloudservers.Create with userData (existing)
   b. Polls until ACTIVE; sets InternalIP                              (existing)
   c. NEW: if Machine has cluster.x-k8s.io/control-plane label,
           extract PortID from cloudservers.Get response,
           call eips.Update(fipID, {PortID}) — idempotent
           append ExternalIP to Status.Addresses
   d. Status.Ready=true
7. CAPI controlplane-kubeadm provider observes the API server is up,
   creates <cluster>-kubeconfig Secret
8. Operator: kubectl --kubeconfig get nodes (NotReady, no CNI),
             kubectl apply -f <cni>.yaml,
             kubectl get nodes (Ready)
```

---

## Components

### `pkg/cloud/services/networking/floatingip.go` (new)

Thin wrapper over `openstack/networking/v1/eips`. All operations 404-tolerant where idempotency demands it.

```go
type FloatingIP struct {
    ID      string
    Address string
    PortID  string  // empty when unbound
}

// AllocateEIP reserves a new EIP with PER-bandwidth 5 Mbit/s (cheapest default).
// Caller stores the result in OTCCluster.Status.Network.ControlPlaneFIP.
func AllocateEIP(scope *scope.ClusterScope) (FloatingIP, error)

// FindEIPByAddress lets reconcile recover from a lost status. Same pattern as
// findVPCByName — without it, a status loss creates an orphan EIP.
func FindEIPByAddress(scope *scope.ClusterScope, address string) (FloatingIP, error)

// AssociateEIP idempotently binds the EIP to a port. Returns nil if already bound
// to the same port; returns an error if bound to a different port.
func AssociateEIP(scope *scope.ClusterScope, eipID, portID string) error

// ReleaseEIP deletes the EIP. 404-tolerant.
func ReleaseEIP(scope *scope.ClusterScope, eipID string) error
```

### `pkg/cloud/services/compute/instance.go` (modified)

Adds a helper to extract the primary port from the existing `cloudservers.Get` response. No new API calls.

```go
// PrimaryPortID returns the port ID associated with the first non-empty
// internal-IP address in the server's address map, or "" if none found.
func (d *InstanceDetails) PrimaryPortID() string
```

### `api/v1beta1/otccluster_types.go` (modified)

```go
// FloatingIPStatus describes a reserved OTC EIP.
type FloatingIPStatus struct {
    ID      string `json:"id"`
    Address string `json:"address"`
}

// NetworkStatus gains:
type NetworkStatus struct {
    // ... existing ...
    ControlPlaneFIP *FloatingIPStatus `json:"controlPlaneFIP,omitempty"`
}
```

### `internal/controller/otccluster_controller.go` (modified)

`reconcileNormal` ordering after this change:
```
1. Add finalizer (existing)
2. Snapshot for status patch (existing)
3. ReconcileVPC, ReconcileSubnets, ReconcileSecurityGroups, ReconcileKeyPair (existing)
4. allocateOrRecoverFIP — uses FindEIPByAddress against Status.Network.ControlPlaneFIP.Address
   if set, otherwise AllocateEIP. Stores in Status.Network.ControlPlaneFIP.   (NEW)
5. patchKubeadmControlPlaneCertSANs — see below                                (NEW)
6. Set Status.ControlPlaneEndpoint = {Host: FIP.Address, Port: 6443}
7. Status.Ready = true                                                         (changed:
                                                                                no longer
                                                                                gated on
                                                                                spec.CPE.Host)
```

`reconcileDelete` ordering:
```
1. Delete security groups (existing — already retries on SecurityGroupInUse)
2. Delete subnets (existing)
3. ReleaseEIP (NEW — 404-tolerant; ECS already gone by now so EIP is unbound)
4. Delete VPC (existing)
5. Delete keypair + SSH secret (existing)
6. Remove finalizer (existing)
```

`patchKubeadmControlPlaneCertSANs`:
1. Resolve `KubeadmControlPlane`: `OTCCluster.OwnerRef → Cluster → Spec.ControlPlaneRef`. If `ControlPlaneRef.Kind != "KubeadmControlPlane"`, skip (operator wired a different control-plane provider).
2. Read `kcp.Spec.KubeadmConfigSpec.ClusterConfiguration.APIServer.CertSANs`. If it already contains the FIP address, skip.
3. `client.MergeFrom`-patch to append the FIP address. Preserves operator-set SANs.

The patch happens **before** `Status.Ready=true` so KCP only scales up after certSANs are correct. KCP renders one `KubeadmConfig` per Machine on demand, so a late patch would not retroactively fix already-rendered configs — but in this flow there are no Machines yet at patch time.

### `internal/controller/otcmachine_controller.go` (modified)

After the existing ACTIVE branch sets `Status.Addresses` and `Status.Ready`, add:

```go
if isControlPlane(machineScope.Machine) && otcCluster.Status.Network.ControlPlaneFIP != nil {
    portID := details.PrimaryPortID()
    if portID == "" {
        return ctrl.Result{RequeueAfter: 10*time.Second}, nil  // wait for port allocation
    }
    fip := otcCluster.Status.Network.ControlPlaneFIP
    if err := networking.AssociateEIP(clusterScope, fip.ID, portID); err != nil {
        return ctrl.Result{}, err
    }
    otcMachine.Status.Addresses = append(otcMachine.Status.Addresses,
        infrav1.MachineAddress{Type: "ExternalIP", Address: fip.Address})
}
```

`isControlPlane` is `util.IsControlPlaneMachine(machine)` from `sigs.k8s.io/cluster-api/util` — checks for the `cluster.x-k8s.io/control-plane` label.

The OTCMachine scope must already have access to the OTCCluster (it does, via `MachineScope.OTCCluster`). The `AssociateEIP` call needs `ClusterScope`, not `MachineScope`; but the OTC client is the same provider, so we can either build a temporary `ClusterScope` or refactor `AssociateEIP` to take `*Client` directly. Refactoring to `*Client` is cleaner; do that.

### `config/samples/test-cp-cluster.yaml` (new)

Single file, four resources: `Cluster`, `OTCCluster`, `KubeadmControlPlane`, `OTCMachineTemplate`. Replaces `test-cluster.yaml` + `test-machine.yaml` for the kubeadm flow. Both legacy samples stay for the infra-only test path.

`KubeadmControlPlane.spec.kubeadmConfigSpec.preKubeadmCommands` installs containerd, kubelet, kubeadm, kubectl from the upstream Kubernetes apt repo (v1.33), configures systemd cgroup driver, disables swap, sets sysctl. No `clusterConfiguration.apiServer.certSANs` baked in — the controller patches it.

### IAM (terraform `hack/terraform/dev-credentials/iam.tf`)

Existing policy already has `vpc:floatingIps:create/get/update/delete`. Verify these match the OTC VPC v1 publicips actions; if the actual action name is `vpc:publicips:*`, swap or add. One terraform-apply diff.

### RBAC (kubebuilder marker)

Add to `OTCClusterReconciler.Reconcile`:
```
+kubebuilder:rbac:groups=controlplane.cluster.x-k8s.io,resources=kubeadmcontrolplanes,verbs=get;list;watch;patch
```
`make manifests` regenerates `config/rbac/role.yaml`.

---

## Edge cases

- **KCP not yet present at patch time** — operator may apply Cluster + OTCCluster before KCP. We `Get` the KCP; on `IsNotFound` we requeue (don't error). Reconcile naturally retries when KCP appears.
- **EIP allocation fails** — block on retry; OTCCluster does not reach Ready, KCP doesn't scale, no leaked resources.
- **EIP exists with our cluster's address but PortID is set to a stranger's port** — `AssociateEIP` errors; manual intervention. (Should not happen in our flow but worth logging clearly.)
- **OTCMachine reaches ACTIVE before EIP is allocated** — should not happen given the ordering (EIP alloc gates `Status.Ready`, which gates KCP scale-up), but the OTCMachine code checks for `nil` ControlPlaneFIP and requeues if absent.
- **Status loss on OTCCluster** — `FindEIPByAddress` recovers if the EIP still exists. Without recovery the controller would leak EIPs by re-allocating.
- **Operator manually sets `Spec.ControlPlaneEndpoint.Host`** — overrides the FIP-derived endpoint. Useful as a back-door for ELB testing later. EIP is still allocated unless we add an explicit opt-out (not in this milestone).

---

## Test plan

1. `kubectl apply -f config/samples/test-cp-cluster.yaml`
2. Wait for `OTCCluster.Status.Network.ControlPlaneFIP.Address` populated.
3. Verify `KubeadmControlPlane.spec.kubeadmConfigSpec.clusterConfiguration.apiServer.certSANs` contains the FIP.
4. Wait for `OTCMachine.Status.Ready=true`. Confirm `Status.Addresses` has both InternalIP and ExternalIP.
5. SSH using the `<cluster>-ssh-private-key` Secret to `<FIP>` (port 22 is open per default SG). Tail `/var/log/cloud-init-output.log` until `kubeadm init` completes.
6. Wait for `KubeadmControlPlane.Status.Initialized=true`.
7. Fetch the kubeconfig: `kubectl get secret test-otc-cp-kubeconfig -o jsonpath='{.data.value}' | base64 -d > /tmp/kc`.
8. `kubectl --kubeconfig /tmp/kc get nodes` — 1 node, NotReady.
9. Apply CNI (cilium or calico) against the new cluster. Node should reach Ready.
10. `kubectl --kubeconfig /tmp/kc run hello --image=nginx --restart=Never`. Pod schedules; status `Running`.
11. **Delete test:** `kubectl delete cluster test-otc-cp`. Verify in OTC console: ECS gone, EIP released, SGs/subnet/VPC all deleted.

**Done when:** step 10 produces a Running pod and step 11 leaves zero OTC resources.

---

## Open follow-ups (out of milestone, tracked here for context)

- Per-machine FIPs for non-CP nodes (workers exposing services). Implement when adding `MachineDeployment` flow.
- ELB-backed HA endpoint. Replaces step "AllocateEIP attached to a single VM" with "AllocateEIP attached to ELB; ELB pool members are CP machines". Same FIP slot in OTCCluster status.
- ClusterResourceSet for CNI. Removes the manual `kubectl apply` step.
- Pre-baked image (image-builder + Packer for OTC IMS). Cuts ~2-3 min off boot.
- `cloud-provider: external` is set in `kubeletExtraArgs` but no OTC cloud-controller-manager exists yet. Track as a separate project.
