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

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/elb/v3/listeners"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/elb/v3/loadbalancers"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/elb/v3/members"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/elb/v3/monitors"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/elb/v3/pools"
)

const controlPlanePort = 6443

// LoadBalancer captures the fields the controller cares about for a dedicated ELB.
type LoadBalancer struct {
	ID                 string
	ProvisioningStatus string
	VIPAddress         string
	VIPPortID          string
}

func lbFrom(lb *loadbalancers.LoadBalancer) LoadBalancer {
	return LoadBalancer{
		ID:                 lb.ID,
		ProvisioningStatus: lb.ProvisioningStatus,
		VIPAddress:         lb.VipAddress,
		VIPPortID:          lb.VipPortID,
	}
}

// CreateControlPlaneLB creates a dedicated (single-tenant) ELBv3 whose VIP
// carries the given EIP. eu-de's v3 endpoint requires guaranteed=true; shared
// LBs are a separate product handled by loadbalancer_shared.go (Neutron LBaaS v2).
//
// Field mapping mirrors terraform-provider-opentelekomcloud:
// vip_subnet_cidr_id = the subnet's neutron_subnet_id (IPv4 subnet), and
// elb_virsubnet_ids  = the subnet's neutron_network_id (NOT the VPC subnet id).
func CreateControlPlaneLB(
	client *cloud.Client, name, vpcID, neutronSubnetID, neutronNetworkID, eipID string, azs []string,
) (LoadBalancer, error) {
	if client == nil || client.LoadBalancer == nil {
		return LoadBalancer{}, fmt.Errorf("OTC ELB client not initialized")
	}
	if vpcID == "" || neutronSubnetID == "" || eipID == "" {
		return LoadBalancer{}, fmt.Errorf("vpcID, neutronSubnetID, and eipID are required")
	}
	if neutronNetworkID == "" || len(azs) == 0 {
		return LoadBalancer{}, fmt.Errorf("neutronNetworkID and at least one AZ are required for dedicated LBs")
	}

	t := true
	opts := loadbalancers.CreateOpts{
		Name:                 name,
		VpcID:                vpcID,
		VipSubnetCidrID:      neutronSubnetID,
		ElbSubnetIDs:         []string{neutronNetworkID},
		AvailabilityZoneList: azs,
		PublicIpIDs:          []string{eipID},
		Guaranteed:           &t,
	}
	lb, err := loadbalancers.Create(client.LoadBalancer, opts).Extract()
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("failed to create control-plane load balancer: %w", err)
	}
	return lbFrom(lb), nil
}

// FindLoadBalancerByName recovers an existing LB when its ID is not yet in status.
func FindLoadBalancerByName(client *cloud.Client, name string) (LoadBalancer, error) {
	if client == nil || client.LoadBalancer == nil {
		return LoadBalancer{}, fmt.Errorf("OTC ELB client not initialized")
	}
	pages, err := loadbalancers.List(client.LoadBalancer, loadbalancers.ListOpts{Name: []string{name}}).AllPages()
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("failed to list load balancers: %w", err)
	}
	list, err := loadbalancers.ExtractLoadbalancers(pages)
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("failed to extract load balancers: %w", err)
	}
	for i := range list {
		if list[i].Name == name {
			return lbFrom(&list[i]), nil
		}
	}
	return LoadBalancer{}, nil
}

// GetLoadBalancer fetches current LB state by ID (used for provisioning polling).
func GetLoadBalancer(client *cloud.Client, id string) (LoadBalancer, error) {
	if client == nil || client.LoadBalancer == nil {
		return LoadBalancer{}, fmt.Errorf("OTC ELB client not initialized")
	}
	lb, err := loadbalancers.Get(client.LoadBalancer, id).Extract()
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("failed to get load balancer %s: %w", id, err)
	}
	return lbFrom(lb), nil
}

