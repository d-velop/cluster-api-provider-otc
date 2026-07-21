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

// dedicatedV3Backend is the lbBackend adapter for the single-tenant ELB v3
// product (guaranteed=true). Thin wrapper onto the primitives in
// loadbalancer.go — no primitive changes.
type dedicatedV3Backend struct {
	client *cloud.Client
}

func (b dedicatedV3Backend) lbType() infrav1.LoadBalancerType {
	return infrav1.LoadBalancerTypeDedicated
}

func (b dedicatedV3Backend) find(name string) (LoadBalancer, error) {
	return FindLoadBalancerByName(b.client, name)
}

func (b dedicatedV3Backend) create(p lbCreateParams) (LoadBalancer, error) {
	return CreateControlPlaneLB(b.client,
		p.Name, p.VPCID, p.NeutronSubnetID, p.NeutronNetworkID, p.EIPID, p.AvailabilityZones)
}

func (b dedicatedV3Backend) get(id string) (LoadBalancer, error) {
	return GetLoadBalancer(b.client, id)
}

// bindEIP is a no-op for dedicated: the EIP is bound at create time via
// lbCreateParams.EIPID (CreateControlPlaneLB's PublicIpIDs), so there is
// nothing left to bind here.
func (b dedicatedV3Backend) bindEIP(_, _ string) (bound, mutated bool, err error) {
	return true, false, nil
}

// settleAfterMutation is false: ELB v3 does not serialize child mutations
// through a transient PENDING_UPDATE the way shared v2 does.
func (b dedicatedV3Backend) settleAfterMutation() bool { return false }

func (b dedicatedV3Backend) findListener(lbID string) (string, error) {
	return FindListenerByLB(b.client, lbID)
}

func (b dedicatedV3Backend) createListener(lbID, name string) (string, error) {
	return CreateListener(b.client, lbID, name)
}

func (b dedicatedV3Backend) findPool(lbID string) (string, error) {
	return FindPoolByLB(b.client, lbID)
}

func (b dedicatedV3Backend) createPool(listenerID, name string) (string, error) {
	return CreatePool(b.client, listenerID, name)
}

func (b dedicatedV3Backend) findMonitor(poolID string) (string, error) {
	return FindHealthMonitorByPool(b.client, poolID)
}

func (b dedicatedV3Backend) createMonitor(poolID string) (string, error) {
	return CreateHealthMonitor(b.client, poolID)
}

func (b dedicatedV3Backend) findMember(poolID, address string) (string, error) {
	return FindPoolMemberByAddress(b.client, poolID, address)
}

func (b dedicatedV3Backend) registerMember(poolID, address, neutronSubnetID string) (string, error) {
	return RegisterPoolMember(b.client, poolID, address, neutronSubnetID)
}

func (b dedicatedV3Backend) deregisterMember(poolID, memberID string) error {
	return DeregisterPoolMember(b.client, poolID, memberID)
}

func (b dedicatedV3Backend) deleteMonitor(id string) error { return DeleteHealthMonitor(b.client, id) }

func (b dedicatedV3Backend) deletePool(id string) error { return DeletePool(b.client, id) }

func (b dedicatedV3Backend) deleteListener(id string) error { return DeleteListener(b.client, id) }

func (b dedicatedV3Backend) deleteLoadBalancer(id string) error {
	return DeleteLoadBalancer(b.client, id)
}
