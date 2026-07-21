# Terraform Bootstrap Consolidation — Design

**Date:** 2026-07-10
**Status:** Approved (brainstorming session 2026-07-10)
**Backlog trigger:** the Flatcar image (`capi-flatcar-k8s-1.32.5`) registration
blocker in `docs/BACKLOG.md`'s ClusterClass entry — the federated/OIDC
operator identity used to run the existing `dev-credentials` module lacks
OBS write and `ims:images:list`. Rather than patch around that one gap, this
consolidates all IAM/infra bootstrap across the three-repo ecosystem into one
project, applied once with a full-permission credential.

## Problem

Bootstrapping this project's OTC ecosystem currently requires **three
separately-applied terraform modules**, each with its own state, its own
provider auth story, and its own README:

| Module | Repo | Provisions |
| --- | --- | --- |
| `dev-credentials` | `cluster-api-provider-otc/hack/terraform/` | OTC project (`<region>_<project_suffix>`), `capi-controller` user/role/credential, ELB FullAccess role assignment, Flatcar OBS bucket + IMS image(s) |
| `swr-publisher` | `cloud-provider-otc/hack/terraform/` | Dedicated `swr-publisher` user + `swr_adm` role + permanent credential |
| `swr` | `cloud-provider-otc/hack/terraform/` | SWR organization + `ccm`/`csi` repositories |

Applying them requires a specific, undocumented-until-now sequence
(`dev-credentials` → `swr-publisher` → `swr`, since `swr` must authenticate
with `swr-publisher`'s *permanent* output credential — SWR's API rejects
temporary AK/SK+session-token outright, `SVCSTG.SWR.4010000`). `dev-credentials`
itself is applied with a **temporary, federated OIDC session** identity
(`login.sh`/`otc-auth`), which turned out to lack permissions needed for OBS
writes and `ims:images:list` — discovered only when trying to register a
second Flatcar image (full incident in `docs/BACKLOG.md`).

## Decisions (from brainstorming)

| Decision | Choice |
| --- | --- |
| Location | New directory in `cluster-api-provider-otc`: `hack/terraform/bootstrap/` |
| Existing resources | **Fresh start** — destroy the three old modules' resources, recreate everything under one new state. Includes destroying SWR repos (deletes pushed image history — accepted; images get re-pushed after) |
| Bootstrap auth | **Direct permanent AK/SK** via `OS_ACCESS_KEY`/`OS_SECRET_KEY` env vars — no `otc-auth`/OIDC session for this project's own apply |
| Old module fate | Delete `dev-credentials`, `swr-publisher`, `swr` directories once the new project is proven; replace with a short pointer note in each repo's README |

## Architecture

One terraform project, `hack/terraform/bootstrap/`, applied once by a human
holding full (domain- or project-admin-level) OTC permissions. Two provider
configs, same reasoning as the current `dev-credentials/main.tf`: a default
`eu-de`-scoped provider (project creation, OBS bucket — account-scoped) and
an aliased `capi_project` provider (scoped to the created
`<region>_<project_suffix>` project, for the project-scoped IMS image
resource). Both now read the *same* permanent
credential from `OS_ACCESS_KEY`/`OS_SECRET_KEY` — no more temp-token/OIDC
distinction for the apply identity itself.

Resources, in dependency order:

