# Flatcar Linux Image for OTC

Bake a Flatcar OpenStack qcow2 with the Kubernetes systemd-sysext (kubelet,
kubeadm, kubectl) baked in, upload it to OTC OBS, and let Terraform register
it as an IMS image. Workload-cluster nodes can then boot from this image
without needing internet egress to install k8s packages.

## Prerequisites

- Docker (used to run libguestfs in a Linux container so this works on macOS).
- `curl`, `bunzip2` on PATH.
- Active OTC AK/SK in the shell for the terraform step. (Superseded 2026-07-10 —
  the old `dev-credentials/login.sh` OIDC helper is retired; `hack/terraform/bootstrap`
  expects a full-permission, permanent AK/SK exported directly as
  `OS_ACCESS_KEY`/`OS_SECRET_KEY`, see its README.)

The OBS bucket is **created by terraform** and the built qcow2 is uploaded into
it through the opentelekomcloud provider — no manual bucket creation and no
`aws`/`upload.sh` step required. (`upload.sh` is kept as an optional manual
alternative if you'd rather upload outside terraform.)

## Pinned versions

The defaults are baked into `build.sh`. Override via env vars:

| Variable          | Default     | Purpose                                              |
|-------------------|-------------|------------------------------------------------------|
| `FLATCAR_CHANNEL` | `stable`    | Flatcar release channel                              |
| `FLATCAR_VERSION` | `4593.2.4`  | Specific Flatcar version                             |
| `K8S_VERSION`     | `1.34.9`    | Kubernetes version (must match KCP `spec.version`)   |
| `SYSEXT_RELEASE`  | `kubernetes-v${K8S_VERSION}` | Tag in `flatcar/sysext-bakery` releases |

For the upload step:

| Variable          | Default                                | Purpose                       |
|-------------------|----------------------------------------|-------------------------------|
| `OBS_BUCKET`      | _required_                             | OBS bucket name               |
| `OBS_REGION`      | `eu-de`                                | OBS region                    |
| `OBS_ENDPOINT`    | `https://obs.eu-de.otc.t-systems.com`  | OBS S3-compatible endpoint    |

## Workflow

```sh
# 1. Bake (downloads Flatcar + sysext on first run, caches in .work/)
./build.sh

# 2. Create the bucket, upload the qcow2, and register the IMS image. The
#    Flatcar resources live in the bootstrap module (opt-in via obs_bucket);
#    applying it also reconciles the IAM/credentials (idempotent).
#    (Superseded 2026-07-10 — was hack/terraform/dev-credentials; see that
#    project's README for the full apply recipe, incl. required vars.)
cd ../terraform/bootstrap
terraform init
terraform apply -var "obs_bucket=capi-otc-flatcar"
terraform output flatcar_image_names   # map keyed by k8s version; already referenced by the samples by name
```

The workload sample (`config/samples/cluster-template-flatcar.yaml`) references
the image **by name** (`capi-flatcar-k8s-1.34.9`), so once the apply succeeds a
Flatcar cluster resolves it automatically — no UUID copy/paste needed.

## Management-cluster prerequisite: Ignition feature gate

Flatcar's first-boot bootstrapper is Ignition, so the sample sets
`format: ignition` on the KubeadmControlPlane and KubeadmConfigTemplate. CAPI's
kubeadm bootstrap **and** control-plane controllers reject that field unless the
`KubeadmBootstrapFormatIgnition` feature gate is enabled — otherwise
`terraform`/`kubectl apply` fails with:

> `spec.kubeadmConfigSpec.format: Forbidden: can be set only if the KubeadmBootstrapFormatIgnition feature gate is enabled`

Enable it when initializing the management cluster:

```sh
EXP_KUBEADM_BOOTSTRAP_FORMAT_IGNITION=true clusterctl init
```

For an already-initialized cluster, flip `KubeadmBootstrapFormatIgnition=false`
→ `true` in the `--feature-gates` arg of both managers (inspect the current arg
with `kubectl get deploy <name> -o jsonpath='{.spec.template.spec.containers[0].args}'`
first, since the surrounding gates vary), then let them roll:

```sh
# capi-kubeadm-bootstrap-controller-manager  (-n capi-kubeadm-bootstrap-system)
# capi-kubeadm-control-plane-controller-manager  (-n capi-kubeadm-control-plane-system)
kubectl patch deploy <name> -n <ns> --type=json \
  -p='[{"op":"replace","path":"/spec/template/spec/containers/0/args/<idx>","value":"--feature-gates=...,KubeadmBootstrapFormatIgnition=true,..."}]'
```

The image must also be registered in the **same OTC project the CAPI controller
authenticates to** (private IMS images are project-scoped) — the terraform in
`hack/terraform/bootstrap` handles this via its `capi_project` aliased
provider.

## Why a custom image?

Without it, every node boot runs `apt-get install containerd kubeadm kubectl`
from `pkgs.k8s.io`. That requires outbound internet egress (NAT or per-machine
EIP) and adds 3–5 minutes to first boot.

With this image, kubelet/kubeadm/kubectl are present at boot via systemd-sysext,
and Flatcar already includes containerd. No package installs, no `apt-get`.

## Refreshing

To bump Kubernetes:

```sh
K8S_VERSION=1.36.2 ./build.sh
# then re-apply, listing every version that should stay registered —
# omitting an existing one from the list destroys its IMS image
cd ../terraform/bootstrap
terraform apply -var "obs_bucket=capi-otc-flatcar" -var 'flatcar_k8s_versions=["1.34.9", "1.35.6", "1.36.2"]'
```

Each version registers independently — a version stays a no-op until its
qcow2 has actually been built locally (`fileexists()` gate), so listing a
future version ahead of building it is harmless.

## How the bake works

`build.sh`:

1. Downloads `flatcar_production_openstack_image.img.bz2` for the pinned
   channel/version, decompresses it.
2. Downloads `kubernetes-v${K8S_VERSION}-x86-64.raw` from `flatcar/sysext-bakery`.
3. Spawns a `debian:stable-slim` container with libguestfs, mounts the qcow2's
   root partition (`/dev/sda9`), writes the `.raw` to `/etc/extensions/kubernetes.raw`.
4. Outputs `flatcar-otc-k8s-${K8S_VERSION}.qcow2` here.

systemd-sysext is enabled by default on recent Flatcar releases — dropping the
`.raw` into `/etc/extensions/` is enough; no service-enable step needed.

## Troubleshooting

- **libguestfs in Docker hangs on Apple Silicon**: the appliance VM runs under
  TCG (no nested KVM) and is slow but should complete in a few minutes. If it
  fails outright, try a Linux host or a local Linux VM.
- **`bunzip2: not found` on macOS**: `brew install bzip2` and ensure
  `/opt/homebrew/bin` is on PATH (or use `/opt/homebrew/opt/bzip2/bin/bunzip2`).
- **Sysext 404 / name mismatch**: sysext-bakery now ships one release per
  version, tagged `kubernetes-v<ver>` (e.g. `kubernetes-v1.34.9`); the old
  rolling `latest` release no longer carries per-version assets, so
  `/releases/latest/download/` 404s. `build.sh` defaults `SYSEXT_RELEASE` to
  `kubernetes-v${K8S_VERSION}`. If a patch is renamed/removed, browse
  https://github.com/flatcar/sysext-bakery/releases and override
  `SYSEXT_RELEASE` (the tag) plus `K8S_VERSION` (the artifact version).
