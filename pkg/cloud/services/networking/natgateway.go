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
	"strings"

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v2/extensions/natgateways"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v2/extensions/snatrules"
)

// natGatewaySpec is the smallest paid OTC NAT gateway tier (≤ 1 Gbit/s).
// "0" was a free tier on some regions but is unreliable; "1" is the safe default.
const natGatewaySpec = "1"

// IsNATGatewayRuleNotDeletedError returns true when OTC rejected a NAT gateway
// delete because its SNAT rule deletion is still in progress
// (RuleHasNotBeenDeleted). Transient — OTC's rule cleanup is async and can lag
// the SNAT delete call by seconds; retry instead of leaking a billable gateway.
func IsNATGatewayRuleNotDeletedError(err error) bool {
	return isOTCErrorCode(err, "RuleHasNotBeenDeleted")
}

// isNATGatewayNotActiveAPIError returns true when OTC itself rejected an
// SNAT-rule create because the gateway is still provisioning (the API error
// body carries the NatGatewayIsNotActive code). Locally-produced "not ready
// yet" states use the typed *RetryLaterError instead — this matcher exists
// only for genuine OTC response bodies.
func isNATGatewayNotActiveAPIError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "NatGatewayIsNotActive")
}

// NATGateway captures the fields the controller cares about for an OTC NAT gateway.
type NATGateway struct {
	ID                string
	Status            string
	InternalNetworkID string // Neutron network_id OTC actually stored (diagnostic)
}

// CreateNATGateway creates a NAT gateway attached to the given VPC and subnet.
// subnetID is the VPC subnet UUID stored in status; the function resolves the
// Neutron network ID (neutron_network_id) from it before calling the API —
// OTC's NAT gateway requires the Neutron network ID for InternalNetworkID, not
// the VPC subnet ID. Using the wrong ID causes the gateway to stay in
// PENDING_CREATE indefinitely. This matches what terraform-provider-
// opentelekomcloud passes: data.opentelekomcloud_vpc_subnet_v1.x.network_id.
func CreateNATGateway(client *cloud.Client, name, vpcID, subnetID string) (NATGateway, error) {
	if client == nil {
		return NATGateway{}, fmt.Errorf("OTC client not initialized")
	}
	if vpcID == "" || subnetID == "" {
		return NATGateway{}, fmt.Errorf("vpcID and subnetID are required")
	}

	networkID, err := GetSubnetNetworkID(client, vpcID, subnetID)
	if err != nil {
		return NATGateway{}, fmt.Errorf("resolve Neutron network ID for subnet %s: %w", subnetID, err)
	}

	opts := natgateways.CreateOpts{
		Name:              name,
		Description:       fmt.Sprintf("cluster-api-provider-otc gateway for %s", name),
		Spec:              natGatewaySpec,
		RouterID:          vpcID,
		InternalNetworkID: networkID,
	}
	g, err := natgateways.Create(client.NAT, opts).Extract()
	if err != nil {
		// Expose the raw OTC response body from 500 errors so we can diagnose
		// exactly what OTC is rejecting (ErrDefault500.Error() hides the body).
		if e, ok := err.(golangsdk.ErrDefault500); ok {
			return NATGateway{}, fmt.Errorf("failed to create NAT gateway (500 body: %s): %w",
				string(e.Body), err)
		}
		return NATGateway{}, fmt.Errorf("failed to create NAT gateway: %w", err)
	}
	return NATGateway{ID: g.ID, Status: g.Status, InternalNetworkID: g.InternalNetworkID}, nil
}

