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

	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/elb/v3/listeners"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/elb/v3/loadbalancers"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/elb/v3/members"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/elb/v3/monitors"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/elb/v3/pools"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

// dedicatedV3Backend is the lbBackend for the single-tenant ELB v3 product
// (guaranteed=true), driven through the ELB v3 service client
// (cloud.Client.LoadBalancer). eu-de's v3 endpoint is dedicated-only; the
// shared product is a separate API, see sharedV2Backend.
type dedicatedV3Backend struct {
	client *golangsdk.ServiceClient
}

func lbFromV3(lb *loadbalancers.LoadBalancer) LoadBalancer {
	return LoadBalancer{
		ID:                 lb.ID,
		ProvisioningStatus: lb.ProvisioningStatus,
		VIPAddress:         lb.VipAddress,
		VIPPortID:          lb.VipPortID,
	}
}

func (b dedicatedV3Backend) lbType() infrav1.LoadBalancerType {
	return infrav1.LoadBalancerTypeDedicated
}

func (b dedicatedV3Backend) find(name string) (LoadBalancer, error) {
	pages, err := loadbalancers.List(b.client, loadbalancers.ListOpts{Name: []string{name}}).AllPages()
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("failed to list load balancers: %w", err)
	}
	list, err := loadbalancers.ExtractLoadbalancers(pages)
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("failed to extract load balancers: %w", err)
	}
	for i := range list {
		if list[i].Name == name {
			return lbFromV3(&list[i]), nil
		}
	}
	return LoadBalancer{}, nil
}

// create provisions a dedicated ELB v3 whose VIP carries the given EIP.
//
// Field mapping mirrors terraform-provider-opentelekomcloud:
// vip_subnet_cidr_id = the subnet's neutron_subnet_id (IPv4 subnet), and
// elb_virsubnet_ids  = the subnet's neutron_network_id (NOT the VPC subnet id).
func (b dedicatedV3Backend) create(p lbCreateParams) (LoadBalancer, error) {
	if p.VPCID == "" || p.NeutronSubnetID == "" || p.EIPID == "" {
		return LoadBalancer{}, fmt.Errorf("vpcID, neutronSubnetID, and eipID are required")
	}
	if p.NeutronNetworkID == "" || len(p.AvailabilityZones) == 0 {
		return LoadBalancer{}, fmt.Errorf("neutronNetworkID and at least one AZ are required for dedicated LBs")
	}
	guaranteed := true
	lb, err := loadbalancers.Create(b.client, loadbalancers.CreateOpts{
		Name:                 p.Name,
		VpcID:                p.VPCID,
		VipSubnetCidrID:      p.NeutronSubnetID,
		ElbSubnetIDs:         []string{p.NeutronNetworkID},
		AvailabilityZoneList: p.AvailabilityZones,
		PublicIpIDs:          []string{p.EIPID},
		Guaranteed:           &guaranteed,
	}).Extract()
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("failed to create control-plane load balancer: %w", err)
	}
	return lbFromV3(lb), nil
}

func (b dedicatedV3Backend) get(id string) (LoadBalancer, error) {
	lb, err := loadbalancers.Get(b.client, id).Extract()
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("failed to get load balancer %s: %w", id, err)
	}
	return lbFromV3(lb), nil
}

// bindEIP is a no-op for dedicated: the EIP is bound at create time via
// lbCreateParams.EIPID (PublicIpIDs), so there is nothing left to bind here.
func (b dedicatedV3Backend) bindEIP(_, _ string) (bound, mutated bool, err error) {
	return true, false, nil
}

// settleAfterMutation is false: ELB v3 does not serialize child mutations
// through a transient PENDING_UPDATE the way shared v2 does.
func (b dedicatedV3Backend) settleAfterMutation() bool { return false }

// findListener returns the TCP:6443 listener on the LB, or "". Adopting it
// instead of re-creating avoids ELB.8907 "already has a listener with
// protocol_port 6443" after a crash between create and status persist.
func (b dedicatedV3Backend) findListener(lbID string) (string, error) {
	pages, err := listeners.List(b.client, listeners.ListOpts{
		LoadBalancerID: []string{lbID},
		ProtocolPort:   []int{controlPlanePort},
	}).AllPages()
	if err != nil {
		return "", fmt.Errorf("failed to list listeners: %w", err)
	}
	list, err := listeners.ExtractListeners(pages)
	if err != nil {
		return "", fmt.Errorf("failed to extract listeners: %w", err)
	}
	if len(list) > 0 {
		return list[0].ID, nil
	}
	return "", nil
}

