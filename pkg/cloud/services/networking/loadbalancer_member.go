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

// The three functions below are the pool-member entry points for consumers
// outside this package (the compute service's control-plane LB membership).
// They route through backendForType so the shared-vs-dedicated dispatch on
// LoadBalancerStatus.Type happens exactly once, inside this package — callers
// never branch on the type themselves.

// FindLBPoolMember looks up an existing pool member by backend address for
// the given LB type. Returns "" when no member matches.
func FindLBPoolMember(client *cloud.Client, lbType infrav1.LoadBalancerType, poolID, address string) (string, error) {
	return backendForType(client, lbType).findMember(poolID, address)
}

// RegisterLBPoolMember registers a backend address as a pool member for the
// given LB type and returns the member ID.
func RegisterLBPoolMember(
	client *cloud.Client, lbType infrav1.LoadBalancerType, poolID, address, neutronSubnetID string,
) (string, error) {
	return backendForType(client, lbType).registerMember(poolID, address, neutronSubnetID)
}

// DeregisterLBPoolMember removes a pool member for the given LB type.
// 404-tolerant like the underlying primitives.
func DeregisterLBPoolMember(client *cloud.Client, lbType infrav1.LoadBalancerType, poolID, memberID string) error {
	return backendForType(client, lbType).deregisterMember(poolID, memberID)
}
