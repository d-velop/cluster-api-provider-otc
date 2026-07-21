terraform {
  required_version = ">= 1.5"

  required_providers {
    opentelekomcloud = {
      source  = "opentelekomcloud/opentelekomcloud"
      version = "~> 1.36"
    }
    random = {
      source  = "hashicorp/random"
      version = "~> 3.0"
    }
    kubernetes = {
      source  = "hashicorp/kubernetes"
      version = "~> 2.30"
    }
    null = {
      source  = "hashicorp/null"
      version = "~> 3.2"
    }
  }

  backend "local" {}
}

# Populates otc-credentials directly in the management cluster (see iam.tf's
# kubernetes_secret_v1.otc_credentials) — no separate kubectl step needed.
provider "kubernetes" {
  config_path    = pathexpand(var.kubeconfig_path)
  config_context = var.kube_context
}

# Bootstrap identity: a full-permission (domain- or project-admin-level)
# AK/SK, exported directly as OS_ACCESS_KEY / OS_SECRET_KEY before running
# terraform. Prefer a PERMANENT key when one with sufficient permissions is
# available. If the only full-permission identity you have access to is
# itself session-scoped (e.g. a broader role only obtainable via
# otc-auth/OIDC temp-access-token), set ak_sk_security_token too — this
# project creates the IAM users in one apply, and provider
# configs cannot consume values computed by resources in the same run, so
# every resource below authenticates with this same bootstrap credential
# regardless of which identity it's provisioning for.
provider "opentelekomcloud" {
  auth_url       = "https://iam.${var.region}.otc.t-systems.com/v3"
  domain_name    = var.domain_name
  tenant_name    = var.region
  region         = var.region
  security_token = var.ak_sk_security_token
}

# The Flatcar IMS image (and nothing else in this project) must live in the
# SAME project the CAPI controller uses (the capi-dev sub-project), because a
# private IMS image is project-scoped: an image registered in the parent
# "eu-de" project is invisible to the controller authenticating to
# "eu-de_capi-dev". (OBS buckets/objects are account/region-scoped,
# so they stay on the default provider above.)
#
# Re-enabled 2026-07-10 for the phase-2 Flatcar apply: the capi-dev project
# now exists from the first apply, so this bootstrap identity can scope a
# token into it. Paired with flatcar.tf's ims_image_v2 resource and
# outputs.tf's two flatcar_image_* outputs.
provider "opentelekomcloud" {
  alias          = "capi_project"
  auth_url       = "https://iam.${var.region}.otc.t-systems.com/v3"
  domain_name    = var.domain_name
  tenant_name    = "${var.region}_${var.project_suffix}"
  region         = var.region
  security_token = var.ak_sk_security_token
}
