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
	"encoding/binary"
	"fmt"
	"net"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v1/subnets"
)

// OTC's internal DNS resolvers, preconfigured for every region (the addresses
// are region-independent per OTC docs). Exported so out-of-tree tooling
// (hack/vpc-create) stays in sync with the provider's subnet defaults.
const (
	DefaultPrimaryDNS   = "100.125.4.25"
	DefaultSecondaryDNS = "100.125.129.199"
)

// ReconcileSubnets ensures subnets exist for the cluster
func ReconcileSubnets(clusterScope *scope.ClusterScope, vpcID string) ([]infrav1.SubnetSpec, error) {
	if clusterScope.OTCClient == nil {
		return nil, fmt.Errorf("OTC client not initialized")
	}

	subnetSpecs := clusterScope.OTCCluster.Spec.Network.Subnets
	if len(subnetSpecs) == 0 {
		// Create default subnet if none specified
		subnetSpecs = []infrav1.SubnetSpec{
			{
				Name: fmt.Sprintf("%s-subnet", clusterScope.Cluster.Name),
				CIDR: "192.168.1.0/24",
			},
		}
	}

	reconciledSubnets := make([]infrav1.SubnetSpec, 0, len(subnetSpecs))

	for _, subnetSpec := range subnetSpecs {
		subnet, err := reconcileSubnet(clusterScope, vpcID, subnetSpec)
		if err != nil {
			return nil, fmt.Errorf("failed to reconcile subnet %s: %w", subnetSpec.Name, err)
		}
		reconciledSubnets = append(reconciledSubnets, subnet)
	}

	return reconciledSubnets, nil
}

// reconcileSubnet ensures a single subnet exists
func reconcileSubnet(
	clusterScope *scope.ClusterScope, vpcID string, spec infrav1.SubnetSpec,
) (infrav1.SubnetSpec, error) {
	// Use existing subnet if ID provided
	if spec.ID != "" {
		return spec, nil
	}

	// Lookup by name if provided (handles recovery when status was lost)
	if spec.Name != "" {
		existingID, err := findSubnetByName(clusterScope, spec.Name, vpcID)
		if err != nil {
			return spec, err
		}
		if existingID != "" {
			spec.ID = existingID
			return spec, nil
		}
	}

	gateway, err := deriveGatewayIP(spec.CIDR)
	if err != nil {
		return spec, fmt.Errorf("invalid CIDR %q: %w", spec.CIDR, err)
	}

	// OTC internal DNS (same addresses in all regions per OTC docs) — without
	// resolvers the subnet has no DNS and apt-get / pkgs.k8s.io fetches fail
	// during cloud-init. Overridable per subnet via spec.dns.
	primaryDNS, secondaryDNS := DefaultPrimaryDNS, DefaultSecondaryDNS
	if len(spec.DNS) > 0 {
		primaryDNS = spec.DNS[0]
		secondaryDNS = ""
		if len(spec.DNS) > 1 {
			secondaryDNS = spec.DNS[1]
		}
	}

	createOpts := subnets.CreateOpts{
		Name:             spec.Name,
		CIDR:             spec.CIDR,
		GatewayIP:        gateway,
		VpcID:            vpcID,
		AvailabilityZone: spec.AvailabilityZone,
		PrimaryDNS:       primaryDNS,
		SecondaryDNS:     secondaryDNS,
	}

	subnet, err := subnets.Create(clusterScope.OTCClient.NetworkV1, createOpts).Extract()
	if err != nil {
		return spec, fmt.Errorf("failed to create subnet: %w", err)
	}

	spec.ID = subnet.ID
	return spec, nil
}

// getSubnet returns the full subnet struct for the given VPC subnet ID.
func getSubnet(client *cloud.Client, vpcID, subnetID string) (*subnets.Subnet, error) {
	if client == nil {
		return nil, fmt.Errorf("OTC client not initialized")
	}
	if subnetID == "" {
		return nil, fmt.Errorf("subnetID required")
	}
	list, err := subnets.List(client.NetworkV1, subnets.ListOpts{ID: subnetID, VpcID: vpcID})
	if err != nil {
		return nil, fmt.Errorf("failed to list subnets: %w", err)
	}
	for i := range list {
		if list[i].ID == subnetID {
			return &list[i], nil
		}
	}
	return nil, nil
}

