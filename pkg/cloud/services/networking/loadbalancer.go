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

const controlPlanePort = 6443

// LoadBalancer is the backend-agnostic view of a control-plane LB (shared or
// dedicated) — the fields the state machine in loadbalancer_service.go needs.
type LoadBalancer struct {
	ID                 string
	ProvisioningStatus string
	VIPAddress         string
	VIPPortID          string
}

// lbCreateParams carries the union of fields either LB backend's create needs.
// A given backend reads only the subset it cares about (see
// dedicatedV3Backend.create / sharedV2Backend.create) — passing the full set
// unconditionally keeps the state machine backend-agnostic.
type lbCreateParams struct {
	Name              string
	VPCID             string
	NeutronSubnetID   string
	NeutronNetworkID  string
	EIPID             string
	AvailabilityZones []string
}

// lbBackend abstracts the two control-plane LB products (shared Neutron
// LBaaS v2 vs. dedicated ELB v3) behind one shape so ReconcileControlPlaneLB
// can drive a single state machine. The two implementations
// (sharedV2Backend in loadbalancer_shared.go, dedicatedV3Backend in
// loadbalancer_dedicated.go) talk to the OTC SDK directly; there is no
// further layer beneath them.
type lbBackend interface {
	// lbType identifies the backend for LoadBalancerStatus.Type persistence.
	// Returns one of the infrav1.LoadBalancerType{Shared,Dedicated} constants.
	lbType() infrav1.LoadBalancerType
	// find recovers an existing LB by name (adopt-on-retry). Zero
	// LoadBalancer when none matches.
	find(name string) (LoadBalancer, error)
	create(p lbCreateParams) (LoadBalancer, error)
	get(id string) (LoadBalancer, error)
	// bindEIP returns bound=false when the EIP is not yet free (caller retries).
	// mutated reports whether this call actually changed the EIP's binding —
	// the caller skips the post-mutation settle-poll when it didn't (already
	// correctly bound). Dedicated: no-op true/false — the EIP is bound at
	// create via lbCreateParams.EIPID, so there is never anything to mutate
	// here.
	bindEIP(eipID, vipPortID string) (bound, mutated bool, err error)
	// settleAfterMutation reports whether the backend serializes every child
	// mutation through a transient PENDING_UPDATE state, so the machine must
	// re-poll ACTIVE after each one (shared v2); dedicated v3 does not.
	settleAfterMutation() bool
	// Child find-or-create primitives. find* return "" when nothing matches,
	// letting the reconcile adopt a child created but never persisted
	// (crash / lost status write) instead of re-creating it.
	findListener(lbID string) (string, error)
	createListener(lbID, name string) (string, error)
	findPool(lbID string) (string, error)
	createPool(listenerID, name string) (string, error)
	findMonitor(poolID string) (string, error)
	createMonitor(poolID string) (string, error)
	// Pool-member and delete primitives: consumed by the exported
	// per-type dispatchers (loadbalancer_member.go) and lbTeardown, so the
	// shared-vs-dedicated dispatch happens exactly once (backendForType).
	// Deletes are 404-tolerant and no-ops on an empty id.
	findMember(poolID, address string) (string, error)
	registerMember(poolID, address, neutronSubnetID string) (string, error)
	deregisterMember(poolID, memberID string) error
	deleteMonitor(id string) error
	deletePool(id string) error
	deleteListener(id string) error
	deleteLoadBalancer(id string) error
}

// backendForType returns the lbBackend matching an
// infrav1.LoadBalancerType{Shared,Dedicated} value, bound to the matching
// service client. Empty (legacy status) defaults to shared, matching the
// spec default. This is the single place the type string is dispatched on.
func backendForType(client *cloud.Client, lbType infrav1.LoadBalancerType) lbBackend {
	if lbType == infrav1.LoadBalancerTypeDedicated {
		return dedicatedV3Backend{client: client.LoadBalancer}
	}
	return sharedV2Backend{client: client.LoadBalancerV2, eips: client.NetworkV1}
}
