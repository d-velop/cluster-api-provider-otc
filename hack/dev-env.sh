#!/usr/bin/env sh
# Dev defaults for rendering the clusterctl flavor templates (templates/ is
# the single source of truth; the former config/samples/cluster-template*
# copies are gone). Source this, then e.g.:
#
#   clusterctl generate cluster my-test --from templates/cluster-template.yaml \
#     --kubernetes-version v1.34.9 --worker-machine-count 1 | kubectl apply -f -
#
# The flatcar/topology flavors take OTC_FLATCAR_IMAGE_NAME / ClusterClass
# variables instead of OTC_IMAGE_ID — see each template's header.
export OTC_REGION=eu-de
export OTC_CONTROL_PLANE_MACHINE_FLAVOR=c3.large.2
export OTC_NODE_MACHINE_FLAVOR=c3.large.2
export OTC_AVAILABILITY_ZONE=eu-de-01
export OTC_IMAGE_ID=5e65b2e7-1237-4866-b1c1-5cbd5702ab57  # Standard_Ubuntu_22.04_latest in eu-de
export OTC_FLATCAR_IMAGE_NAME=capi-flatcar-k8s-1.34.9      # must match --kubernetes-version
