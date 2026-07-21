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
	"reflect"
	"testing"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

func builtinDefaultStatusSGs() []infrav1.SecurityGroupSpec {
	return []infrav1.SecurityGroupSpec{
		{ID: "sg-cp", Name: "c1-controlplane"},
		{ID: "sg-worker", Name: "c1-worker"},
	}
}

func TestDefaultSecurityGroupIDsControlPlaneGetsAll(t *testing.T) {
	otcCluster := &infrav1.OTCCluster{}
	otcCluster.Status.Network.SecurityGroups = builtinDefaultStatusSGs()

	got := defaultSecurityGroupIDs(otcCluster, "c1", true)
	want := []string{"sg-cp", "sg-worker"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("control-plane: got %v, want %v", got, want)
	}
}

func TestDefaultSecurityGroupIDsWorkerExcludesControlPlaneSG(t *testing.T) {
	otcCluster := &infrav1.OTCCluster{}
	otcCluster.Status.Network.SecurityGroups = builtinDefaultStatusSGs()

	got := defaultSecurityGroupIDs(otcCluster, "c1", false)
	want := []string{"sg-worker"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("worker with built-in defaults: got %v, want %v (must exclude the control-plane SG)", got, want)
	}
}

func TestDefaultSecurityGroupIDsWorkerWithCustomSGsGetsAll(t *testing.T) {
	otcCluster := &infrav1.OTCCluster{}
	// A custom cluster-level SG list (arbitrary names, no "-controlplane"
	// convention) means role-awareness does not apply.
	otcCluster.Spec.Network.SecurityGroups = []infrav1.SecurityGroupSpec{
		{Name: "my-custom-sg"},
	}
	otcCluster.Status.Network.SecurityGroups = []infrav1.SecurityGroupSpec{
		{ID: "sg-custom-1", Name: "my-custom-sg"},
		{ID: "sg-custom-2", Name: "another-custom-sg"},
	}

	got := defaultSecurityGroupIDs(otcCluster, "c1", false)
	want := []string{"sg-custom-1", "sg-custom-2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("worker with custom cluster SGs: got %v, want %v (must be unfiltered)", got, want)
	}
}

func TestDefaultSecurityGroupIDsControlPlaneWithCustomSGsGetsAll(t *testing.T) {
	otcCluster := &infrav1.OTCCluster{}
	otcCluster.Spec.Network.SecurityGroups = []infrav1.SecurityGroupSpec{
		{Name: "my-custom-sg"},
	}
	otcCluster.Status.Network.SecurityGroups = []infrav1.SecurityGroupSpec{
		{ID: "sg-custom-1", Name: "my-custom-sg"},
	}

	got := defaultSecurityGroupIDs(otcCluster, "c1", true)
	want := []string{"sg-custom-1"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("control-plane with custom cluster SGs: got %v, want %v", got, want)
	}
}