1. **OTC project** (`opentelekomcloud_identity_project_v3.capi_dev`)
2. **`capi-controller`** — user, custom least-privilege role (verbatim
   policy content from today's `iam.tf`), group, membership, project-scoped
   role assignment, ELB FullAccess system-role assignment, permanent
   credential
3. **`swr-publisher`** — user, `swr_adm` system-role assignment, group,
   membership, permanent credential
4. **SWR organization + `ccm`/`csi` repositories** — via the
   `capi_project`-unrelated default `eu-de` provider (SWR is region-scoped,
   matching today's `swr/main.tf`), authenticated with `swr-publisher`'s
   *own* permanent credential output (same "temporary creds rejected"
   constraint carries over — this is a property of the SWR API, not the
   bootstrap identity)
5. **Flatcar OBS bucket + IMS images** — the already-refactored `for_each`
   logic from the current `dev-credentials/flatcar.tf`, carried over as-is
   (multi-version-safe, `moved`-free — a fresh apply has no state to
   migrate, so no `moved` blocks needed at all this time)

## File structure

- `main.tf` — terraform block, both provider configs
- `iam.tf` — project, `capi-controller` (user/role/group/membership/two
  role-assignments/credential)
- `swr.tf` — `swr-publisher` (user/role/group/membership/credential) +
  SWR organization/repositories
- `flatcar.tf` — OBS bucket + `for_each` bucket-objects/IMS-images
- `variables.tf` — union of all variables from the three source modules:
  `domain_name`, `region`, `project_suffix`, `elb_fullaccess_role_name`,
  `obs_bucket`, `flatcar_k8s_versions`, `min_disk_gb`, `swr_organization`,
  `swr_repository`, `swr_csi_repository`, `swr_is_public`
- `outputs.tf` — `kubectl_secret_command` (capi-controller secret, same
  pattern as today), a new `docker_login_command` equivalent for
  swr-publisher (mirrors the SWR README's `-u eu-de@AK` / HMAC-SHA256
  password recipe), `flatcar_image_names`/`flatcar_image_ids`,
  `swr_repository_url`/`swr_make_push_command`

No `login.sh` equivalent ships in the new project — bootstrapping is a
single `terraform apply` with the operator's own exported permanent AK/SK.

## Cutover sequence

Because the new project reuses the same resource names (project name, IAM
user names, SWR org/repo names), the old resources must be destroyed first
to avoid create-time naming collisions:

1. `terraform destroy` in `cloud-provider-otc/hack/terraform/swr` (needs
   `swr-publisher`'s credential still live)
2. `terraform destroy` in `cloud-provider-otc/hack/terraform/swr-publisher`
3. `terraform destroy` in `cluster-api-provider-otc/hack/terraform/dev-credentials`
   (last — it owns the OTC project everything else lives inside)
4. `terraform apply` in the new `hack/terraform/bootstrap/`, from a clean
   slate, using the operator's full-permission permanent AK/SK

Post-apply:

5. Update the `otc-credentials` k8s Secret with the new `capi-controller`
   AK/SK (`kubectl_secret_command` output, unchanged pattern)
6. Re-authenticate docker with the new `swr-publisher` creds
   (`docker_login_command` output) and re-push the CCM/CSI images
7. Delete the three old module directories; add a one-line pointer to
   `hack/terraform/bootstrap/` in each repo's README where they were
   referenced

## Testing / validation

- `terraform validate` in the new project (syntax/schema, no live calls)
- `terraform plan` reviewed manually by the operator before each destroy
  and before the final apply — this whole sequence is executed by the human
  operator directly (per the "full permissions" decision), not automated by
  the agent
- Post-apply smoke test: `hack/ecs-list` (or equivalent read-only probe)
  confirms the new `capi-controller` credential authenticates and can list
  resources in the project; a manual `docker push` confirms the new
  `swr-publisher` credential works
- The Flatcar image registration that originally motivated this (BACKLOG's
  blocked `1.32.5` image) becomes a normal `terraform apply` step once the
  new project is live, with no permission workarounds needed

## Out of scope (deliberate)

- Automating the destroy/cutover sequence itself (it's a one-time, human-run
  operation against real production-adjacent credentials — no benefit to
  scripting it, real risk in getting it subtly wrong unattended)
- Changing `capi-controller-policy`'s actual permission set (unchanged,
  carried over verbatim — this consolidation is structural, not a
  permissions redesign)
- A remote/shared terraform state backend (stays `backend "local" {}`,
  matching all three source modules — no multi-operator concurrency need
  established)
- Reusing `login.sh`/OIDC for anything in the new project (superseded by
  the direct-permanent-credential decision)