// GetSubnetStatus returns OTC's status for a subnet ("ACTIVE", "UNKNOWN",
// "ERROR", etc.). Used by the NAT reconcile to avoid creating a gateway
// against a subnet that hasn't finished provisioning yet — OTC sometimes
// accepts the request and silently leaves the gateway in PENDING_CREATE.
// Contract: a missing subnet returns ("", nil), NOT an error — the NAT
// pre-flight deliberately treats not-found-yet as not-ready and requeues
// (the subnet was just created and OTC's list can lag). The sibling
// GetSubnetNetworkID/GetSubnetNeutronIDs treat not-found as an error because
// their callers require an existing subnet.
func GetSubnetStatus(client *cloud.Client, vpcID, subnetID string) (string, error) {
	s, err := getSubnet(client, vpcID, subnetID)
	if err != nil {
		return "", err
	}
	if s == nil {
		return "", nil
	}
	return s.Status, nil
}

// GetSubnetNetworkID returns the Neutron network ID (neutron_network_id) for
// the given VPC subnet ID. This is the value OTC's NAT gateway API requires
// for InternalNetworkID — it differs from the VPC subnet ID.
func GetSubnetNetworkID(client *cloud.Client, vpcID, subnetID string) (string, error) {
	s, err := getSubnet(client, vpcID, subnetID)
	if err != nil {
		return "", err
	}
	if s == nil {
		return "", fmt.Errorf("subnet %s not found in VPC %s", subnetID, vpcID)
	}
	if s.NetworkID == "" {
		return "", fmt.Errorf("subnet %s has empty neutron_network_id", subnetID)
	}
	return s.NetworkID, nil
}

// GetSubnetNeutronIDs returns the OTC subnet's neutron_network_id and
// neutron_subnet_id (the IPv4 subnet), resolved from the VPC subnet id. The
// dedicated ELB needs these (elb_virsubnet_ids / vip_subnet_cidr_id), not the
// VPC subnet id — same OTC id distinction that the NAT gateway requires.
func GetSubnetNeutronIDs(
	client *cloud.Client, vpcID, subnetID string,
) (neutronNetworkID, neutronSubnetID string, err error) {
	s, err := getSubnet(client, vpcID, subnetID)
	if err != nil {
		return "", "", err
	}
	if s == nil {
		return "", "", fmt.Errorf("subnet %s not found in VPC %s", subnetID, vpcID)
	}
	if s.NetworkID == "" || s.SubnetID == "" {
		return "", "", fmt.Errorf("subnet %s missing neutron ids (network=%q subnet=%q)", subnetID, s.NetworkID, s.SubnetID)
	}
	return s.NetworkID, s.SubnetID, nil
}

// findSubnetByName searches for a subnet by name within a VPC
func findSubnetByName(clusterScope *scope.ClusterScope, name string, vpcID string) (string, error) {
	list, err := subnets.List(clusterScope.OTCClient.NetworkV1, subnets.ListOpts{Name: name, VpcID: vpcID})
	if err != nil {
		return "", fmt.Errorf("failed to list subnets: %w", err)
	}
	for _, s := range list {
		if s.Name == name && s.VpcID == vpcID {
			return s.ID, nil
		}
	}
	return "", nil
}

// IsSubnetInUseByNATError returns true when OTC rejected a subnet delete
// because a NAT gateway is still attached to it (VPC.0217). Treat as a hard
// orphan signal — log and continue rather than blocking the cluster finalizer
// indefinitely. Cleanup of the gateway is the operator's task (OTC console
// or support ticket if it's stuck in PENDING_CREATE).
func IsSubnetInUseByNATError(err error) bool {
	return isOTCErrorCode(err, "VPC.0217")
}

// isSubnetDetachedError returns true when OTC returned VPC.0207, meaning the
// subnet is no longer attached to the VPC — for delete purposes this is equivalent
// to "already gone".
func isSubnetDetachedError(err error) bool {
	return isOTCErrorCode(err, "VPC.0207")
}

