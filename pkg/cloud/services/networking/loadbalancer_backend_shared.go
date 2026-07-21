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
	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
)

// sharedV2Backend is the lbBackend adapter for the shared/classic Neutron
// LBaaS v2 product (guaranteed=false). Thin wrapper onto the primitives in
// loadbalancer_shared.go — no primitive changes.
type sharedV2Backend struct {
	client *cloud.Client
}

func (b sharedV2Backend) lbType() infrav1.LoadBalancerType { return infrav1.LoadBalancerTypeShared }

func (b sharedV2Backend) find(name string) (LoadBalancer, error) {
	return FindSharedLoadBalancerByName(b.client, name)
}

// create ignores p.VPCID/NeutronNetworkID/AvailabilityZones — v2 create only
// takes a name and the neutron subnet id (see CreateSharedControlPlaneLB).
func (b sharedV2Backend) create(p lbCreateParams) (LoadBalancer, error) {
	return CreateSharedControlPlaneLB(b.client, p.Name, p.NeutronSubnetID)
}

func (b sharedV2Backend) get(id string) (LoadBalancer, error) {
	return GetSharedLoadBalancer(b.client, id)
}

// bindEIP associates the control-plane EIP with the LB's VIP port — v2 has no
// inline publicip field at create, unlike dedicated ELB v3.
func (b sharedV2Backend) bindEIP(eipID, vipPortID string) (bound, mutated bool, err error) {
	return AssociateEIPIfFree(b.client, eipID, vipPortID)
}

// settleAfterMutation is true: shared v2 serializes every child mutation
// through a transient PENDING_UPDATE, so the machine must re-poll ACTIVE
// after each one before proceeding.
func (b sharedV2Backend) settleAfterMutation() bool { return true }

func (b sharedV2Backend) findListener(lbID string) (string, error) {
	return FindSharedListenerByLB(b.client, lbID)
}

func (b sharedV2Backend) createListener(lbID, name string) (string, error) {
	return CreateSharedListener(b.client, lbID, name)
}

func (b sharedV2Backend) findPool(lbID string) (string, error) {
	return FindSharedPoolByLB(b.client, lbID)
}

func (b sharedV2Backend) createPool(listenerID, name string) (string, error) {
	return CreateSharedPool(b.client, listenerID, name)
}

func (b sharedV2Backend) findMonitor(poolID string) (string, error) {
	return FindSharedHealthMonitorByPool(b.client, poolID)
}

func (b sharedV2Backend) createMonitor(poolID string) (string, error) {
	return CreateSharedHealthMonitor(b.client, poolID)
}

func (b sharedV2Backend) findMember(poolID, address string) (string, error) {
	return FindSharedPoolMemberByAddress(b.client, poolID, address)
}

func (b sharedV2Backend) registerMember(poolID, address, neutronSubnetID string) (string, error) {
	return RegisterSharedPoolMember(b.client, poolID, address, neutronSubnetID)
}

func (b sharedV2Backend) deregisterMember(poolID, memberID string) error {
	return DeleteSharedPoolMember(b.client, poolID, memberID)
}

func (b sharedV2Backend) deleteMonitor(id string) error {
	return DeleteSharedHealthMonitor(b.client, id)
}

func (b sharedV2Backend) deletePool(id string) error { return DeleteSharedPool(b.client, id) }

func (b sharedV2Backend) deleteListener(id string) error { return DeleteSharedListener(b.client, id) }

func (b sharedV2Backend) deleteLoadBalancer(id string) error {
	return DeleteSharedLoadBalancer(b.client, id)
}
