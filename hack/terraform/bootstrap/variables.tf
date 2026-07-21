variable "domain_name" {
  description = "OTC domain name (e.g. OTC-EU-DE-00000000001000000000)"
  type        = string
}

variable "ak_sk_security_token" {
  description = "OTC security token (STS-style, e.g. from `otc-auth temp-access-token create`), required only if OS_ACCESS_KEY/OS_SECRET_KEY are themselves a temporary/session credential rather than a permanent AK/SK. Leave empty (default) when using a permanent key."
  type        = string
  default     = ""
  sensitive   = true
}

variable "region" {
  description = "OTC region"
  type        = string
  default     = "eu-de"
}

variable "project_suffix" {
  description = "Suffix appended to region to form the project name (e.g. capi-dev → eu-de_capi-dev)"
  type        = string
  default     = "capi-dev"
}

variable "elb_fullaccess_role_name" {
  description = <<-EOT
    OTC internal name of the "ELB FullAccess" system-defined role, assigned to the
    CAPI group so the controller can manage SHARED (classic Neutron LBaaS v2) ELBs.
    Fine-grained elb:* actions do NOT authorize the v2 LBaaS API (Neutron policy),
    so this role assignment is required. For reference, ELB ReadOnlyAccess is
    system_all_6 in a reference tenant. Discover the FullAccess name with privileged creds:
    `OTC_AK=$OS_ACCESS_KEY OTC_SK=$OS_SECRET_KEY OTC_DOMAIN=$OS_DOMAIN_NAME OTC_PROJECT=eu-de go run ./hack/elb-probe`
  EOT
  type        = string
}

# --- Flatcar image (optional) -------------------------------------------------
# Set obs_bucket to enable: terraform then creates the bucket, uploads the
# locally-built qcow2 (hack/flatcar-image/build.sh output), and registers it as
# an IMS image. Left empty (default), the Flatcar resources are skipped so the
# IAM/credentials apply is unaffected. Each version is also skipped if the
# local qcow2 has not been built yet.

variable "obs_bucket" {
  description = "OBS bucket to create and upload the Flatcar qcow2(s) into (globally unique). Empty disables the Flatcar image resources."
  type        = string
  default     = ""
}

variable "flatcar_k8s_versions" {
  description = "Kubernetes versions to register as Flatcar IMS images (object key flatcar-otc-k8s-<v>.qcow2, image name capi-flatcar-k8s-<v>). Each version is skipped unless hack/flatcar-image/flatcar-otc-k8s-<v>.qcow2 has actually been built locally, so listing a version here before running build.sh is a no-op, not an error."
  type        = list(string)
  default     = ["1.34.9", "1.35.6", "1.36.2"]
}

variable "min_disk_gb" {
  description = "Minimum disk size in GiB for instances created from the Flatcar image"
  type        = number
  default     = 10
}

# --- Management cluster (populating otc-credentials directly) ----------------

variable "kubeconfig_path" {
  description = "Path to the kubeconfig holding the management cluster's context"
  type        = string
  default     = "~/.kube/config"
}

variable "kube_context" {
  description = "kubectl context name for the management cluster"
  type        = string
  default     = "k3d-capi-mgmt"
}
