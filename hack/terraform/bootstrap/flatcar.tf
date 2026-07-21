# Flatcar node image (optional, opt-in via var.obs_bucket).
#
# Creates the OBS bucket, uploads the locally-built qcow2(s)
# (hack/flatcar-image/build.sh output), and registers each as an OTC IMS
# image — all through this project's bootstrap credential, so the upload
# needs no separate aws CLI / upload.sh step.
#
# Guarded so the IAM/credentials apply is unaffected: the resources only
# exist when obs_bucket is set AND a version's qcow2 has actually been
# built locally.

locals {
  # A version registers only if its qcow2 has actually been built locally —
  # listing a version in var.flatcar_k8s_versions before running
  # `K8S_VERSION=<v> hack/flatcar-image/build.sh` is a no-op, not an error.
  flatcar_source_path = { for v in var.flatcar_k8s_versions : v => "${path.module}/../../flatcar-image/flatcar-otc-k8s-${v}.qcow2" }
  flatcar_versions = var.obs_bucket != "" ? toset([
    for v in var.flatcar_k8s_versions : v if fileexists(local.flatcar_source_path[v])
  ]) : toset([])
  flatcar_enabled = var.obs_bucket != ""
}

# OBS buckets are account/region-scoped (reachable from any project with the
# same AK/SK), so the bucket + objects stay on the default provider — IMS in
# the capi-dev project below reads each object via image_url. Only the IMS
# image is project-scoped and must live in the controller's project. One
# bucket holds every registered Flatcar version's qcow2.
resource "opentelekomcloud_obs_bucket" "flatcar" {
  count  = local.flatcar_enabled ? 1 : 0
  bucket = var.obs_bucket
  acl    = "private"
}

# etag triggers re-upload when a version's local image is rebuilt.
resource "opentelekomcloud_obs_bucket_object" "flatcar" {
  for_each = local.flatcar_versions
  bucket   = opentelekomcloud_obs_bucket.flatcar[0].bucket
  key      = "flatcar-otc-k8s-${each.value}.qcow2"
  source   = local.flatcar_source_path[each.value]
  etag     = filemd5(local.flatcar_source_path[each.value])
}

# os_version must be a value the OTC IMS API accepts. Flatcar isn't in the
# standard catalog, so we use "Other Linux(64 bit)" as a generic placeholder;
# ECS still boots the qcow2 normally (it only affects metadata/UI labelling).
#
resource "opentelekomcloud_ims_image_v2" "flatcar" {
  provider    = opentelekomcloud.capi_project
  for_each    = local.flatcar_versions
  name        = "capi-flatcar-k8s-${each.value}"
  image_url   = "${opentelekomcloud_obs_bucket.flatcar[0].bucket}:${opentelekomcloud_obs_bucket_object.flatcar[each.value].key}"
  os_version  = "Other Linux(64 bit)"
  min_disk    = var.min_disk_gb
  description = "Flatcar Linux with Kubernetes systemd-sysext baked in. Built by hack/flatcar-image/build.sh."

  depends_on = [opentelekomcloud_obs_bucket_object.flatcar]
}
