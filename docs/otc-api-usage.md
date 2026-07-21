# OTC API Usage Inventory

Complete list of Open Telekom Cloud APIs used by the three Kubernetes integration
components, prepared as the basis for a stable-API support agreement with OTC.

| Component | Repository | Role |
|---|---|---|
| CAPI | cluster-api-provider-otc | Cluster API infrastructure provider (provisions ECS/VPC/ELB/NAT) |
| CCM | cloud-provider-otc | Cloud controller manager (node lifecycle, `type: LoadBalancer` services) |
| CSI | csi-driver-otc | EVS CSI driver (block volumes) |

**Method:** every call site into `github.com/opentelekomcloud/gophertelekomcloud`
(v0.9.5 in all three repos) was enumerated per repo and resolved to its REST
endpoint from the SDK source. Cross-checked against a mechanical import
inventory. No raw HTTP to OTC exists outside what is listed; no OTC
metadata-service (169.254.169.254) access anywhere. Audit date: 2026-07-21.

## Authentication (all three components)

| Item | Value |
|---|---|
| Auth scheme | **AK/SK request signing** (`aksk`); CAPI additionally supports STS security tokens. No password/token auth. |
| IAM endpoint | `https://iam.{region}.otc.t-systems.com/v3` (only hard-coded OTC hostname; all service endpoints resolved from the IAM catalog) |
| IAM calls at client init | `GET /v3/projects?name={name}` · `GET /v3/domains?name={name}` · `GET /v3/auth/catalog` |

## ECS v1 — `ecs.{region}`, base `/v1/{project_id}`

| Operation | CAPI | CCM | CSI |
|---|:-:|:-:|:-:|
| `POST /cloudservers` (async create) | ✅ | | |
| `POST /cloudservers/delete` (async delete) | ✅ | | |
| `GET /cloudservers/{server_id}` | ✅ | ✅ | |
| `GET /jobs/{job_id}` (job polling) | ✅ | | ✅ |
| `POST /cloudservers/{server_id}/attachvolume` | | | ✅ |
| `DELETE /cloudservers/{server_id}/detachvolume/{volume_id}` | | | ✅ |
| `GET /cloudservers/{server_id}/os-volume_attachments` | | | ✅ |

CSI deliberately uses the ECS-native attach API, not Nova `os-volume_attachments`
writes (Nova volumeattach is 403 for tenant IAM credentials on OTC).

## Compute (Nova) v2/v2.1 — service `compute`

| Operation | CAPI | CCM |
|---|:-:|:-:|
| `GET /servers/detail` (filtered list) | ✅ | ✅ |
| `GET /flavors/{id}` | ✅ | |
| `GET /os-keypairs` · `POST /os-keypairs` · `DELETE /os-keypairs/{name}` | ✅ | |
| `GET /os-server-groups` · `POST /os-server-groups` · `DELETE /os-server-groups/{id}` | ✅ | |

## IMS v2 — service `image`

| Operation | CAPI |
|---|:-:|
| `GET /v2/cloudimages` (filtered image lookup) | ✅ |

## VPC v1 — service `network`, base `/v1/{project_id}`

| Operation | CAPI | CCM |
|---|:-:|:-:|
| `POST /vpcs` · `GET /vpcs` · `GET /vpcs/{id}` · `DELETE /vpcs/{id}` | ✅ | |
| `POST /subnets` · `GET /subnets` · `DELETE /vpcs/{vpc_id}/subnets/{id}` | ✅ | |
| `POST /publicips` (EIP create; CCM uses type `5_bgp`) | ✅ | ✅ |
| `GET /publicips` · `GET /publicips/{id}` | ✅ | ✅ |
| `PUT /publicips/{id}` (bind/unbind port) | ✅ | ✅ |
| `DELETE /publicips/{id}` | ✅ | ✅ |

## VPC/Neutron v2.0 — service `network`, base `/v2.0`