// FindNATGatewayByName recovers an existing gateway when the ID is not yet in
// status (e.g. after a Create that returned 500 but still created the resource).
// Filters by name; returns the first match in the cluster's VPC.
func FindNATGatewayByName(client *cloud.Client, name, vpcID string) (NATGateway, error) {
	if client == nil {
		return NATGateway{}, fmt.Errorf("OTC client not initialized")
	}
	pages, err := natgateways.List(client.NAT, natgateways.ListOpts{Name: name, RouterID: vpcID}).AllPages()
	if err != nil {
		return NATGateway{}, fmt.Errorf("failed to list NAT gateways: %w", err)
	}
	list, err := natgateways.ExtractNatGateways(pages)
	if err != nil {
		return NATGateway{}, fmt.Errorf("failed to extract NAT gateways: %w", err)
	}
	for _, g := range list {
		if g.Name == name && g.RouterID == vpcID {
			return NATGateway{ID: g.ID, Status: g.Status, InternalNetworkID: g.InternalNetworkID}, nil
		}
	}
	return NATGateway{}, nil
}

// GetNATGateway fetches the current state of an NAT gateway by ID.
// Used for status polling — matches terraform-provider-opentelekomcloud's
// waitForNatGatewayActive which also uses Get (not List) to poll.
func GetNATGateway(client *cloud.Client, id string) (NATGateway, error) {
	if client == nil {
		return NATGateway{}, fmt.Errorf("OTC client not initialized")
	}
	g, err := natgateways.Get(client.NAT, id).Extract()
	if err != nil {
		return NATGateway{}, fmt.Errorf("failed to get NAT gateway %s: %w", id, err)
	}
	return NATGateway{ID: g.ID, Status: g.Status, InternalNetworkID: g.InternalNetworkID}, nil
}

// DeleteNATGateway removes the gateway. 404-tolerant.
func DeleteNATGateway(client *cloud.Client, id string) error {
	if client == nil {
		return fmt.Errorf("OTC client not initialized")
	}
	return deleteIgnoring404("NAT gateway", id, func() error {
		return natgateways.Delete(client.NAT, id).ExtractErr()
	})
}

// CreateSNATRule binds an EIP to a NAT gateway for outbound NAT on a CIDR
// (typically the worker subnet). Pass either NetworkID or CIDR — we use CIDR
// since the worker subnet's CIDR is what we already track in OTCCluster status.
func CreateSNATRule(client *cloud.Client, gatewayID, eipID, sourceCIDR string) (string, error) {
	if client == nil {
		return "", fmt.Errorf("OTC client not initialized")
	}
	if gatewayID == "" || eipID == "" || sourceCIDR == "" {
		return "", fmt.Errorf("gatewayID, eipID, and sourceCIDR are required")
	}
	opts := snatrules.CreateOpts{
		NatGatewayID: gatewayID,
		FloatingIPID: eipID,
		Cidr:         sourceCIDR,
		SourceType:   0, // 0 = VPC; 1 = Direct Connect.
	}
	r, err := snatrules.Create(client.NAT, opts)
	if err != nil {
		return "", fmt.Errorf("failed to create SNAT rule: %w", err)
	}
	return r.ID, nil
}

// FindSNATRule recovers an existing rule when status was lost. Matches by
// gateway and EIP — sufficient since we create at most one per cluster.
func FindSNATRule(client *cloud.Client, gatewayID, eipID string) (string, error) {
	if client == nil {
		return "", fmt.Errorf("OTC client not initialized")
	}
	list, err := snatrules.List(client.NAT, snatrules.ListOpts{NatGatewayId: gatewayID, FloatingIpId: eipID})
	if err != nil {
		return "", fmt.Errorf("failed to list SNAT rules: %w", err)
	}
	for _, r := range list {
		if r.NatGatewayID == gatewayID && r.FloatingIPID == eipID {
			return r.ID, nil
		}
	}
	return "", nil
}

// DeleteSNATRule removes the rule. 404-tolerant.
func DeleteSNATRule(client *cloud.Client, id string) error {
	if client == nil {
		return fmt.Errorf("OTC client not initialized")
	}
	return deleteIgnoring404("SNAT rule", id, func() error {
		return snatrules.Delete(client.NAT, id)
	})
}
