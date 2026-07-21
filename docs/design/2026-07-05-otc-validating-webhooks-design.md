# OTC Validating Webhooks — Design Spec

**Date:** 2026-07-05
**Status:** Approved (design), pending implementation plan
**Author:** brainstorming session

## Goal

Add admission-time validating webhooks to the OTC CAPI provider for the checks
that CEL `XValidation` cannot express, and move the one cross-object check that
does not belong at admission to the reconcile loop. Turn the currently-idle
webhook server scaffolding in `cmd/main.go` into real, registered webhooks.

## Background / why

- Validation today is **CEL `XValidation`** (template immutability,
  `controlPlaneLoadBalancer.type` immutability) + static `+kubebuilder:default`
  markers. `cmd/main.go` already builds a `webhook.Server` but **registers
  nothing** — dead scaffolding.
- CEL on a `spec` subresource **cannot read `status`**, so it cannot express
  *"immutable once provisioned."* CEL also cannot do cross-resource lookups
  (e.g. "the referenced Secret exists").
- Calling the OTC cloud API from the admission path is an anti-pattern (external
  dependency, latency, availability coupling) — so cloud-aware checks stay in
  the controller.

## Scope (the three checks, resolved)

### Check #1 — OTCCluster IdentityRef Secret existence + keys (webhook)
On **create and update** of an `OTCCluster`: if `spec.identityRef` is set, GET
the referenced Secret and reject if it is missing or is missing any required
key. Namespace resolution mirrors `ClusterScope`: `spec.identityRef.namespace`
when set, otherwise the OTCCluster's own `metadata.namespace`.
- Required keys: `accessKey`, `secretKey`, `domainName`.
- `projectName` is optional (falls back to region) — **not** required.
- Requires a Kubernetes client injected into the validator.

### Check #3 — status-conditional immutability (webhook)
CEL cannot read `status`, so these "immutable after provisioning" rules are the
genuine webhook use case. All are **update-only**; edits are allowed while the
resource is not yet provisioned.

- **OTCCluster** — when `oldObj.Status.Ready == true`, reject changes to:
  - `spec.region`
  - `spec.network.vpc` (`id`, `name`, `cidr`)
  - `spec.identityRef` (`name`, `namespace`)
- **OTCMachine** — when `oldObj.Status.InstanceID != nil`, reject changes to:
  - `spec.flavor`, `spec.image`, `spec.subnet`, `spec.rootVolume`

Rationale: once the VPC/subnets exist (cluster Ready) or the ECS instance is
built (InstanceID set), these fields cannot be honored by mutating live
infrastructure; a silent no-op edit is a footgun. MachineDeployment-managed
machines come from immutable templates already (OTCMachineTemplate is
CEL-immutable); this guards hand-edited/standalone OTCMachines and direct
OTCCluster edits.

### Check #2 — cross-object subnet/SG membership (reconcile, NOT webhook)
`OTCMachineSpec.Subnet` / `SecurityGroups` (both optional, usually empty) should
belong to the owning cluster's network. This is **not** done at admission (an
OTCMachine has no reliable link to its OTCCluster on create — the
`Machine → Cluster → OTCCluster` chain / ownerRef is not yet established — and
verifying IDs needs a cloud/status read). Instead, validate during **OTCMachine
reconcile**, where `MachineScope` already resolves the `OTCCluster`:
- If `Spec.Subnet` is set, it must match one of `OTCCluster.Status.Network.Subnets[].ID`.
- If `Spec.SecurityGroups` is set, each must match one of
  `OTCCluster.Status.Network.SecurityGroups[].ID`.
- On mismatch: set `InstanceReady=False` with a clear reason + emit a `Warning`
  Event (`recorder.Eventf`), and do **not** submit the ECS create. Return without
  error (terminal-ish; operator fixes the ref). Only enforce once
  `OTCCluster.Status.Network` is populated (skip while the cluster is still
  reconciling its network, to avoid false negatives).