| Operation | CAPI |
|---|:-:|
| `POST /security-groups` · `GET /security-groups` · `GET /security-groups/{id}` · `DELETE /security-groups/{id}` | ✅ |
| `POST /security-group-rules` | ✅ |
| `POST /{project_id}/vpcs/{vpc_id}/tags/action` · `GET /{project_id}/vpcs/{vpc_id}/tags` (ownership tagging) | ✅ |

## NAT Gateway v2 — service `nat`

| Operation | CAPI |
|---|:-:|
| `POST /nat_gateways` · `GET /nat_gateways` · `GET /nat_gateways/{id}` · `DELETE /nat_gateways/{id}` | ✅ |
| `POST /snat_rules` · `GET /snat_rules` · `DELETE /snat_rules/{id}` | ✅ |

## Shared ELB (Neutron LBaaS v2) — service `elb`, base `/v2.0/lbaas`

| Operation | CAPI | CCM |
|---|:-:|:-:|
| `POST/GET /loadbalancers` · `GET/DELETE /loadbalancers/{id}` | ✅ | ✅ |
| `POST/GET /listeners` · `DELETE /listeners/{id}` | ✅ | ✅ |
| `POST/GET /pools` · `GET/DELETE /pools/{id}` | ✅ | ✅ |
| `POST/GET /pools/{pool_id}/members` · `DELETE /pools/{pool_id}/members/{member_id}` | ✅ | ✅ |
| `POST /healthmonitors` · `DELETE /healthmonitors/{id}` | ✅ | ✅ |

## Dedicated ELB v3 — service `elbv3`, base `/v3/{project_id}/elb`

Same operation set as shared, on the v3 paths:

| Operation | CAPI | CCM |
|---|:-:|:-:|
| `POST/GET /loadbalancers` · `GET/DELETE /loadbalancers/{id}` | ✅ | ✅ |
| `POST/GET /listeners` · `DELETE /listeners/{id}` | ✅ | ✅ |
| `POST/GET /pools` · `GET/DELETE /pools/{id}` | ✅ | ✅ |
| `POST/GET /pools/{pool_id}/members` · `DELETE /pools/{pool_id}/members/{member_id}` | ✅ | ✅ |
| `POST /healthmonitors` · `DELETE /healthmonitors/{id}` | ✅ | ✅ |

## EVS — services `volume`/`volumev2`/`volumev3` (CSI only)

| Operation | CSI |
|---|:-:|
| `POST /v3/{project_id}/cloudvolumes` (async create, OTC-native job API) | ✅ |
| `GET /v3/{project_id}/os-vendor-volumes/{id}` | ✅ |
| `GET /v1/{project_id}/jobs/{job_id}` (EVS job polling) | ✅ |
| `GET /v2/{project_id}/cloudvolumes/detail` (list by name) | ✅ |
| `DELETE /v1/{project_id}/volumes/{id}` | ✅ |

## Not shipped — dev/debug tools only (`hack/`, excluded above)

CAPI `hack/` tools and CCM `hack/lbprobe` reuse subsets of the above plus two
extras that appear nowhere in production: `GET /v3/roles` (IAM) and
`GET /v2/{project_id}/volumes/{id}` (EVS Cinder-compatible), plus
`GET /v2.0/lbaas/healthmonitors/{id}`.

## Notes for the support conversation

- Base URL prefixes (e.g. `/v2.0` for Neutron/shared-ELB, `/v1/{project_id}`
  for VPC) come from the IAM service catalog at runtime, exactly as the catalog
  publishes them — the tables show the paths as OTC documents them.
- Shared-ELB operations must be authorized via the **ELB FullAccess system
  role**; fine-grained `elb:*` policies do not satisfy the Neutron LBaaS policy
  engine.
- The eu-de ELB v3 endpoint rejects `guaranteed=false` creates (`SYS.0400`),
  which is why both the shared (v2) and dedicated (v3) API families are
  load-bearing.
