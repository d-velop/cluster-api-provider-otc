#!/usr/bin/env bash
# Upload the baked Flatcar qcow2 to an OTC OBS bucket so Terraform can
# register it as an IMS image.
#
# Prerequisites:
#   - aws CLI on PATH (or override CLI to use obsutil/mc)
#   - OS_ACCESS_KEY and OS_SECRET_KEY exported directly (a permanent AK/SK —
#     see ../terraform/bootstrap's README; this script is a manual fallback,
#     the normal path is `terraform apply` in that project, which handles
#     the upload itself)
#   - OBS_BUCKET env var set; bucket must exist in the same region as your dev project
#
# OTC OBS is S3-compatible. We use aws CLI with a custom --endpoint-url.

set -euo pipefail

K8S_VERSION="${K8S_VERSION:-1.34.9}"
OBS_REGION="${OBS_REGION:-eu-de}"
OBS_ENDPOINT="${OBS_ENDPOINT:-https://obs.${OBS_REGION}.otc.t-systems.com}"

if [ -z "${OBS_BUCKET:-}" ]; then
    echo "ERROR: OBS_BUCKET not set. Export the bucket name (e.g. capi-otc-flatcar)." >&2
    exit 1
fi

if [ -z "${OS_ACCESS_KEY:-}" ] || [ -z "${OS_SECRET_KEY:-}" ]; then
    echo "ERROR: OS_ACCESS_KEY/OS_SECRET_KEY not set. Export a permanent AK/SK directly." >&2
    exit 1
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SRC="${SCRIPT_DIR}/flatcar-otc-k8s-${K8S_VERSION}.qcow2"
DST_KEY="flatcar-otc-k8s-${K8S_VERSION}.qcow2"

if [ ! -f "${SRC}" ]; then
    echo "ERROR: ${SRC} not found. Run ./build.sh first." >&2
    exit 1
fi

export AWS_ACCESS_KEY_ID="${OS_ACCESS_KEY}"
export AWS_SECRET_ACCESS_KEY="${OS_SECRET_KEY}"

echo ">> Uploading ${SRC} to obs://${OBS_BUCKET}/${DST_KEY}..."
aws --endpoint-url "${OBS_ENDPOINT}" \
    s3 cp "${SRC}" "s3://${OBS_BUCKET}/${DST_KEY}"

echo ">> Done."
echo ""
echo "Next: in hack/terraform/bootstrap/, set obs_bucket=${OBS_BUCKET} and include ${K8S_VERSION} in flatcar_k8s_versions, then run terraform apply"
