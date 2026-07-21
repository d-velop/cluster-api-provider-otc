# Ingress without the CCM: static ELB → NodePort

For clusters that run the OTC CCM (`ccm: otc` label + `addon-otc-ccm.yaml`),
skip this document — expose your ingress controller as a
`Service type=LoadBalancer` and the CCM provisions and manages the ELB for
you.

This is the interim pattern for clusters **without** the CCM: one statically
provisioned shared ELB forwarding to an ingress controller on fixed
NodePorts. It is operator-managed (console, API, or terraform) — the CAPI
provider does not touch it. The same pattern is used by other OTC Kubernetes
setups (e.g. eumel8/tf-rke2-otc, T-Systems-MMS).

## The pattern

One HTTP/S entry point needs exactly one load balancer, regardless of how
many Ingress resources it serves:

```
Internet → EIP → shared ELB (LBaaS v2)
                   ├─ listener :80  → pool → worker nodes :30080
                   └─ listener :443 → pool → worker nodes :30443
                                              │
                                    ingress-nginx (NodePort)
                                              │
                                    Ingress resources / Services
```

TLS terminates at the ingress controller (cert-manager works normally), so
the ELB listeners stay plain TCP — no certificates on the ELB.

## Steps

1. **Deploy an ingress controller with fixed NodePorts** (ingress-nginx
   shown; any controller works):

   ```bash
   helm install ingress-nginx ingress-nginx/ingress-nginx \
     --namespace ingress-nginx --create-namespace \
     --set controller.service.type=NodePort \
     --set controller.service.nodePorts.http=30080 \
     --set controller.service.nodePorts.https=30443
   ```

   The default `externalTrafficPolicy: Cluster` lets every node forward the
   traffic, so any healthy member serves requests even if the controller pod
   runs elsewhere. (`Local` would preserve client IPs but turns non-pod
   nodes into dead members; prefer the proxy protocol or `X-Forwarded-For`
   from the ELB if you need client IPs.)

2. **Ensure the worker security group admits the NodePorts.** The built-in
   `<cluster>-worker` security group allows all traffic between group
   members, but the ELB's health checks and data path come from the VIP
   subnet — add an ingress rule for TCP 30080/30443 from the cluster's
   subnet CIDR to the worker security group.

3. **Create the shared ELB** in the cluster's subnet with an EIP, two TCP
   listeners (80, 443), one pool per listener, a TCP health monitor per pool,
   and every **worker** node as a member on the matching NodePort. Terraform
   sketch (provider `opentelekomcloud`):

   ```hcl
   resource "opentelekomcloud_lb_loadbalancer_v2" "ingress" {
     name          = "my-cluster-ingress"
     vip_subnet_id = var.cluster_subnet_id   # neutron subnet ID
   }

   resource "opentelekomcloud_networking_floatingip_v2" "ingress" {
     port_id = opentelekomcloud_lb_loadbalancer_v2.ingress.vip_port_id
   }

   resource "opentelekomcloud_lb_listener_v2" "http" {
     protocol        = "TCP"
     protocol_port   = 80
     loadbalancer_id = opentelekomcloud_lb_loadbalancer_v2.ingress.id
   }

   resource "opentelekomcloud_lb_pool_v2" "http" {
     protocol    = "TCP"
     lb_method   = "ROUND_ROBIN"
     listener_id = opentelekomcloud_lb_listener_v2.http.id
   }

   resource "opentelekomcloud_lb_member_v2" "http" {
     for_each      = var.worker_ips           # map: name → private IP
     address       = each.value
     protocol_port = 30080
     pool_id       = opentelekomcloud_lb_pool_v2.http.id
     subnet_id     = var.cluster_subnet_id
   }

   resource "opentelekomcloud_lb_monitor_v2" "http" {
     pool_id     = opentelekomcloud_lb_pool_v2.http.id
     type        = "TCP"
     delay       = 5
     timeout     = 3
     max_retries = 3
   }
   # ... repeat listener/pool/members/monitor for :443 → 30443
   ```

4. **Point DNS at the EIP.** All Ingress hosts resolve to the one address.

## Caveats

- **Member lists are static.** When MachineDeployments scale (especially
  with the cluster-autoscaler), new workers are not added and removed
  workers linger as unhealthy members until you update the pool. This
  upkeep is the reason the CCM path is preferred — reconsider it before
  automating around this.
- **Teardown ordering:** the ELB pins its subnet. Delete the static ELB (and
  its EIP) *before* deleting the Cluster, or the provider's subnet deletion
  will fail until you remove it.
- **Do not reuse the provider's control-plane ELB.** The `<cluster>-cp-lb`
  (when `controlPlaneLoadBalancer` is set) belongs to the provider's
  lifecycle; adding listeners to it will break teardown.
- L4 only: per-`Service type=LoadBalancer` self-service still requires the
  CCM. This pattern covers the HTTP/S ingress case, which is the common one.
