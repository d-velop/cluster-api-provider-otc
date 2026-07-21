# Role-aware default security-group membership (worker least-privilege)

**Status:** Approved, not yet implemented.

## Problem

Every machine — control-plane and worker alike — defaults into *both* the
`<cluster>-controlplane` and `<cluster>-worker` security groups unless
`OTCMachineSpec.SecurityGroups` explicitly overrides it
(`internal/controller/otcmachine_controller.go`, the "override, else all
cluster SGs" block around the instance-create path).

This isn't a connectivity bug — control-plane↔worker traffic already works
today precisely because of this blanket membership. It's a least-privilege
gap: the control-plane SG's sensitive rules (etcd client/peer, 2379-2380;
the kubelet rule KCP uses for its per-member etcd health check, 10250) are
scoped to `RemoteGroupID: self` on the CP SG — intended to mean "only other
control-plane nodes." But because workers are *also* CP-SG members by
default, "self" includes them too. A worker (any worker, not just a
compromised one) has network-layer reach to the control plane's etcd port
and the KCP-health kubelet port, even though nothing on a worker legitimately
needs that access — mitigated today only by etcd's own TLS/mTLS auth, not by
the network layer.

## Decision

Tighten one direction only: **workers stop defaulting into the CP security
group.** Control-plane nodes keep defaulting into both.

This is intentionally asymmetric, not full least-privilege in both
directions:
- CP nodes still need worker-SG membership for CNI-agnostic pod-overlay
  traffic — the provider doesn't know which CNI plugin a cluster runs (that's
  a separate addon, e.g. `addon-cilium-cni.yaml`), so it can't enumerate the
  overlay's specific ports. The worker SG's existing blanket `self`-allow-all
  rule is a deliberate (if coarse) CNI-agnostic bucket, and CP nodes need to
  be inside it for pod networking to work regardless of CNI choice.
- That same blanket rule already covers apiserver→worker-kubelet access
  (exec/logs/metrics-server/cAdvisor on 10250) as a side effect of CP staying
  a worker-SG member — no new rule needed for that.
- Removing worker's CP-SG membership removes exactly the leak described
  above (worker→etcd, worker→KCP-health-kubelet) with no functional loss:
  nothing on a worker calls either port.

**Scope boundaries, deliberately narrow:**
- **Built-in defaults only.** This only changes behavior when the cluster is
  using `getDefaultSecurityGroups`'s output (i.e.
  `len(OTCCluster.Spec.Network.SecurityGroups) == 0`). When an operator
  supplies a custom SG list, there's no naming convention to infer "which one
  is the CP one" from an arbitrary list — inventing a tagging mechanism for
  that is out of scope here. Custom-SG clusters keep today's blanket
  "every machine gets everything" behavior unchanged.
- **Explicit overrides still win.** `OTCMachineSpec.SecurityGroups`, when
  set, is unaffected — this only changes what happens when it's *unset*.
- **Create-time only, not retroactive.** The computed SG list is only used
  once, at instance-create (`SubmitInstanceCreate`'s `CreateInstanceInput`).
  No reconcile-time enforcement is added; already-running workers keep
  whatever membership they were created with. A cluster created before this
  change is unaffected until its workers are replaced (e.g. a
  `MachineDeployment` rolling update).

## Implementation

**`pkg/cloud/services/networking/securitygroup.go`:**
Extract the control-plane SG's name-building into an exported helper:

```go
// DefaultControlPlaneSGName returns the name getDefaultSecurityGroups gives
// the control-plane security group for clusterName. Exported so callers that
// need to identify (not just create) that specific group — e.g. the
// machine controller's role-aware default SG filtering — use the same
// string, instead of a second literal that could drift.
func DefaultControlPlaneSGName(clusterName string) string {
	return fmt.Sprintf("%s-controlplane", clusterName)
}
```

`getDefaultSecurityGroups` calls this instead of its current inline
`fmt.Sprintf("%s-controlplane", clusterName)`. No other change to
`getDefaultSecurityGroups` — rule content (etcd, kubelet, 6443, worker's
blanket self-rule, node ports, SSH) is unchanged; only the *name lookup* is
factored out.

**`internal/controller/otcmachine_controller.go`:**
The existing block (~line 421-432):

```go
var securityGroups []string
if len(otcMachine.Spec.SecurityGroups) > 0 {
	for _, ref := range otcMachine.Spec.SecurityGroups {
		securityGroups = append(securityGroups, ref.ID)
	}
} else {
	for _, sg := range otcCluster.Status.Network.SecurityGroups {
		securityGroups = append(securityGroups, sg.ID)
	}
}
```

becomes role-aware in its `else` branch: when no override is set, and the
cluster is using built-in defaults
(`len(otcCluster.Spec.Network.SecurityGroups) == 0`), and the machine is not
control-plane (`!util.IsControlPlaneMachine(machineScope.Machine)`), skip the
`Status.Network.SecurityGroups` entry whose `Name` equals
`networking.DefaultControlPlaneSGName(machineScope.Cluster.Name)` — the same
`clusterName` value already used a few lines below for
`compute.KeyPairName(...)`, and the same one `ReconcileSecurityGroups` passed
to `getDefaultSecurityGroups` when the group was created. Every other case
(control-plane machine, custom cluster SGs, or an explicit override) keeps
today's behavior exactly.

## Testing

Four unit-test cases in `internal/controller`, mirroring the existing
security-group tests' fixture style:

1. Control-plane machine + built-in defaults → both SGs (unchanged).
2. Worker machine + built-in defaults → worker SG only, CP SG excluded.
3. Worker machine + custom cluster SGs (`Spec.Network.SecurityGroups` set) →
   all of them, unchanged (role-awareness does not apply).
4. Either role + explicit `OTCMachineSpec.SecurityGroups` override → the
   override's IDs exactly, regardless of role or default-vs-custom.

No webhook change (SG selection isn't part of the existing immutability
checks), no CRD/API type change (`DefaultControlPlaneSGName` is a plain Go
helper, not a new field), no live E2E required to prove this (a live
worker-cannot-reach-etcd-port check would be a nice-to-have follow-up, not a
blocker — the unit tests directly assert the SG ID list passed to instance
create, which is the actual mechanism).

## Explicitly out of scope

- CP nodes losing worker-SG membership (would break CNI-agnostic overlay
  traffic — see Decision).
- Enumerating exact CP↔worker ports instead of relying on the worker SG's
  blanket self-rule (would require the provider to know CNI-specific ports,
  which it deliberately doesn't).
- Any change for clusters using custom `Spec.Network.SecurityGroups`.
- Retroactively fixing already-running workers.
