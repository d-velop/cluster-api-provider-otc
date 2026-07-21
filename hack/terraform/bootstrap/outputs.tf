output "project_id" {
  description = "ID of the newly created OTC project"
  value       = opentelekomcloud_identity_project_v3.capi_dev.id
}

output "project_name" {
  description = "Name of the newly created OTC project"
  value       = opentelekomcloud_identity_project_v3.capi_dev.name
}

# --- capi-controller (runtime credential) -------------------------------------

output "access_key" {
  description = "AK for the capi-controller IAM user"
  value       = opentelekomcloud_identity_credential_v3.capi.access
  sensitive   = true
}

output "secret_key" {
  description = "SK for the capi-controller IAM user"
  value       = opentelekomcloud_identity_credential_v3.capi.secret
  sensitive   = true
}

# kubectl_secret_command is gone — iam.tf's kubernetes_secret_v1.otc_credentials
# populates the management cluster directly as part of `terraform apply`
# (kubeconfig_path/kube_context variables control which cluster/context).

# SWR outputs removed 2026-07-15: CCM/CSI images live on GHCR
# (ghcr.io/d-velop/otc-cloud-controller-manager, ghcr.io/d-velop/csi-driver-otc)
# since the public-release migration; the SWR org/repos/publisher are gone.

# --- Flatcar images, keyed by Kubernetes version --------------------------------
# (empty map unless var.obs_bucket is set and at least one listed version's
# qcow2 was built)

output "flatcar_image_ids" {
  description = "OTC IMS image UUID per registered Flatcar version"
  value       = { for v, r in opentelekomcloud_ims_image_v2.flatcar : v => r.id }
}

output "flatcar_image_names" {
  description = "Registered Flatcar image names per version — referenced by config/samples/cluster-template-flatcar.yaml and clusterclass-otc-*.yaml (image lookup by name)"
  value       = { for v, r in opentelekomcloud_ims_image_v2.flatcar : v => r.name }
}

output "flatcar_obs_bucket" {
  description = "OBS bucket created to hold the Flatcar image(s)"
  value       = try(opentelekomcloud_obs_bucket.flatcar[0].bucket, null)
}