## Architecture

Two `admission.CustomValidator` implementations, registered on the existing
webhook server in `cmd/main.go`. No mutating/defaulting webhook, no conversion
webhook.

- **Files:** `internal/webhook/v1beta1/otccluster_webhook.go` and
  `internal/webhook/v1beta1/otcmachine_webhook.go`, each with a
  `SetupWebhookWithManager(mgr)` and a `+kubebuilder:webhook:...` marker.
  `internal/webhook/<version>/` is the current CAPI-core / kubebuilder-v4
  convention (older CAPA/CAPZ co-locate in `api/<version>/*_webhook.go`; either
  is "big-provider" idiomatic — we follow current core). Prefer scaffolding via
  `kubebuilder create webhook --group infrastructure --version v1beta1 --kind
  OTCCluster --programmatic-validation` (and OTCMachine) so the `PROJECT` file,
  markers, and kustomize wiring stay consistent, then fill in the logic.
- **Validator structs** hold `client.Client` (from `mgr.GetClient()`) for the
  Secret lookup (OTCCluster) — OTCMachine's validator needs no client.
- **Registration** in `cmd/main.go`: call each `SetupWebhookWithManager(mgr)`
  (guarded behind the existing pattern), keeping the already-built
  `webhookServer`.
- **admission API** (controller-runtime v0.23.1): implement
  `ValidateCreate(ctx, obj) (admission.Warnings, error)`,
  `ValidateUpdate(ctx, oldObj, newObj) (admission.Warnings, error)`,
  `ValidateDelete(ctx, obj) (admission.Warnings, error)`. `ValidateDelete` is a
  no-op (return `nil, nil`). Wire with
  `ctrl.NewWebhookManagedBy(mgr).For(&infrav1.OTCCluster{}).WithValidator(v).Complete()`.
- **Marker config:** `mutating=false`, `failurePolicy=fail`, `verbs=create;update`,
  `groups=infrastructure.cluster.x-k8s.io`, appropriate `resources`/`versions`,
  `name=...`, `sideEffects=None`, `admissionReviewVersions=v1`.

### failurePolicy
`Fail` on both webhooks (decided): a broken/uninstalled webhook blocks
OTCCluster/OTCMachine writes. Acceptable for a management-plane provider and
preserves the guarantee. (Alternative `Ignore` fails open — rejected.)

### cert-manager dependency — matches the CAPI ecosystem standard
The provider gains a cert-manager dependency (it had none), but this is **exactly
how big CAPI providers work**, not a novel imposition — verified 2026-07-05:

- cert-manager is a **hard dependency of CAPI core and infrastructure providers**
  (CAPA, CAPZ, etc.) for webhook TLS. `clusterctl init` installs it automatically
  (detects an existing install, else installs a default version and waits for it
  to be Ready before applying providers). Manual/YAML installs must apply
  cert-manager first.
- The pattern this spec uses — controller-runtime `CustomValidator` →
  `ValidatingWebhookConfiguration` annotated `cert-manager.io/inject-ca-from` →
  cert-manager's cainjector fills `caBundle`, tied to a self-signed
  `Issuer` + `Certificate` — is precisely what CAPA/CAPZ do.
- **Cert rotation:** cert-manager renews the Certificate; there is a brief window
  where the injected `caBundle` and the mounted Secret are out of sync. This is
  handled by controller-runtime's **certwatcher**, which reloads the served cert
  when the mounted Secret changes. The existing `--webhook-cert-path` /
  `--webhook-cert-name` / `--webhook-cert-key` flags + `webhook.Options{CertDir…}`
  scaffolding already in `cmd/main.go` is exactly this mechanism — reuse it; the
  cert-manager Certificate's Secret is mounted into the manager pod via
  `manager_webhook_patch.yaml`.

