# Demo Design: cluster-api-provider-otc Live Walkthrough

**Date:** 2026-06-24
**Audience:** DevOps / platform engineers (Kubernetes-literate)
**Format:** Live terminal demo
**Duration:** ~15–18 minutes

## Goal

Show colleagues a full end-to-end CAPI cluster provisioning run on Open Telekom Cloud
using the ELB-fronted control plane variant. The audience should leave having seen:

1. How little YAML is needed to describe a cluster (the CAPI abstraction)
2. The controller reconcile loop reacting in real time (controller logs)
3. Real OTC infrastructure appearing in the console (VPC → ELB → ECS)
4. A working workload cluster (`kubectl get nodes` on it)
5. Clean teardown with no leaks

## Deliverables

Two files in `demo/`:

| File | Purpose |
|------|---------|
| `demo/setup.sh` | Pre-demo setup script — verifies prerequisites, opens tmux session |
| `demo/DEMO.md` | Act-by-act live demo script with narrator notes, commands, console checkpoints |

## Terminal Layout

80/20 horizontal split inside a tmux session named `demo`:

```
┌──────────────────────────────┬────────────────────────────────────────────────┐
│  controller logs (20%)       │  commands (80%)                                │
│  kubectl logs -n capotc-     │  your active pane                              │
│  system deploy/capotc-       │                                                │
│  controller-manager -f       │                                                │
└──────────────────────────────┴────────────────────────────────────────────────┘
```

A browser tab with the OTC console is open alongside the terminal.

## Demo Flow

### Act 0 — The pitch (30 sec)
One sentence framing. No commands.

### Act 1 — Show the YAML (2 min)
`cat config/samples/test-cp-cluster-elb.yaml`

Point out:
- `OTCCluster` — region, identityRef, ELB block (`ControlPlaneLoadBalancer.Enabled`)
- `OTCMachineTemplate` — flavor, image, AZ
- "This YAML is the entire cluster spec."

### Act 2 — Apply + watch reconcile kick in (1 min)
`kubectl apply -f config/samples/test-cp-cluster-elb.yaml`

Point to controller logs pane — show reconcile loop starting.

### Act 3 — Watch infra appear (8–10 min)
Command pane: `kubectl get otccluster -w` (watch conditions appear)

OTC console checkpoints in order:
1. Virtual Private Cloud → My VPCs (VPC appears)
2. Virtual Private Cloud → Subnets (cluster subnet + gateway subnet)
3. NAT Gateway list (NAT gateway + SNAT rule)
4. Elastic Load Balance → Load Balancers → Listeners tab + Backend Server Groups
5. Elastic Cloud Server → Instances (instances go `BUILD` → `ACTIVE`)

Narrate each OTCCluster condition as it flips: `VPCReady`, `SubnetsReady`,
`SecurityGroupsReady`, `NATGatewayReady`, `ControlPlaneLoadBalancerReady`.

### Act 4 — The payoff (2 min)
```bash
kubectl get otccluster          # Ready=true, Endpoint populated
clusterctl get kubeconfig test-otc-elb > /tmp/workload.kubeconfig
kubectl --kubeconfig /tmp/workload.kubeconfig get nodes
```

All nodes `Ready`. Point out the ELB EIP in the endpoint address.

### Act 5 — Teardown (2 min)
```bash
kubectl delete cluster test-otc-elb
```

Flip to OTC console — watch ELB, NAT, ECS, VPC disappear.
"The delete path is fully implemented — nothing leaks."

## Pre-demo Setup (setup.sh checks)

Before the audience arrives, `setup.sh` must verify:

- k3d cluster `capi-mgmt` is running (`kubectl cluster-info`)
- Controller pod is `Running` in `capotc-system`
- `otc-credentials` secret exists in `default` namespace
- `cilium-cni` ConfigMap exists in `default` namespace
- OTC console tab is open and logged in
- tmux session `demo` is created with the 80/20 split and controller logs streaming in the left pane

## Cluster Variant

`config/samples/test-cp-cluster-elb.yaml` — ELB-fronted control plane.

Key fields to highlight in Act 1:
```yaml
spec:
  controlPlaneLoadBalancer:
    enabled: true
    availabilityZones:
      - eu-de-01
```

## Out of Scope

- Flatcar node image variant (separate demo if requested)
- Multi-control-plane HA (single CP only, as E2E-verified)
- clusterctl install flow (dev deploy path used)
