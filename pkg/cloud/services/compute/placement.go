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

package compute

import (
	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

// Placement policy: which AZ an instance lands in and which subnet its NIC
// attaches to. Consumed by the create path (SubmitInstanceCreate, the machine
// controller's subnet resolution) and the LB pool-member registration.
// ResolveAvailabilityZone picks the AZ for an ECS instance. The owner Machine's
// FailureDomain (stamped by KCP/MachineDeployment spreading) takes precedence;
// otherwise OTCMachine.Spec.AvailabilityZone is used. Returns "" when neither is
// set, letting OTC choose.
func ResolveAvailabilityZone(machineFailureDomain, specAZ string) string {
	if machineFailureDomain != "" {
		return machineFailureDomain
	}
	return specAZ
}

// SelectSubnetForAZ returns the subnet whose AvailabilityZone matches az.
// Falls back to subnets[0] when az is empty or no subnet matches (the caller
// logs the fallback). Returns a zero SubnetSpec when subnets is empty. OTC VPC
// subnets are region-wide, so a fallback still attaches successfully — this
// only steers placement when the operator has declared AZ-scoped subnets.
func SelectSubnetForAZ(subnets []infrav1.SubnetSpec, az string) infrav1.SubnetSpec {
	if len(subnets) == 0 {
		return infrav1.SubnetSpec{}
	}
	if az != "" {
		for i := range subnets {
			if subnets[i].AvailabilityZone == az {
				return subnets[i]
			}
		}
	}
	return subnets[0]
}
