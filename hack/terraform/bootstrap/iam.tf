# Random password for the IAM user console login.
# The user authenticates to the controller via AK/SK only,
# but OTC requires a password on user creation.
resource "random_password" "capi_user" {
  length           = 24
  special          = true
  override_special = "!@#$%^&*()-_=+[]{}|;:,.<>?"
  min_upper        = 1
  min_lower        = 1
  min_numeric      = 1
  min_special      = 1
}

# Isolated OTC project. OTC project names must be prefixed with the region.
resource "opentelekomcloud_identity_project_v3" "capi_dev" {
  name        = "${var.region}_${var.project_suffix}"
  description = "Isolated project for cluster-api-provider-otc dev testing"
}

# IAM user for the controller. AK/SK is created separately below.
resource "opentelekomcloud_identity_user_v3" "capi" {
  name        = "capi-controller"
  description = "Service user for cluster-api-provider-otc controller (dev)"
  enabled     = true
  password    = random_password.capi_user.result
}

# Custom least-privilege policy for the controller.
# display_layer = "project" means this policy can only be assigned within a project scope.
resource "opentelekomcloud_identity_role_v3" "capi" {
  display_name  = "capi-controller-policy"
  display_layer = "project"
  description   = "Least-privilege policy for cluster-api-provider-otc controller"

  statement {
    effect = "Allow"
    action = [
      # VPC / Networking
      # vpc:vpcs:*, vpc:ports:*, vpc:publicIps:*, vpc:routeTables:* are required by
      # OTC's NAT gateway backend to set up internal routing and port wiring (OTC
      # support ticket 2026-06-22 — 500 on nat_gateway create without these).
      "vpc:vpcs:*",
      # VPC ownership tags: the provider tags every VPC it creates
      # (capotc-cluster=<ns>.<name>) and only deletes tagged VPCs — without
      # these actions tagging fails (VPC.2201) and teardown intentionally
      # leaks the VPC (verified live 2026-07-06).
      "vpc:vpcTags:*",
      "vpc:ports:*",
      "vpc:publicIps:*",
      "vpc:routeTables:*",
      # Elastic Load Balance (dedicated ELB v3) for the control-plane endpoint.
      "elb:*",
      "vpc:subnets:create",
      "vpc:subnets:get",
      "vpc:subnets:delete",
      "vpc:networks:get",
      "vpc:securityGroups:create",
      "vpc:securityGroups:get",
      "vpc:securityGroups:delete",
      "vpc:securityGroupRules:create",
      "vpc:securityGroupRules:get",
      "vpc:securityGroupRules:delete",
      "vpc:floatingIps:create",
      "vpc:floatingIps:get",
      "vpc:floatingIps:update",
      "vpc:floatingIps:delete",
      # EIPs implicitly create a bandwidth resource.
      "vpc:bandwidths:create",
      "vpc:bandwidths:get",
      "vpc:bandwidths:list",
      "vpc:bandwidths:update",
      "vpc:bandwidths:delete",
      # NAT gateway + SNAT rules — used for shared worker subnet egress.
      "nat:natGateways:create",
      "nat:natGateways:get",
      "nat:natGateways:list",
      "nat:natGateways:update",
      "nat:natGateways:delete",
      "nat:snatRules:create",
      "nat:snatRules:get",
      "nat:snatRules:list",
      "nat:snatRules:delete",
      # ECS / Compute
      "ecs:cloudServers:create",
      # Ownership server-tags: stamped at create (server_tags in the create
      # body) and read back at orphan recovery so a same-named machine of
      # another cluster is never adopted. Unverified live: if the tagged
      # create 403s despite these actions, suspect the tag actions need the
      # TMS-style names instead.
      "ecs:cloudServerTags:create",
      "ecs:cloudServerTags:list",
      "ecs:cloudServers:get",
      "ecs:cloudServers:list",
      "ecs:cloudServers:delete",
      "ecs:cloudServers:start",
      "ecs:cloudServers:stop",
      "ecs:cloudServers:reboot",
      "ecs:cloudServers:showServer",
      # Nova V2 list — used by findInstanceByName for orphan-instance recovery
      # (the OTC ECS V1 SDK package does not expose List).
      "ecs:servers:list",
      "ecs:serverKeypairs:create",
      "ecs:serverKeypairs:get",
      "ecs:serverKeypairs:list",
      "ecs:serverKeypairs:delete",
      # ECS server groups (Nova os-server-groups) — hard anti-affinity for
      # control-plane / worker pools. Without this action the provider cannot
      # list/create/delete server groups (403 "Policy doesn't allow
      # ecs:serverGroups:manage"); anti-affinity then degrades to a no-op
      # (the machine is still created, just without the placement hint).
      "ecs:serverGroups:manage",
      # ELB fine-grained actions (dedicated ELB v3 backend; the shared v2
      # backend is authorized by the system-role assignment further below).
      "elb:loadbalancers:create",
      "elb:loadbalancers:get",
      "elb:loadbalancers:list",
      "elb:loadbalancers:delete",
      "elb:listeners:create",
      "elb:listeners:get",
      "elb:listeners:list",
      "elb:listeners:delete",
      "elb:pools:create",
      "elb:pools:get",
      "elb:pools:list",
      "elb:pools:delete",
      "elb:members:create",
      "elb:members:get",
      "elb:members:list",
      "elb:members:delete",
      "elb:healthmonitors:create",
      "elb:healthmonitors:get",
      "elb:healthmonitors:list",
      "elb:healthmonitors:delete",
      # IMS — resolve OTCMachine.Spec.Image by name (incl. the private Flatcar
      # image). Only needed when Image is a name; UUIDs skip the lookup.
      "ims:images:list",
      "ims:images:get",
      # EVS (csi-driver-otc dynamic PersistentVolumes) — surfaced live
      # 2026-07-16 as EVS.2056 "Policy doesn't allow evs:volumes:list to be
      # performed" during PVC provisioning on a csi: otc cluster. Action list
      # per cloud-provider-otc/docs/context/otc-iam-permissions.md, which
      # itself flags this as "a starting point, not a verified minimal grant" —
      # if a fresh principal still 403s on EVS with just this, the documented
      # fallback is the broader EVS Administrator system-defined role (same
      # pattern as elb_fullaccess_role_name below for shared ELB).
      "evs:volumes:create",
      "evs:volumes:get",
      "evs:volumes:list",
      "evs:volumes:delete",
      # Also surfaced live 2026-07-16, NOT in the doc above: AttachVolume
      # failed with Pdp.0001 "Policy doesn't allow evs:volumes:use to be
      # performed" even with the 4 actions above granted — attach needs this
      # separately from the CreateVolume/DeleteVolume/list/get set.
      "evs:volumes:use",
      # ECS volume attach/detach (csi-driver-otc's ControllerPublish/Unpublish,
      # via OTC's modern cloudservers API, not the blocked legacy Nova
      # volume-attach endpoint). Confirmed set per the same doc above.
      "ecs:serverVolumeAttachments:list",
      "ecs:serverVolumeAttachments:create",
      "ecs:serverVolumeAttachments:delete",
      "ecs:serverVolumeAttachments:get",
      # Also surfaced live 2026-07-16, NOT in the doc above: attach still 403'd
      # ("Policy doesn't allow ecs:cloudServers:attach to be performed") with
      # all 4 serverVolumeAttachments actions above granted — the modern
      # cloudservers attach call needs this action too, distinct from
      # serverVolumeAttachments:create. Confirmed the real action name (not
      # guessed) via Huawei's ECS API "Permissions Policies and Supported
      # Actions" doc (ecs_06_0010.html) — that same doc also names a DISTINCT
      # detach action (not "ecs:cloudServers:detach"), added proactively here
      # since detach will hit the same wall on PVC/pod delete otherwise.
      "ecs:cloudServers:attach",
      "ecs:cloudServers:detachVolume",
    ]
  }
}

