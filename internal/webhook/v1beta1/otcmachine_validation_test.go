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

package v1beta1

import (
	"testing"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

func TestValidateOTCMachineImmutable(t *testing.T) {
	t.Run("image change after provisioned rejected", func(t *testing.T) {
		id := "i-img"
		o := &infrav1.OTCMachine{Spec: infrav1.OTCMachineSpec{Image: infrav1.ImageRef{ID: "img-1"}}}
		o.Status.InstanceID = &id
		n := o.DeepCopy()
		n.Spec.Image = infrav1.ImageRef{Name: "other"}
		if validateOTCMachineImmutable(o, n) == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("subnet ref change after provisioned rejected", func(t *testing.T) {
		id := "i-sub"
		o := &infrav1.OTCMachine{Spec: infrav1.OTCMachineSpec{Subnet: &infrav1.SubnetRef{ID: "sub-a"}}}
		o.Status.InstanceID = &id
		n := o.DeepCopy()
		n.Spec.Subnet = &infrav1.SubnetRef{ID: "sub-b"}
		if validateOTCMachineImmutable(o, n) == nil {
			t.Fatal("expected error")
		}
	})
	id := "i-123"
	base := func(provisioned bool) *infrav1.OTCMachine {
		m := &infrav1.OTCMachine{Spec: infrav1.OTCMachineSpec{
			Flavor: "c3.large.2", Image: infrav1.ImageRef{Name: "ubuntu"}, Subnet: &infrav1.SubnetRef{ID: "sub-a"},
			RootVolume: &infrav1.VolumeSpec{Type: "SSD", Size: 40},
		}}
		if provisioned {
			m.Status.InstanceID = &id
		}
		return m
	}
	t.Run("flavor change after provisioned rejected", func(t *testing.T) {
		o, n := base(true), base(true)
		n.Spec.Flavor = testFlavorAlt
		if validateOTCMachineImmutable(o, n) == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("rootVolume change after provisioned rejected", func(t *testing.T) {
		o, n := base(true), base(true)
		n.Spec.RootVolume.Size = 80
		if validateOTCMachineImmutable(o, n) == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("changes before provisioned allowed", func(t *testing.T) {
		o, n := base(false), base(false)
		n.Spec.Flavor, n.Spec.Image = "x", infrav1.ImageRef{Name: "y"}
		if err := validateOTCMachineImmutable(o, n); err != nil {
			t.Fatalf("unexpected: %v", err)
		}
	})
	t.Run("providerID change allowed after provisioned", func(t *testing.T) {
		o, n := base(true), base(true)
		pid := "otc:///i-123"
		n.Spec.ProviderID = &pid
		if err := validateOTCMachineImmutable(o, n); err != nil {
			t.Fatalf("providerID must remain mutable: %v", err)
		}
	})
	t.Run("dataVolumes change after provisioned rejected", func(t *testing.T) {
		o, n := base(true), base(true)
		o.Spec.DataVolumes = []infrav1.VolumeSpec{{Type: "SSD", Size: 100}}
		n.Spec.DataVolumes = []infrav1.VolumeSpec{{Type: "SSD", Size: 200}}
		if validateOTCMachineImmutable(o, n) == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("adding a dataVolume after provisioned rejected", func(t *testing.T) {
		o, n := base(true), base(true)
		n.Spec.DataVolumes = []infrav1.VolumeSpec{{Type: "SSD", Size: 100}}
		if validateOTCMachineImmutable(o, n) == nil {
			t.Fatal("expected error")
		}
	})
}
