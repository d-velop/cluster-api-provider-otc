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

package controller

import (
	"testing"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

func TestValidateMachineNetworkRefs(t *testing.T) {
	net := infrav1.NetworkStatus{
		Subnets:        []infrav1.SubnetSpec{{ID: "sub-a"}, {ID: "sub-b"}},
		SecurityGroups: []infrav1.SecurityGroupSpec{{ID: "sg-1"}},
	}
	empty := infrav1.NetworkStatus{}
	cases := []struct {
		name    string
		spec    infrav1.OTCMachineSpec
		net     infrav1.NetworkStatus
		wantErr bool
	}{
		{"no refs ok", infrav1.OTCMachineSpec{}, net, false},
		{"valid subnet+sg", infrav1.OTCMachineSpec{Subnet: &infrav1.SubnetRef{ID: "sub-b"}, SecurityGroups: []infrav1.SecurityGroupRef{{ID: "sg-1"}}}, net, false},
		{"unknown subnet", infrav1.OTCMachineSpec{Subnet: &infrav1.SubnetRef{ID: "sub-x"}}, net, true},
		{"unknown sg", infrav1.OTCMachineSpec{SecurityGroups: []infrav1.SecurityGroupRef{{ID: "sg-9"}}}, net, true},
		{"network not populated yet -> skip", infrav1.OTCMachineSpec{Subnet: &infrav1.SubnetRef{ID: "sub-x"}}, empty, false},
	}
	for _, tc := range cases {
		err := validateMachineNetworkRefs(tc.spec, tc.net)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err=%v wantErr=%v", tc.name, err, tc.wantErr)
		}
	}
}
