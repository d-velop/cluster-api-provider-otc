#!/usr/bin/env bash
# Bake a Flatcar OpenStack qcow2 with the Kubernetes systemd-sysext baked in.
#
# Output: hack/flatcar-image/flatcar-otc-k8s-${K8S_VERSION}.qcow2
#
# Pinned versions are env-overridable. Defaults below.
#
# Prerequisites:
#   - docker (used to run libguestfs in a Linux container so this works on macOS)
#   - curl, bunzip2 on the host
#
# How it works:
#   1. Download the upstream Flatcar OpenStack qcow2 (compressed, then decompress).
#   2. Download the matching Kubernetes sysext .raw from flatcar/sysext-bakery.
#   3. Run libguestfs in a Linux container (debian:stable-slim) and write the .raw
#      into /etc/extensions/kubernetes.raw on the qcow2's ROOT partition.
#   4. Move the result up to hack/flatcar-image/.
#
# systemd-sysext is enabled by default on Flatcar, so dropping the .raw file
# is enough — no service-enable step needed.

set -euo pipefail

FLATCAR_CHANNEL="${FLATCAR_CHANNEL:-stable}"
FLATCAR_VERSION="${FLATCAR_VERSION:-4593.2.4}"
K8S_VERSION="${K8S_VERSION:-1.34.9}"
# sysext-bakery publishes one release per version, tagged "kubernetes-v<ver>"
# (the old single rolling "latest" release no longer carries per-version assets,
# so /releases/latest/download/ 404s). Default to the matching per-version tag.
SYSEXT_RELEASE="${SYSEXT_RELEASE:-kubernetes-v${K8S_VERSION}}"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
WORK_DIR="${SCRIPT_DIR}/.work"
OUT_NAME="flatcar-otc-k8s-${K8S_VERSION}.qcow2"
OUT_PATH="${SCRIPT_DIR}/${OUT_NAME}"

mkdir -p "${WORK_DIR}"
cd "${WORK_DIR}"

QCOW_BASE="flatcar_production_openstack_image-${FLATCAR_CHANNEL}-${FLATCAR_VERSION}.img"
if [ ! -f "${QCOW_BASE}" ]; then
    echo ">> Downloading Flatcar ${FLATCAR_CHANNEL} ${FLATCAR_VERSION} OpenStack image..."
    curl -fSL \
        "https://${FLATCAR_CHANNEL}.release.flatcar-linux.net/amd64-usr/${FLATCAR_VERSION}/flatcar_production_openstack_image.img.bz2" \
        -o "${QCOW_BASE}.bz2"
    bunzip2 -f "${QCOW_BASE}.bz2"
fi

SYSEXT_NAME="kubernetes-v${K8S_VERSION}-x86-64.raw"
if [ ! -f "${SYSEXT_NAME}" ]; then
    if [ "${SYSEXT_RELEASE}" = "latest" ]; then
        URL="https://github.com/flatcar/sysext-bakery/releases/latest/download/${SYSEXT_NAME}"
    else
        URL="https://github.com/flatcar/sysext-bakery/releases/download/${SYSEXT_RELEASE}/${SYSEXT_NAME}"
    fi
    echo ">> Downloading ${SYSEXT_NAME} from sysext-bakery (${SYSEXT_RELEASE})..."
    curl -fSL "${URL}" -o "${SYSEXT_NAME}"
fi

echo ">> Copying base qcow2 to ${OUT_NAME}..."
cp "${QCOW_BASE}" "${OUT_NAME}"

echo ">> Injecting sysext via libguestfs (in container)..."
# Flatcar's writable ROOT partition holding /etc is /dev/sda9.
# libguestfs needs a kernel to spawn its appliance VM; debian:stable-slim
# doesn't ship one, so we install linux-image-amd64. LIBGUESTFS_BACKEND=direct
# skips libvirt and uses qemu directly.
docker run --rm \
    --platform=linux/amd64 \
    -v "${PWD}:/work" -w /work \
    debian:stable-slim \
    bash -ec '
        export DEBIAN_FRONTEND=noninteractive
        apt-get update -qq
        apt-get install -y -qq --no-install-recommends libguestfs-tools linux-image-amd64 >/dev/null
        export LIBGUESTFS_BACKEND=direct
        guestfish --rw -a '"${OUT_NAME}"' <<EOF
run
mount /dev/sda9 /
mkdir-p /etc/extensions
upload '"${SYSEXT_NAME}"' /etc/extensions/kubernetes.raw
EOF
    '

mv "${OUT_NAME}" "${OUT_PATH}"
echo ">> Done: ${OUT_PATH}"
echo ""
echo "Next: cd ../terraform/bootstrap && export OS_ACCESS_KEY=... OS_SECRET_KEY=... && \\"
echo "      terraform apply -var \"obs_bucket=<your-bucket>\" -var 'flatcar_k8s_versions=[\"<version>\"]' ..."
echo "      (creates the bucket, uploads this qcow2, and registers the IMS image — see that project's README)"
