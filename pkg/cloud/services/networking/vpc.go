/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package networking

import (
	"fmt"
	"time"

	"k8s.io/klog/v2"

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/common/tags"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v1/vpcs"
)

// isVPCHasSubnetsError returns true when OTC returned VPC.0104 "Router contains subnets".
// This is transient during async subnet propagation after subnet delete.
func isVPCHasSubnetsError(err error) bool {
	return isOTCErrorCode(err, "VPC.0104")
}

// defaultVPCCIDR is the VPC CIDR used when the spec does not declare one.
const defaultVPCCIDR = "192.168.0.0/16"

// GetVPCCIDR returns the cluster VPC's CIDR: from the spec when declared
// there, from the OTC API when the operator brought their own VPC by ID, and
// the default otherwise.
func GetVPCCIDR(clusterScope *scope.ClusterScope, vpcID string) (string, error) {
	if c := clusterScope.OTCCluster.Spec.Network.VPC.CIDR; c != "" {
		return c, nil
	}
	if clusterScope.OTCCluster.Spec.Network.VPC.ID == "" {
		return defaultVPCCIDR, nil
	}
	vpc, err := vpcs.Get(clusterScope.OTCClient.NetworkV1, vpcID).Extract()
	if err != nil {
		return "", fmt.Errorf("failed to get VPC %s: %w", vpcID, err)
	}
	return vpc.CIDR, nil
}

// ReconcileVPC ensures VPC exists
func ReconcileVPC(clusterScope *scope.ClusterScope) (string, error) {
	if clusterScope.OTCClient == nil {
		return "", fmt.Errorf("OTC client not initialized")
	}

	spec := clusterScope.OTCCluster.Spec.Network.VPC

	// Use existing VPC if ID provided
	if spec.ID != "" {
		return spec.ID, nil
	}

	// Determine the name to use (either user-provided or cluster-derived)
	derivedName := spec.Name == ""
	name := spec.Name
	if derivedName {
		name = fmt.Sprintf("%s-vpc", clusterScope.Cluster.Name)
	}

	// Look up an existing VPC by name to support recovery when status was lost.
	existingID, err := findVPCByName(clusterScope, name)
	if err != nil {
		return "", fmt.Errorf("failed to look up VPC by name: %w", err)
	}
	if existingID != "" {
		// Derived names are only cluster-qualified, so a same-name VPC may
		// belong to another cluster (same name, different namespace) or to the
		// user. Adopt it only when it carries this cluster's ownership tag;
		// otherwise fail loud — silently adopting would tear down someone
		// else's infrastructure at delete time. An explicit spec.name is
		// user intent to adopt (BYO); the delete path's tag guard still
		// protects that VPC from deletion.
		if derivedName {
			owned, err := vpcOwnedByCluster(clusterScope, existingID)
			if err != nil {
				return "", err
			}
			if !owned {
				return "", fmt.Errorf(
					"VPC %s named %q exists but does not carry this cluster's ownership tag %s=%s; "+
						"refusing to adopt it — set spec.network.vpc.id (or .name) to bring your own VPC, "+
						"or rename the cluster to avoid the collision",
					existingID, name, ownedTagKey, clusterOwnedTagValue(clusterScope))
			}
		}
		return existingID, nil
	}

	cidr := spec.CIDR
	if cidr == "" {
		cidr = defaultVPCCIDR
	}

	createOpts := vpcs.CreateOpts{
		Name: name,
		CIDR: cidr,
	}

	vpc, err := vpcs.Create(clusterScope.OTCClient.NetworkV1, createOpts).Extract()
	if err != nil {
		return "", fmt.Errorf("failed to create VPC: %w", err)
	}

	// Mark ownership: DeleteVPC only removes tagged VPCs, so an adopted
	// pre-existing user VPC can never be destroyed at teardown. Best-effort —
	// an untagged VPC degrades to leak-at-teardown (logged), never to a wrong
	// delete.
	if err := tagVPCAsOwned(clusterScope, vpc.ID); err != nil {
		klog.ErrorS(err, "Failed to tag VPC as owned; it will NOT be deleted at cluster teardown",
			"vpc", vpc.ID, "tag", ownedTagKey+"="+clusterOwnedTagValue(clusterScope))
	}

	return vpc.ID, nil
}

// tagVPCAsOwned attaches the ownership tag. Tags use the v2.0 API via the
// Neutron client — same pattern as terraform-provider-opentelekomcloud's
// vpc_v1 resource (NetworkingV2Client + serviceType "vpcs").
func tagVPCAsOwned(clusterScope *scope.ClusterScope, vpcID string) error {
	return tags.Create(clusterScope.OTCClient.Network, "vpcs", vpcID, []tags.ResourceTag{
		{Key: ownedTagKey, Value: clusterOwnedTagValue(clusterScope)},
	}).ExtractErr()
}

// vpcOwnedByCluster reports whether the VPC carries this cluster's ownership
// tag. A 404 (VPC gone) reports (false, nil).
func vpcOwnedByCluster(clusterScope *scope.ClusterScope, vpcID string) (bool, error) {
	got, err := tags.Get(clusterScope.OTCClient.Network, "vpcs", vpcID).Extract()
	if err != nil {
		if isNotFoundOTCError(err) {
			return false, nil
		}
		return false, fmt.Errorf("failed to read VPC %s tags: %w", vpcID, err)
	}
	for _, t := range got {
		if t.Key == ownedTagKey && t.Value == clusterOwnedTagValue(clusterScope) {
			return true, nil
		}
	}
	return false, nil
}

// findVPCByName returns the VPC ID matching the given name, or "" if none exists.
func findVPCByName(clusterScope *scope.ClusterScope, name string) (string, error) {
	list, err := vpcs.List(clusterScope.OTCClient.NetworkV1, vpcs.ListOpts{Name: name})
	if err != nil {
		return "", err
	}
	for _, v := range list {
		if v.Name == name {
			return v.ID, nil
		}
	}
	return "", nil
}

// DeleteVPC deletes the VPC — but only when it carries this cluster's
// ownership tag (set at create time). An adopted pre-existing user VPC, a
// legacy VPC from before tagging, or another cluster's VPC is left in place
// (logged): leaking is recoverable, destroying a user's VPC is not.
// Retries briefly on VPC.0104 ("Router contains subnets") to outlast OTC's
// async propagation window after a preceding subnet delete.
func DeleteVPC(clusterScope *scope.ClusterScope, vpcID string) error {
	if clusterScope.OTCClient == nil {
		return fmt.Errorf("OTC client not initialized")
	}

	if vpcID == "" {
		return nil
	}

	owned, err := vpcOwnedByCluster(clusterScope, vpcID)
	if err != nil {
		return err
	}
	if !owned {
		klog.InfoS("VPC is not tagged as owned by this cluster; leaving it in place",
			"vpc", vpcID, "expectedTag", ownedTagKey+"="+clusterOwnedTagValue(clusterScope))
		return nil
	}

	const maxAttempts = 6
	for range maxAttempts {
		err = vpcs.Delete(clusterScope.OTCClient.NetworkV1, vpcID).ExtractErr()
		if err == nil || isNotFoundOTCError(err) {
			return nil
		}
		if !isVPCHasSubnetsError(err) {
			break
		}
		time.Sleep(2 * time.Second)
	}
	return fmt.Errorf("failed to delete VPC: %w", err)
}
