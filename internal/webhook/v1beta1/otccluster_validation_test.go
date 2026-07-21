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

func TestValidateOTCClusterImmutable(t *testing.T) {
	base := func(ready bool) *infrav1.OTCCluster {
		c := &infrav1.OTCCluster{Spec: infrav1.OTCClusterSpec{
			Region:      "eu-de",
			Network:     infrav1.NetworkSpec{VPC: infrav1.VPCSpec{CIDR: "192.168.0.0/16"}},
			IdentityRef: &infrav1.OTCIdentityReference{Name: "creds"},
		}}
		c.Status.Ready = ready
		return c
	}
	t.Run("region change after ready rejected", func(t *testing.T) {
		o, n := base(true), base(true)
		n.Spec.Region = testRegionAlt
		if validateOTCClusterImmutable(o, n) == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("region change before ready allowed", func(t *testing.T) {
		o, n := base(false), base(false)
		n.Spec.Region = testRegionAlt
		if err := validateOTCClusterImmutable(o, n); err != nil {
			t.Fatalf("unexpected: %v", err)
		}
	})
	t.Run("vpc cidr change after ready rejected", func(t *testing.T) {
		o, n := base(true), base(true)
		n.Spec.Network.VPC.CIDR = "10.0.0.0/16"
		if validateOTCClusterImmutable(o, n) == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("identityRef change after ready rejected", func(t *testing.T) {
		o, n := base(true), base(true)
		n.Spec.IdentityRef.Name = "other"
		if validateOTCClusterImmutable(o, n) == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("no change after ready allowed", func(t *testing.T) {
		o, n := base(true), base(true)
		if err := validateOTCClusterImmutable(o, n); err != nil {
			t.Fatalf("unexpected: %v", err)
		}
	})
}