// FindListenerByLB returns the ID of the TCP:6443 listener on the given LB, or
// "" if none. Lets the reconcile adopt a listener that was created but whose ID
// was not persisted (crash / lost status write) instead of re-creating it and
// hitting ELB.8907 "already has a listener with protocol_port 6443".
func FindListenerByLB(client *cloud.Client, lbID string) (string, error) {
	if client == nil || client.LoadBalancer == nil {
		return "", fmt.Errorf("OTC ELB client not initialized")
	}
	pages, err := listeners.List(client.LoadBalancer, listeners.ListOpts{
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

// FindPoolByLB returns the ID of the first backend pool on the given LB, or "".
func FindPoolByLB(client *cloud.Client, lbID string) (string, error) {
	if client == nil || client.LoadBalancer == nil {
		return "", fmt.Errorf("OTC ELB client not initialized")
	}
	pages, err := pools.List(client.LoadBalancer, pools.ListOpts{
		LoadbalancerID: []string{lbID},
	}).AllPages()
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

// FindHealthMonitorByPool returns the monitor ID attached to the given pool, or
// "". OTC ELB rejects filtering /healthmonitors by pool_id (SYS.0400), so we read
// the pool's own healthmonitor_id reference instead.
func FindHealthMonitorByPool(client *cloud.Client, poolID string) (string, error) {
	if client == nil || client.LoadBalancer == nil {
		return "", fmt.Errorf("OTC ELB client not initialized")
	}
	p, err := pools.Get(client.LoadBalancer, poolID).Extract()
	if err != nil {
		return "", fmt.Errorf("failed to get pool %s: %w", poolID, err)
	}
	return p.MonitorID, nil
}

// CreateListener adds a TCP:6443 listener to the LB.
func CreateListener(client *cloud.Client, lbID, name string) (string, error) {
	if client == nil || client.LoadBalancer == nil {
		return "", fmt.Errorf("OTC ELB client not initialized")
	}
	l, err := listeners.Create(client.LoadBalancer, listeners.CreateOpts{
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

// CreatePool adds a TCP round-robin backend pool bound to the listener.
func CreatePool(client *cloud.Client, listenerID, name string) (string, error) {
	if client == nil || client.LoadBalancer == nil {
		return "", fmt.Errorf("OTC ELB client not initialized")
	}
	p, err := pools.Create(client.LoadBalancer, pools.CreateOpts{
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

// CreateHealthMonitor adds a TCP health monitor to the pool.
func CreateHealthMonitor(client *cloud.Client, poolID string) (string, error) {
	if client == nil || client.LoadBalancer == nil {
		return "", fmt.Errorf("OTC ELB client not initialized")
	}
	m, err := monitors.Create(client.LoadBalancer, monitors.CreateOpts{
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

// RegisterPoolMember adds a control-plane node (address:6443) to the pool.
// neutronSubnetID is the subnet's neutron_subnet_id (SubnetID field from VPC
// subnet struct), not the VPC subnet id.
func RegisterPoolMember(client *cloud.Client, poolID, address, neutronSubnetID string) (string, error) {
	if client == nil || client.LoadBalancer == nil {
		return "", fmt.Errorf("OTC ELB client not initialized")
	}
	if poolID == "" || address == "" {
		return "", fmt.Errorf("poolID and address are required")
	}
	m, err := members.Create(client.LoadBalancer, poolID, members.CreateOpts{
		Address:      address,
		ProtocolPort: controlPlanePort,
		SubnetID:     neutronSubnetID,
	}).Extract()
	if err != nil {
		return "", fmt.Errorf("failed to register pool member: %w", err)
	}
	return m.ID, nil
}

// FindPoolMemberByAddress recovers an existing pool member by its backend IP,
// so a crash between member create and status persist does not double-register
// (OTC rejects duplicate members). Returns "" when none matches.
func FindPoolMemberByAddress(client *cloud.Client, poolID, address string) (string, error) {
	if client == nil || client.LoadBalancer == nil {
		return "", fmt.Errorf("OTC ELB client not initialized")
	}
	if poolID == "" || address == "" {
		return "", nil
	}
	pages, err := members.List(client.LoadBalancer, poolID, members.ListOpts{Address: address}).AllPages()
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

// DeregisterPoolMember removes a member. 404-tolerant.
func DeregisterPoolMember(client *cloud.Client, poolID, memberID string) error {
	if client == nil || client.LoadBalancer == nil {
		return fmt.Errorf("OTC ELB client not initialized")
	}
	if poolID == "" {
		return nil
	}
	return deleteIgnoring404("pool member", memberID, func() error {
		return members.Delete(client.LoadBalancer, poolID, memberID).ExtractErr()
	})
}

// DeleteHealthMonitor removes a monitor. 404-tolerant.
func DeleteHealthMonitor(client *cloud.Client, id string) error {
	if client == nil || client.LoadBalancer == nil {
		return fmt.Errorf("OTC ELB client not initialized")
	}
	return deleteIgnoring404("health monitor", id, func() error {
		return monitors.Delete(client.LoadBalancer, id).ExtractErr()
	})
}

// DeletePool removes a pool. 404-tolerant.
func DeletePool(client *cloud.Client, id string) error {
	if client == nil || client.LoadBalancer == nil {
		return fmt.Errorf("OTC ELB client not initialized")
	}
	return deleteIgnoring404("pool", id, func() error {
		return pools.Delete(client.LoadBalancer, id).ExtractErr()
	})
}

// DeleteListener removes a listener. 404-tolerant.
func DeleteListener(client *cloud.Client, id string) error {
	if client == nil || client.LoadBalancer == nil {
		return fmt.Errorf("OTC ELB client not initialized")
	}
	return deleteIgnoring404("listener", id, func() error {
		return listeners.Delete(client.LoadBalancer, id).ExtractErr()
	})
}

// DeleteLoadBalancer removes the LB. 404-tolerant.
func DeleteLoadBalancer(client *cloud.Client, id string) error {
	if client == nil || client.LoadBalancer == nil {
		return fmt.Errorf("OTC ELB client not initialized")
	}
	return deleteIgnoring404("load balancer", id, func() error {
		return loadbalancers.Delete(client.LoadBalancer, id).ExtractErr()
	})
}
