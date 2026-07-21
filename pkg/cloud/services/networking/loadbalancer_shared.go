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
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v2/extensions/lbaas_v2/listeners"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v2/extensions/lbaas_v2/loadbalancers"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v2/extensions/lbaas_v2/monitors"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v2/extensions/lbaas_v2/pools"
)

// sharedLBFrom maps a v2 loadbalancer to the shared LoadBalancer result struct.
func sharedLBFrom(lb *loadbalancers.LoadBalancer) LoadBalancer {
	return LoadBalancer{
		ID:                 lb.ID,
		ProvisioningStatus: lb.ProvisioningStatus,
		VIPAddress:         lb.VipAddress,
		VIPPortID:          lb.VipPortID,
	}
}

// CreateSharedControlPlaneLB creates a classic/shared Neutron LBaaS v2 LB with a
// private VIP on the given neutron subnet. The EIP is bound separately (v2 has no
// publicip field) via AssociateEIP once the LB is ACTIVE. name must be non-empty.
func CreateSharedControlPlaneLB(client *cloud.Client, name, neutronSubnetID string) (LoadBalancer, error) {
	if client == nil || client.LoadBalancerV2 == nil {
		return LoadBalancer{}, fmt.Errorf("OTC ELB v2 client not initialized")
	}
	if name == "" || neutronSubnetID == "" {
		return LoadBalancer{}, fmt.Errorf("name and neutronSubnetID are required")
	}
	lb, err := loadbalancers.Create(client.LoadBalancerV2, loadbalancers.CreateOpts{
		Name:        name,
		VipSubnetID: neutronSubnetID,
	}).Extract()
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("failed to create shared control-plane load balancer: %w", err)
	}
	return sharedLBFrom(lb), nil
}

// GetSharedLoadBalancer fetches current v2 LB state by ID (provisioning polling).
func GetSharedLoadBalancer(client *cloud.Client, id string) (LoadBalancer, error) {
	if client == nil || client.LoadBalancerV2 == nil {
		return LoadBalancer{}, fmt.Errorf("OTC ELB v2 client not initialized")
	}
	lb, err := loadbalancers.Get(client.LoadBalancerV2, id).Extract()
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("failed to get shared load balancer %s: %w", id, err)
	}
	return sharedLBFrom(lb), nil
}

// FindSharedLoadBalancerByName recovers an existing v2 LB when its ID is not yet
// in status (adopt-on-retry). Returns a zero LoadBalancer when none matches.
func FindSharedLoadBalancerByName(client *cloud.Client, name string) (LoadBalancer, error) {
	if client == nil || client.LoadBalancerV2 == nil {
		return LoadBalancer{}, fmt.Errorf("OTC ELB v2 client not initialized")
	}
	pages, err := loadbalancers.List(client.LoadBalancerV2, loadbalancers.ListOpts{Name: name}).AllPages()
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("failed to list shared load balancers: %w", err)
	}
	list, err := loadbalancers.ExtractLoadBalancers(pages)
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("failed to extract shared load balancers: %w", err)
	}
	for i := range list {
		if list[i].Name == name {
			return sharedLBFrom(&list[i]), nil
		}
	}
	return LoadBalancer{}, nil
}

// CreateSharedListener adds a TCP:6443 listener to the v2 LB.
func CreateSharedListener(client *cloud.Client, lbID, name string) (string, error) {
	if client == nil || client.LoadBalancerV2 == nil {
		return "", fmt.Errorf("OTC ELB v2 client not initialized")
	}
	l, err := listeners.Create(client.LoadBalancerV2, listeners.CreateOpts{
		Name:           name,
		LoadbalancerID: lbID,
		Protocol:       listeners.ProtocolTCP,
		ProtocolPort:   controlPlanePort,
	}).Extract()
	if err != nil {
		return "", fmt.Errorf("failed to create shared listener: %w", err)
	}
	return l.ID, nil
}

// CreateSharedPool adds a TCP round-robin backend pool bound to the listener.
func CreateSharedPool(client *cloud.Client, listenerID, name string) (string, error) {
	if client == nil || client.LoadBalancerV2 == nil {
		return "", fmt.Errorf("OTC ELB v2 client not initialized")
	}
	p, err := pools.Create(client.LoadBalancerV2, pools.CreateOpts{
		Name:       name,
		ListenerID: listenerID,
		Protocol:   pools.ProtocolTCP,
		LBMethod:   pools.LBMethodRoundRobin,
	}).Extract()
	if err != nil {
		return "", fmt.Errorf("failed to create shared pool: %w", err)
	}
	return p.ID, nil
}

// CreateSharedHealthMonitor adds a TCP health monitor to the pool.
func CreateSharedHealthMonitor(client *cloud.Client, poolID string) (string, error) {
	if client == nil || client.LoadBalancerV2 == nil {
		return "", fmt.Errorf("OTC ELB v2 client not initialized")
	}
	m, err := monitors.Create(client.LoadBalancerV2, monitors.CreateOpts{
		PoolID:     poolID,
		Type:       monitors.TypeTCP,
		Delay:      5,
		Timeout:    3,
		MaxRetries: 3,
	}).Extract()
	if err != nil {
		return "", fmt.Errorf("failed to create shared health monitor: %w", err)
	}
	return m.ID, nil
}

// RegisterSharedPoolMember adds a control-plane node (address:6443) to the pool.
// neutronSubnetID is the subnet's neutron_subnet_id (not the VPC subnet id).
func RegisterSharedPoolMember(client *cloud.Client, poolID, address, neutronSubnetID string) (string, error) {
	if client == nil || client.LoadBalancerV2 == nil {
		return "", fmt.Errorf("OTC ELB v2 client not initialized")
	}
	if poolID == "" || address == "" {
		return "", fmt.Errorf("poolID and address are required")
	}
	m, err := pools.CreateMember(client.LoadBalancerV2, poolID, pools.CreateMemberOpts{
		Address:      address,
		ProtocolPort: controlPlanePort,
		SubnetID:     neutronSubnetID,
	}).Extract()
	if err != nil {
		return "", fmt.Errorf("failed to register shared pool member: %w", err)
	}
	return m.ID, nil
}