Document cert-manager as an install prerequisite (alongside the existing Flatcar
ignition-gate note in `STATUS.md` / `README.md`) — though `clusterctl init` users
get it for free.

## Config / kustomize wiring

- **`config/webhook/`** (new): `service.yaml`, `kustomization.yaml`;
  `manifests.yaml` is generated by `controller-gen` from the markers
  (`ValidatingWebhookConfiguration`).
- **`config/certmanager/`** (new): self-signed `Issuer` + `Certificate` +
  `kustomization.yaml`.
- **`config/crd/kustomization.yaml`**: uncomment the `[WEBHOOK]` conversion
  patch section only if needed (not needed — no conversion webhook), and the
  cainjection section is driven from `config/default`.
- **`config/default/kustomization.yaml`**: uncomment `../webhook`,
  `../certmanager`, `manager_webhook_patch.yaml`, and the
  `webhookcainjection_patch.yaml` + the `[CERTMANAGER]` vars replacement so the
  `cert-manager.io/inject-ca-from` annotation and CA bundle are injected.
- **RBAC:** the OTCCluster validator lists/gets Secrets — already covered by the
  existing `secrets` RBAC grant (get;list;watch). No new marker.
- Run `make manifests` to regenerate.

## Error handling / edge cases

- **Secret lookup:** GET via the manager's cached client. Not-found or
  missing-key → deny with a precise message naming the missing key(s).
  Transient API errors → return the error (deny; admission retries).
- **Controller self-conflict:** none. The controller writes guarded OTCCluster
  fields only to `status` (e.g. `Status.Network.VPCID`), never to
  `spec.region`/`spec.network.vpc`/`spec.identityRef`. It sets
  `spec.controlPlaneEndpoint` **before** Ready flips and that field is not
  guarded. For OTCMachine it sets `spec.providerID` (not in the guarded set).
  So the controller's own patches never trip the immutability rules.
- **cert-manager absent:** webhook install fails loudly at deploy — documented
  prerequisite.

## Testing

- **envtest** (`internal/controller/suite_test.go` or a webhook suite): use
  `envtest.WebhookInstallOptions` pointing at `config/webhook` generated
  manifests; start the webhook server in the test manager; register both
  webhooks. Cases:
  - OTCCluster create with IdentityRef → Secret missing → **rejected**.
  - OTCCluster create → Secret present with all keys → **accepted**;
    missing one key → **rejected**.
  - OTCCluster update: `region` change when `Status.Ready` → **rejected**;
    same change when not Ready → **accepted**.
  - OTCMachine update: `flavor` change when `Status.InstanceID` set →
    **rejected**; when unset → **accepted**.
- **Unit tests** on the validate functions directly (fake client for the Secret
  lookup) — table-driven, covering each guarded field + the required keys.
- **Check #2 reconcile test:** OTCMachine with a `Subnet` not in
  `OTCCluster.Status.Network.Subnets` → `InstanceReady=False` + Event, no ECS
  submit (fake recorder + scope).
- **Live verification:** deploy to the k3d mgmt cluster (cert-manager present),
  confirm the `ValidatingWebhookConfiguration` installs, the cert is injected,
  and a bad OTCCluster (missing-secret) is rejected by `kubectl apply`.

## Non-goals

- No mutating/defaulting webhook (static defaults stay as `+kubebuilder:default`).
- No conversion webhook (single API version).
- No OTC cloud API calls from the admission path.
- No validation of flavor/image *existence* (belongs at reconcile; out of scope
  here).

## Open risks

- `failurePolicy: Fail` couples OTCCluster/OTCMachine writes to webhook
  availability. Mitigated by narrow scope (two resources) and the mgmt-plane
  context.
- Webhook file location must match `kubebuilder create webhook` for the repo's
  v4 single-group layout; the implementer should scaffold via kubebuilder (or
  mirror its output) rather than hand-place, to keep `make manifests` markers
  and kustomize wiring consistent.
