# Flatcar Linux Node Image — Design

## Goal

Boot CAPI workload-cluster nodes from a Flatcar Linux image with kubelet, kubeadm, kubectl, and containerd already present, so first-boot bootstrap does not need to install anything from `pkgs.k8s.io` over the internet.

End state: a fresh worker comes up in ~30 seconds, joins the cluster via `kubeadm join`, and never runs `apt-get`. Cluster bootstrap no longer depends on outbound internet egress for OS package installs (container image pulls still need egress, out of scope).

## Non-goals

- Eliminating *all* egress. Container images for Cilium and core k8s components still pull from public registries on first boot.
- Multi-version k8s in one image. One image per k8s version.
- CI-driven image publishing. Manual local bake is acceptable for this dev project.
- Replacing the existing Ubuntu sample. Both manifests coexist; Flatcar is opt-in.
- Production hardening (SELinux profiles, custom kernel params, audit). Stock Flatcar settings.

## Approach

**Custom Flatcar OpenStack image with the official Kubernetes sysext baked in, uploaded to OTC IMS once, referenced by image UUID in manifests.**

Why this over the alternatives:

- vs. fetching the sysext at first boot: avoids ~50 MB GitHub download per worker, which keeps the egress dependency we're trying to remove.
- vs. full kubernetes-sigs/image-builder pipeline: image-builder is the right answer for production but adds Packer + a builder VM and a multi-step CI flow. We can swap to it later without changing the provider code.

Sysext (systemd-sysext) is Flatcar's canonical way to ship k8s binaries: a verified squashfs at `/etc/extensions/<name>.raw` that the OS auto-merges read-only into `/usr/` at boot. The Flatcar project publishes pre-built kubernetes sysext images at `flatcar/sysext-bakery` releases.

## Architecture

### Build flow (one-shot, manual)

```text
flatcar OpenStack qcow2 (upstream)
        +
kubernetes-vX.Y.Z sysext (upstream)
        ↓ guestfish: copy sysext into /etc/extensions/, add enable symlink
flatcar-otc-k8s-vX.Y.Z.qcow2  (local file)
        ↓ obs cp
OBS bucket
        ↓ ims_image_v2 (terraform)
OTC IMS image UUID
```

### Boot flow (per-machine)

```text
ECS boots from baked image
  ↓
systemd-sysext merges /etc/extensions/kubernetes-vX.Y.Z.raw → /usr/bin/{kubelet,kubeadm,kubectl}
  ↓
ignition reads user_data via OpenStack metadata service (169.254.169.254)
  ↓
CABPK-generated ignition config writes kubeadm config files, enables containerd, runs kubeadm init/join
  ↓
node Ready
```

## Components

### `hack/flatcar-image/` — bake scripts (new)

`build.sh`:

- Downloads `flatcar_production_openstack_image.img.bz2` from `stable.release.flatcar-linux.net` for a pinned version (env var `FLATCAR_VERSION`, default e.g. `4081.2.0`).
- Downloads `kubernetes-v${K8S_VERSION}-x86-64.raw` from `flatcar/sysext-bakery` releases (default `1.33.0`).
- Uses `guestfish` to mount the qcow2, copies the sysext into `/etc/extensions/kubernetes.raw`, creates `/etc/extensions/kubernetes.raw.conf` (or the systemd-sysext enable convention), unmounts.
- Output: `flatcar-otc-k8s-${K8S_VERSION}.qcow2` in the working directory.

`README.md`: documents prerequisites (`guestfish`, `bunzip2`, `curl`) and the OBS upload step (manual `obsutil cp` or `aws s3 cp` with the OTC OBS endpoint — chosen at implementation time, not load-bearing).