// FindSharedListenerByLB returns the TCP:6443 listener id on the LB, or "".
func FindSharedListenerByLB(client *cloud.Client, lbID string) (string, error) {
	if client == nil || client.LoadBalancerV2 == nil {
		return "", fmt.Errorf("OTC ELB v2 client not initialized")
	}
	pages, err := listeners.List(client.LoadBalancerV2, listeners.ListOpts{
		LoadbalancerID: lbID,
		ProtocolPort:   controlPlanePort,
	}).AllPages()
	if err != nil {
		return "", fmt.Errorf("failed to list shared listeners: %w", err)
	}
	list, err := listeners.ExtractListeners(pages)
	if err != nil {
		return "", fmt.Errorf("failed to extract shared listeners: %w", err)
	}
	if len(list) > 0 {
		return list[0].ID, nil
	}
	return "", nil
}

// FindSharedPoolByLB returns the first pool id on the LB, or "".
func FindSharedPoolByLB(client *cloud.Client, lbID string) (string, error) {
	if client == nil || client.LoadBalancerV2 == nil {
		return "", fmt.Errorf("OTC ELB v2 client not initialized")
	}
	pages, err := pools.List(client.LoadBalancerV2, pools.ListOpts{LoadbalancerID: lbID}).AllPages()
	if err != nil {
		return "", fmt.Errorf("failed to list shared pools: %w", err)
	}
	list, err := pools.ExtractPools(pages)
	if err != nil {
		return "", fmt.Errorf("failed to extract shared pools: %w", err)
	}
	if len(list) > 0 {
		return list[0].ID, nil
	}
	return "", nil
}

// FindSharedHealthMonitorByPool returns the monitor id referenced by the pool, or "".
func FindSharedHealthMonitorByPool(client *cloud.Client, poolID string) (string, error) {
	if client == nil || client.LoadBalancerV2 == nil {
		return "", fmt.Errorf("OTC ELB v2 client not initialized")
	}
	p, err := pools.Get(client.LoadBalancerV2, poolID).Extract()
	if err != nil {
		return "", fmt.Errorf("failed to get shared pool %s: %w", poolID, err)
	}
	return p.MonitorID, nil
}

// FindSharedPoolMemberByAddress recovers an existing member by backend IP, or "".
func FindSharedPoolMemberByAddress(client *cloud.Client, poolID, address string) (string, error) {
	if client == nil || client.LoadBalancerV2 == nil {
		return "", fmt.Errorf("OTC ELB v2 client not initialized")
	}
	if poolID == "" || address == "" {
		return "", nil
	}
	pages, err := pools.ListMembers(client.LoadBalancerV2, poolID, pools.ListMembersOpts{Address: address}).AllPages()
	if err != nil {
		return "", fmt.Errorf("failed to list shared pool members: %w", err)
	}
	list, err := pools.ExtractMembers(pages)
	if err != nil {
		return "", fmt.Errorf("failed to extract shared pool members: %w", err)
	}
	for _, m := range list {
		if m.Address == address {
			return m.ID, nil
		}
	}
	return "", nil
}

// DeleteSharedPoolMember removes a member. 404-tolerant.
func DeleteSharedPoolMember(client *cloud.Client, poolID, memberID string) error {
	if client == nil || client.LoadBalancerV2 == nil {
		return fmt.Errorf("OTC ELB v2 client not initialized")
	}
	if poolID == "" {
		return nil
	}
	return deleteIgnoring404("shared pool member", memberID, func() error {
		return pools.DeleteMember(client.LoadBalancerV2, poolID, memberID).ExtractErr()
	})
}

// DeleteSharedHealthMonitor removes a monitor. 404-tolerant.
func DeleteSharedHealthMonitor(client *cloud.Client, id string) error {
	if client == nil || client.LoadBalancerV2 == nil {
		return fmt.Errorf("OTC ELB v2 client not initialized")
	}
	return deleteIgnoring404("shared health monitor", id, func() error {
		return monitors.Delete(client.LoadBalancerV2, id).ExtractErr()
	})
}

// DeleteSharedPool removes a pool. 404-tolerant.
func DeleteSharedPool(client *cloud.Client, id string) error {
	if client == nil || client.LoadBalancerV2 == nil {
		return fmt.Errorf("OTC ELB v2 client not initialized")
	}
	return deleteIgnoring404("shared pool", id, func() error {
		return pools.Delete(client.LoadBalancerV2, id).ExtractErr()
	})
}

// DeleteSharedListener removes a listener. 404-tolerant.
func DeleteSharedListener(client *cloud.Client, id string) error {
	if client == nil || client.LoadBalancerV2 == nil {
		return fmt.Errorf("OTC ELB v2 client not initialized")
	}
	return deleteIgnoring404("shared listener", id, func() error {
		return listeners.Delete(client.LoadBalancerV2, id).ExtractErr()
	})
}

// DeleteSharedLoadBalancer removes the LB. 404-tolerant.
func DeleteSharedLoadBalancer(client *cloud.Client, id string) error {
	if client == nil || client.LoadBalancerV2 == nil {
		return fmt.Errorf("OTC ELB v2 client not initialized")
	}
	return deleteIgnoring404("shared load balancer", id, func() error {
		return loadbalancers.Delete(client.LoadBalancerV2, id).ExtractErr()
	})
}
