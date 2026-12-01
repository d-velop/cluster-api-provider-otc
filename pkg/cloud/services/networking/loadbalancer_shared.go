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
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v2/extensions/lbaas_v2/listeners"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v2/extensions/lbaas_v2/loadbalancers"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v2/extensions/lbaas_v2/monitors"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v2/extensions/lbaas_v2/pools"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

// sharedV2Backend is the lbBackend for the shared/classic Neutron LBaaS v2
// product (guaranteed=false), driven through the /v2.0/lbaas service client
// (cloud.Client.LoadBalancerV2). Every child mutation drives the LB through
// PENDING_UPDATE, hence settleAfterMutation()==true. v2 has no publicip
// field at create, so this backend also needs the VPC v1 client (eips) to
// bind the control-plane EIP to the VIP port afterwards.
type sharedV2Backend struct {
	client *golangsdk.ServiceClient
	eips   *golangsdk.ServiceClient
}

func lbFromV2(lb *loadbalancers.LoadBalancer) LoadBalancer {
	return LoadBalancer{
		ID:                 lb.ID,
		ProvisioningStatus: lb.ProvisioningStatus,
		VIPAddress:         lb.VipAddress,
		VIPPortID:          lb.VipPortID,
	}
}

func (b sharedV2Backend) lbType() infrav1.LoadBalancerType { return infrav1.LoadBalancerTypeShared }

func (b sharedV2Backend) find(name string) (LoadBalancer, error) {
	pages, err := loadbalancers.List(b.client, loadbalancers.ListOpts{Name: name}).AllPages()
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("failed to list shared load balancers: %w", err)
	}
	list, err := loadbalancers.ExtractLoadBalancers(pages)
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("failed to extract shared load balancers: %w", err)
	}
	for i := range list {
		if list[i].Name == name {
			return lbFromV2(&list[i]), nil
		}
	}
	return LoadBalancer{}, nil
}

// create provisions a shared LB with a private VIP on the given neutron
// subnet. v2 has no publicip field, so the EIP is bound separately by bindEIP
// once the LB is ACTIVE. Only Name and NeutronSubnetID are read from p.
func (b sharedV2Backend) create(p lbCreateParams) (LoadBalancer, error) {
	if p.Name == "" || p.NeutronSubnetID == "" {
		return LoadBalancer{}, fmt.Errorf("name and neutronSubnetID are required")
	}
	lb, err := loadbalancers.Create(b.client, loadbalancers.CreateOpts{
		Name:        p.Name,
		VipSubnetID: p.NeutronSubnetID,
	}).Extract()
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("failed to create shared control-plane load balancer: %w", err)
	}
	return lbFromV2(lb), nil
}

func (b sharedV2Backend) get(id string) (LoadBalancer, error) {
	lb, err := loadbalancers.Get(b.client, id).Extract()
	if err != nil {
		return LoadBalancer{}, fmt.Errorf("failed to get shared load balancer %s: %w", id, err)
	}
	return lbFromV2(lb), nil
}

// bindEIP associates the control-plane EIP with the LB's VIP port — v2 has
// no inline publicip field at create, unlike dedicated ELB v3.
func (b sharedV2Backend) bindEIP(eipID, vipPortID string) (bound, mutated bool, err error) {
	return associateEIPIfFree(b.eips, eipID, vipPortID)
}

// settleAfterMutation is true: shared v2 serializes every child mutation
// through a transient PENDING_UPDATE, so the machine must re-poll ACTIVE
// after each one before proceeding.
func (b sharedV2Backend) settleAfterMutation() bool { return true }

func (b sharedV2Backend) findListener(lbID string) (string, error) {
	pages, err := listeners.List(b.client, listeners.ListOpts{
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

func (b sharedV2Backend) createListener(lbID, name string) (string, error) {
	l, err := listeners.Create(b.client, listeners.CreateOpts{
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

func (b sharedV2Backend) findPool(lbID string) (string, error) {
	pages, err := pools.List(b.client, pools.ListOpts{LoadbalancerID: lbID}).AllPages()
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

func (b sharedV2Backend) createPool(listenerID, name string) (string, error) {
	p, err := pools.Create(b.client, pools.CreateOpts{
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

func (b sharedV2Backend) findMonitor(poolID string) (string, error) {
	p, err := pools.Get(b.client, poolID).Extract()
	if err != nil {
		return "", fmt.Errorf("failed to get shared pool %s: %w", poolID, err)
	}
	return p.MonitorID, nil
}

func (b sharedV2Backend) createMonitor(poolID string) (string, error) {
	m, err := monitors.Create(b.client, monitors.CreateOpts{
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

func (b sharedV2Backend) findMember(poolID, address string) (string, error) {
	if poolID == "" || address == "" {
		return "", nil
	}
	pages, err := pools.ListMembers(b.client, poolID, pools.ListMembersOpts{Address: address}).AllPages()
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

// registerMember adds a control-plane node (address:6443) to the pool.
// neutronSubnetID is the subnet's neutron_subnet_id, not the VPC subnet id.
func (b sharedV2Backend) registerMember(poolID, address, neutronSubnetID string) (string, error) {
	if poolID == "" || address == "" {
		return "", fmt.Errorf("poolID and address are required")
	}
	m, err := pools.CreateMember(b.client, poolID, pools.CreateMemberOpts{
		Address:      address,
		ProtocolPort: controlPlanePort,
		SubnetID:     neutronSubnetID,
	}).Extract()
	if err != nil {
		return "", fmt.Errorf("failed to register shared pool member: %w", err)
	}
	return m.ID, nil
}

func (b sharedV2Backend) deregisterMember(poolID, memberID string) error {
	if poolID == "" {
		return nil
	}
	return deleteIgnoring404("shared pool member", memberID, func() error {
		return pools.DeleteMember(b.client, poolID, memberID).ExtractErr()
	})
}

func (b sharedV2Backend) deleteMonitor(id string) error {
	return deleteIgnoring404("shared health monitor", id, func() error {
		return monitors.Delete(b.client, id).ExtractErr()
	})
}

func (b sharedV2Backend) deletePool(id string) error {
	return deleteIgnoring404("shared pool", id, func() error {
		return pools.Delete(b.client, id).ExtractErr()
	})
}

func (b sharedV2Backend) deleteListener(id string) error {
	return deleteIgnoring404("shared listener", id, func() error {
		return listeners.Delete(b.client, id).ExtractErr()
	})
}

func (b sharedV2Backend) deleteLoadBalancer(id string) error {
	return deleteIgnoring404("shared load balancer", id, func() error {
		return loadbalancers.Delete(b.client, id).ExtractErr()
	})
}