# OTC IAM requires role assignment via a group (direct user assignment not supported in provider).
resource "opentelekomcloud_identity_group_v3" "capi" {
  name        = "capi-controller-group"
  description = "Group for cluster-api-provider-otc controller user"
}

resource "opentelekomcloud_identity_group_membership_v3" "capi" {
  group = opentelekomcloud_identity_group_v3.capi.id
  users = [opentelekomcloud_identity_user_v3.capi.id]
}

# Assign the policy to the group scoped to the new project.
resource "opentelekomcloud_identity_role_assignment_v3" "capi" {
  role_id    = opentelekomcloud_identity_role_v3.capi.id
  group_id   = opentelekomcloud_identity_group_v3.capi.id
  project_id = opentelekomcloud_identity_project_v3.capi_dev.id
}

# --- Shared ELB (classic Neutron LBaaS v2) authorization ----------------------
# The control-plane endpoint uses a SHARED ELB (opentelekomcloud_lb_loadbalancer_v2,
# the Neutron LBaaS v2 API at /v2.0/lbaas). That API is authorized by an OTC
# *system-defined role*, NOT by the fine-grained "elb:*" actions in the custom
# policy above. Verified empirically: with elb:* (and explicit elb:loadbalancers:*)
# granted, the v2 endpoint still returns
#   NeutronError "Policy doesn't allow 'get_loadbalancer' to be performed"
# i.e. fine-grained IAM does not satisfy the Neutron policy engine. The ELB
# FullAccess system role is what grants shared-LB management (mirrors how ELB
# ReadOnlyAccess = system_all_6 grants v2 reads, verified in a reference tenant).
data "opentelekomcloud_identity_role_v3" "elb_fullaccess" {
  name = var.elb_fullaccess_role_name
}

resource "opentelekomcloud_identity_role_assignment_v3" "capi_elb_fullaccess" {
  role_id    = data.opentelekomcloud_identity_role_v3.elb_fullaccess.id
  group_id   = opentelekomcloud_identity_group_v3.capi.id
  project_id = opentelekomcloud_identity_project_v3.capi_dev.id
}

# AK/SK credential for the controller. This is what goes into the K8s secret.
resource "opentelekomcloud_identity_credential_v3" "capi" {
  user_id     = opentelekomcloud_identity_user_v3.capi.id
  description = "CAPI OTC provider dev credentials"

  depends_on = [opentelekomcloud_identity_role_assignment_v3.capi]
}

# Populates the management cluster directly — no separate `kubectl` step.
# Same shape as config/samples/otc-credentials.yaml, including the
# clusterctl.cluster.x-k8s.io/move label (standalone Secrets aren't part of
# the CAPI ownership graph and are only moved by `clusterctl move` when
# carrying it).
resource "kubernetes_secret_v1" "otc_credentials" {
  metadata {
    name      = "otc-credentials"
    namespace = "default"
    labels = {
      "clusterctl.cluster.x-k8s.io/move" = ""
    }
  }

  data = {
    accessKey   = opentelekomcloud_identity_credential_v3.capi.access
    secretKey   = opentelekomcloud_identity_credential_v3.capi.secret
    domainName  = var.domain_name
    projectName = opentelekomcloud_identity_project_v3.capi_dev.name
  }

  type = "Opaque"
}