// IsSubnetUsedByRoutesError returns true when OTC rejected a subnet delete
// because routes still reference it (VPC.0210). Transient right after a NAT
// gateway delete — OTC removes the gateway's routes asynchronously.
func IsSubnetUsedByRoutesError(err error) bool {
	return isOTCErrorCode(err, "VPC.0210")
}

// DeleteSubnet deletes a subnet
func DeleteSubnet(clusterScope *scope.ClusterScope, vpcID, subnetID string) error {
	if clusterScope.OTCClient == nil {
		return fmt.Errorf("OTC client not initialized")
	}

	if subnetID == "" {
		return nil
	}

	err := subnets.Delete(clusterScope.OTCClient.NetworkV1, vpcID, subnetID).ExtractErr()
	if isNotFoundOTCError(err) || isSubnetDetachedError(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to delete subnet: %w", err)
	}
	return nil
}

// ReconcileNATGatewaySubnet creates or recovers the dedicated /28 subnet used
// as the NAT gateway's InternalNetworkID. A separate subnet avoids OTC's
// "NetworkHasNatGateway" ghost state that persists on the worker subnet after
// a PENDING_CREATE gateway is never properly deleted (OTC platform bug).
//
// The CIDR is the last /28 of the VPC CIDR — inside the VPC by construction
// (a hardcoded value breaks custom-CIDR VPCs with an OTC 400 on every
// reconcile), and far from the low ranges operators typically allocate their
// subnets in. Existing clusters are unaffected: their NAT subnet is adopted
// by name, and the CIDR is only used at create time.
func ReconcileNATGatewaySubnet(clusterScope *scope.ClusterScope, vpcID string) (infrav1.SubnetSpec, error) {
	vpcCIDR, err := GetVPCCIDR(clusterScope, vpcID)
	if err != nil {
		return infrav1.SubnetSpec{}, fmt.Errorf("failed to resolve VPC CIDR for NAT gateway subnet: %w", err)
	}
	cidr, err := natGatewaySubnetCIDR(vpcCIDR)
	if err != nil {
		return infrav1.SubnetSpec{}, fmt.Errorf("failed to derive NAT gateway subnet CIDR from VPC CIDR %q: %w", vpcCIDR, err)
	}
	spec := infrav1.SubnetSpec{
		Name: fmt.Sprintf("%s-nat-gw", clusterScope.Cluster.Name),
		CIDR: cidr,
	}
	return reconcileSubnet(clusterScope, vpcID, spec)
}

// natGatewaySubnetCIDR returns the last /28 of the given VPC CIDR.
func natGatewaySubnetCIDR(vpcCIDR string) (string, error) {
	_, ipNet, err := net.ParseCIDR(vpcCIDR)
	if err != nil {
		return "", err
	}
	ip := ipNet.IP.To4()
	if ip == nil {
		return "", fmt.Errorf("IPv4 CIDR required, got %q", vpcCIDR)
	}
	ones, bits := ipNet.Mask.Size()
	if ones > 28 {
		return "", fmt.Errorf("VPC CIDR %q is too small to hold a /28 NAT gateway subnet", vpcCIDR)
	}
	base := binary.BigEndian.Uint32(ip)
	last := base + (uint32(1) << (bits - ones)) - 16
	out := make(net.IP, net.IPv4len)
	binary.BigEndian.PutUint32(out, last)
	return fmt.Sprintf("%s/28", out), nil
}

// DeleteNATGatewaySubnet removes the dedicated NAT gateway subnet. 404-tolerant.
func DeleteNATGatewaySubnet(clusterScope *scope.ClusterScope, vpcID, subnetID string) error {
	return DeleteSubnet(clusterScope, vpcID, subnetID)
}

// deriveGatewayIP returns the first usable host IP in the given CIDR
// (network address + 1), as used by default for OTC VPC subnets.
func deriveGatewayIP(cidr string) (string, error) {
	_, ipNet, err := net.ParseCIDR(cidr)
	if err != nil {
		return "", err
	}
	ip := ipNet.IP.To4()
	if ip == nil {
		return "", fmt.Errorf("IPv4 CIDR required, got %q", cidr)
	}
	gw := make(net.IP, len(ip))
	copy(gw, ip)
	gw[3]++
	return gw.String(), nil
}