The scripts target macOS dev hosts (the user's environment). If `guestfish` is awkward on macOS, fall back to `qemu-nbd` + loopback mount inside a small Linux container (`docker run --privileged …`). Decision made at implementation time once we test on the actual host.

### `hack/terraform/flatcar-image/` — IMS registration (new)

Mirrors `hack/terraform/dev-credentials/` layout:

- `main.tf` — provider block reusing `OS_ACCESS_KEY` / `OS_SECRET_KEY` from `login.sh`.
- `image.tf` — `opentelekomcloud_ims_image_v2` resource with `image_url = "<obs-bucket>:<key>"`, `os_version = "Other Linux(64 bit)"` (or the matching Flatcar entry from the OTC catalog), `min_disk = 10`.
- `outputs.tf` — image UUID.
- `login.sh` — symlinked or duplicated from dev-credentials.

The image is registered separately from the bake so the same qcow2 can be re-uploaded without re-baking.

### `Makefile` targets (new)

```makefile
flatcar-image-build:
	cd hack/flatcar-image && ./build.sh

flatcar-image-upload:
	cd hack/flatcar-image && ./upload.sh

refresh-flatcar-image: flatcar-image-build flatcar-image-upload
```

Pattern matches the existing `refresh-cilium` target. Not run as part of `make build`.

### `config/samples/test-cp-cluster-flatcar.yaml` (new)

Same cluster shape as `test-cp-cluster.yaml` with three differences:

1. Both `OTCMachineTemplate` resources reference the new Flatcar IMS UUID (placeholder; user fills in after first bake).
2. `KubeadmControlPlane.spec.kubeadmConfigSpec.format: ignition` and `KubeadmConfigTemplate.spec.template.spec.format: ignition`.
3. `preKubeadmCommands` shrink to the kernel/sysctl prep that's *not* covered by Flatcar defaults:

   ```yaml
   preKubeadmCommands:
     - modprobe br_netfilter overlay
     - sysctl -w net.ipv4.ip_forward=1
     - sysctl -w net.bridge.bridge-nf-call-iptables=1
     - systemctl enable --now containerd
   ```

   (No `swapoff`: Flatcar has no swap. No package installs.)

The existing Ubuntu `test-cp-cluster.yaml` stays untouched as the working-known-good fallback.

### Provider code changes

**None.**

`OTCMachine` already passes bootstrap data through to ECS `user_data` as opaque base64. Flatcar's first-boot Ignition reader looks at the OpenStack metadata service (`169.254.169.254/openstack/latest/user_data`), and OTC's metadata service is OpenStack-compatible. Verified during smoke test.

If the smoke test reveals OTC's metadata service serves user_data via a non-standard path or only via config drive, this becomes a real code change: enable config-drive in `cloudservers.Create`, or set a per-platform Ignition fetcher. Tracked as a verification step, not designed in upfront because we don't know yet.

## Verification

1. `make flatcar-image-build` produces `flatcar-otc-k8s-1.33.0.qcow2`.
2. `make flatcar-image-upload` puts it in OBS and `terraform apply` in `hack/terraform/flatcar-image/` registers it; output is the IMS UUID.
3. Edit `test-cp-cluster-flatcar.yaml` to use that UUID.
4. `kubectl apply -f config/samples/test-cp-cluster-flatcar.yaml`.
5. CP and worker reach `Ready`. SSH to FIP, confirm via `journalctl -b`:
   - No `apt-get` lines.
   - `systemd-sysext status` shows `kubernetes` merged.
   - `kubeadm version` returns 1.33.0.
6. **Egress test:** with the worker's egress path (per-machine FIP) blocked at the SG level for outbound port 80/443 to `pkgs.k8s.io`, the cluster still bootstraps. (Container images may still need pulling from registries — that path stays open.)

**Done when:** step 6 passes. Confirms we've actually removed the apt-get egress dependency, not just sidestepped it on a happy-path test.

## Assumptions locked in

- **Channel:** Flatcar **Stable**, pinned at bake time. Auto-update enabled inside the running OS (Flatcar's default), but we don't track upstream channel drift in our manifests.
- **K8s version:** `1.33.0` for the first image, matching `test-cp-cluster.yaml`.
- **Bake host:** the user's mac. `guestfish` via Homebrew, with Linux-container fallback if mounting hits macOS limits.
- **Upload path:** OBS bucket + `opentelekomcloud_ims_image_v2`. Same auth as `hack/terraform/dev-credentials/`.
- **Per-machine FIP** stays the egress mechanism for the smoke test (since the shared NAT gateway is still blocked behind OTC support). Image change is orthogonal to the egress milestone.

## Open questions / risks

- **Metadata service compatibility.** OTC ECS may or may not expose user_data at the OpenStack metadata path Flatcar Ignition expects. If not, we enable config-drive on instance create. Verified at step 5; mitigation is a small `cloudservers.Create` flag (not a redesign).
- **OS_VERSION value for IMS.** The `opentelekomcloud_ims_image_v2` resource needs an `os_version` string from OTC's catalog. Flatcar isn't in the standard list; we'll use `"Other Linux(64 bit)"` and confirm OTC accepts it. If it doesn't, fallback is registering via the OTC console once and importing into Terraform state.
- **Sysext + Flatcar Stable version drift.** Sysext-bakery releases lag k8s upstream by a few weeks. We pin both versions; bumps are explicit Makefile runs.

## Out of scope

- Auto-publishing the image as part of CI.
- `kubernetes-sigs/image-builder` pipeline (future milestone if we ever ship beyond dev/test).
- Multi-version-k8s images.
- Replacing the Ubuntu sample.
- Production-grade hardening (SELinux profiles, custom kernel cmdline, audit policy).
- HA control plane via ELB (separate milestone, unrelated to image format).
