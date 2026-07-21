# Dev Credentials Terraform Design

## Goal

Provision the OTC IAM resources needed to test the cluster-api-provider-otc controller with real credentials. Creates an isolated OTC project, a scoped IAM user, a least-privilege custom policy, and AK/SK credentials — then outputs a ready-to-paste `kubectl create secret` command.

## Location

```
hack/terraform/dev-credentials/
├── main.tf                    # provider config, local backend
├── variables.tf               # inputs: domain_name, project_name, region, admin creds
├── iam.tf                     # all IAM resources in creation order
├── outputs.tf                 # access_key, secret_key, kubectl command
├── terraform.tfvars.example   # committed placeholder values
└── .gitignore                 # excludes terraform.tfvars, .terraform/, *.tfstate*
```

`hack/` is for developer tooling. The real `terraform.tfvars` (containing admin credentials) is gitignored.

## Provider

- **Provider:** `opentelekomcloud/opentelekomcloud`
- **Auth:** domain-level admin credentials from `terraform.tfvars` (used only to create the project and user; never stored in OTC)
- **Backend:** local (no remote state)
- **Region:** `eu-de` (configurable via variable)

## Resources

Created in this order:

### 1. OTC Project — `opentelekomcloud_identity_project_v3`

Name: `<region>_<project_suffix>`, e.g. `eu-de_capi-dev` with the variable
defaults (region prefix is OTC convention).
Provides full resource isolation from other projects in the domain.

### 2. IAM User — `opentelekomcloud_identity_user_v3`

Name: `capi-controller`.
Password: auto-generated via `random_password`, stored only in Terraform state.
The user is domain-scoped (OTC requirement); access is restricted to the new project via the policy assignment.

### 3. Custom Policy — `opentelekomcloud_identity_role_v3`

Name: `capi-controller-policy`.
`display_layer = "project"` — scoped to project level, not domain.
Contains a single `Allow` statement with the actions listed below.

### 4. Policy Assignment — `opentelekomcloud_identity_role_assignment_v3`

Binds `capi-controller-policy` to `capi-controller` in the scope of the new project.
The user has no permissions outside this project.

### 5. AK/SK Credential — `opentelekomcloud_identity_credential_v3`

Created for `capi-controller`. This is what goes into the Kubernetes secret.
Terraform marks both `access` and `secret` outputs as sensitive.

## IAM Policy — Action List

```json
{
  "Version": "1.1",
  "Statement": [{
    "Effect": "Allow",
    "Action": [
      "vpc:vpcs:create", "vpc:vpcs:get", "vpc:vpcs:list", "vpc:vpcs:delete",
      "vpc:subnets:create", "vpc:subnets:get", "vpc:subnets:delete",
      "vpc:networks:get",
      "vpc:securityGroups:create", "vpc:securityGroups:get", "vpc:securityGroups:delete",
      "vpc:securityGroupRules:create", "vpc:securityGroupRules:get", "vpc:securityGroupRules:delete",
      "vpc:floatingIps:create", "vpc:floatingIps:get", "vpc:floatingIps:update", "vpc:floatingIps:delete",
      "vpc:ports:get",
      "ecs:cloudServers:create", "ecs:cloudServers:get", "ecs:cloudServers:list",
      "ecs:cloudServers:delete", "ecs:cloudServers:start", "ecs:cloudServers:stop",
      "ecs:cloudServers:reboot", "ecs:cloudServers:showServer",
      "ecs:serverKeypairs:create", "ecs:serverKeypairs:get",
      "ecs:serverKeypairs:list", "ecs:serverKeypairs:delete",
      "elb:loadbalancers:create", "elb:loadbalancers:get",
      "elb:loadbalancers:list", "elb:loadbalancers:delete",
      "elb:listeners:create", "elb:listeners:get",
      "elb:listeners:list", "elb:listeners:delete",
      "elb:pools:create", "elb:pools:get", "elb:pools:list", "elb:pools:delete",
      "elb:members:create", "elb:members:get", "elb:members:list", "elb:members:delete",
      "elb:healthmonitors:create", "elb:healthmonitors:get",
      "elb:healthmonitors:list", "elb:healthmonitors:delete"
    ]
  }]
}
```

Rationale for omissions:
- No `update` on VPCs, subnets, security groups — controller never patches existing resources
- No `vpc:subnets:list` — not present in OTC IAM action registry; `get` covers it
- No `ecs:cloudServers:createServers` — controller uses the single-server `create` action

## Outputs

| Name | Sensitive | Value |
|------|-----------|-------|
| `project_id` | no | ID of the new OTC project |
| `access_key` | yes | AK for the capi-controller user |
| `secret_key` | yes | SK for the capi-controller user |
| `kubectl_secret_command` | yes | Complete `kubectl create secret generic otc-credentials ...` command |

The `kubectl_secret_command` output includes `--from-literal=domainName=` from `var.domain_name` so it can be pasted directly.

## Variables

| Name | Description | Default |
|------|-------------|---------|
| `domain_name` | OTC domain name (e.g. `OTC-EU-DE-000...`) | — |
| `region` | OTC region | `eu-de` |
| `project_suffix` | Suffix for project name | `capi-dev` |
| `admin_user` | Admin username for bootstrapping | — |
| `admin_password` | Admin password | — (sensitive) |

## Usage

```bash
cd hack/terraform/dev-credentials
cp terraform.tfvars.example terraform.tfvars
# edit terraform.tfvars with real values
terraform init
terraform apply
terraform output -raw kubectl_secret_command | bash
```

## Security Notes

- `terraform.tfvars` is gitignored — never commit it
- `*.tfstate*` is gitignored — state contains the AK/SK in plaintext
- The generated user has no console access (password-only API access via AK/SK)
- To rotate credentials: `terraform taint opentelekomcloud_identity_credential_v3.capi && terraform apply`
- To tear down all test resources: `terraform destroy`