func (b dedicatedV3Backend) createListener(lbID, name string) (string, error) {
	l, err := listeners.Create(b.client, listeners.CreateOpts{
		Name:           name,
		LoadbalancerID: lbID,
		Protocol:       listeners.ProtocolTCP,
		ProtocolPort:   controlPlanePort,
	}).Extract()
	if err != nil {
		return "", fmt.Errorf("failed to create listener: %w", err)
	}
	return l.ID, nil
}

func (b dedicatedV3Backend) findPool(lbID string) (string, error) {
	pages, err := pools.List(b.client, pools.ListOpts{LoadbalancerID: []string{lbID}}).AllPages()
	if err != nil {
		return "", fmt.Errorf("failed to list pools: %w", err)
	}
	list, err := pools.ExtractPools(pages)
	if err != nil {
		return "", fmt.Errorf("failed to extract pools: %w", err)
	}
	if len(list) > 0 {
		return list[0].ID, nil
	}
	return "", nil
}

func (b dedicatedV3Backend) createPool(listenerID, name string) (string, error) {
	p, err := pools.Create(b.client, pools.CreateOpts{
		Name:       name,
		ListenerID: listenerID,
		Protocol:   "TCP",
		LBMethod:   "ROUND_ROBIN",
	}).Extract()
	if err != nil {
		return "", fmt.Errorf("failed to create pool: %w", err)
	}
	return p.ID, nil
}

// findMonitor reads the pool's own healthmonitor_id: OTC ELB rejects
// filtering /healthmonitors by pool_id (SYS.0400).
func (b dedicatedV3Backend) findMonitor(poolID string) (string, error) {
	p, err := pools.Get(b.client, poolID).Extract()
	if err != nil {
		return "", fmt.Errorf("failed to get pool %s: %w", poolID, err)
	}
	return p.MonitorID, nil
}

func (b dedicatedV3Backend) createMonitor(poolID string) (string, error) {
	m, err := monitors.Create(b.client, monitors.CreateOpts{
		PoolID:     poolID,
		Type:       monitors.TypeTCP,
		Delay:      5,
		Timeout:    3,
		MaxRetries: 3,
	}).Extract()
	if err != nil {
		return "", fmt.Errorf("failed to create health monitor: %w", err)
	}
	return m.ID, nil
}

// findMember recovers an existing pool member by backend IP so a crash
// between member create and status persist does not double-register (OTC
// rejects duplicate members).
func (b dedicatedV3Backend) findMember(poolID, address string) (string, error) {
	if poolID == "" || address == "" {
		return "", nil
	}
	pages, err := members.List(b.client, poolID, members.ListOpts{Address: address}).AllPages()
	if err != nil {
		return "", fmt.Errorf("failed to list pool members: %w", err)
	}
	list, err := members.ExtractMembers(pages)
	if err != nil {
		return "", fmt.Errorf("failed to extract pool members: %w", err)
	}
	for _, m := range list {
		if m.Address == address {
			return m.ID, nil
		}
	}
	return "", nil
}

// registerMember adds a control-plane node (address:6443) to the pool.
// neutronSubnetID is the subnet's neutron_subnet_id, not the VPC subnet id.
func (b dedicatedV3Backend) registerMember(poolID, address, neutronSubnetID string) (string, error) {
	if poolID == "" || address == "" {
		return "", fmt.Errorf("poolID and address are required")
	}
	m, err := members.Create(b.client, poolID, members.CreateOpts{
		Address:      address,
		ProtocolPort: controlPlanePort,
		SubnetID:     neutronSubnetID,
	}).Extract()
	if err != nil {
		return "", fmt.Errorf("failed to register pool member: %w", err)
	}
	return m.ID, nil
}

func (b dedicatedV3Backend) deregisterMember(poolID, memberID string) error {
	if poolID == "" {
		return nil
	}
	return deleteIgnoring404("pool member", memberID, func() error {
		return members.Delete(b.client, poolID, memberID).ExtractErr()
	})
}

func (b dedicatedV3Backend) deleteMonitor(id string) error {
	return deleteIgnoring404("health monitor", id, func() error {
		return monitors.Delete(b.client, id).ExtractErr()
	})
}

func (b dedicatedV3Backend) deletePool(id string) error {
	return deleteIgnoring404("pool", id, func() error {
		return pools.Delete(b.client, id).ExtractErr()
	})
}

func (b dedicatedV3Backend) deleteListener(id string) error {
	return deleteIgnoring404("listener", id, func() error {
		return listeners.Delete(b.client, id).ExtractErr()
	})
}

func (b dedicatedV3Backend) deleteLoadBalancer(id string) error {
	return deleteIgnoring404("load balancer", id, func() error {
		return loadbalancers.Delete(b.client, id).ExtractErr()
	})
}
