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
	"testing"

	"github.com/opentelekomcloud/gophertelekomcloud/openstack/ims/v2/images"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

func TestIsImageID(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"6b6c2dfd-6123-4f5a-8a3a-1f3e6d2a9b7c", true},
		{"6B6C2DFD-6123-4F5A-8A3A-1F3E6D2A9B7C", true},
		{"Standard_Ubuntu_22.04_latest", false},
		{"capi-flatcar-k8s-1.33.0", false},
		{"", false},
		{"6b6c2dfd-6123-4f5a-8a3a", false}, // truncated UUID
	}
	for _, c := range cases {
		if got := isImageID(c.in); got != c.want {
			t.Errorf("isImageID(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestSelectImage(t *testing.T) {
	t.Run("returns newest (first) match", func(t *testing.T) {
		// Caller lists with SortDir=desc, so index 0 is the newest.
		list := []images.ImageInfo{
			{Id: "newest-id", Name: "img"},
			{Id: "older-id", Name: "img"},
		}
		got, err := selectImage("img", list)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "newest-id" {
			t.Errorf("selectImage = %q, want newest-id", got)
		}
	})

	t.Run("errors when no image matches", func(t *testing.T) {
		_, err := selectImage("missing", nil)
		if err == nil {
			t.Fatal("expected error for empty list, got nil")
		}
	})
}

func TestResolveImageIDPassesThroughUUID(t *testing.T) {
	// A UUID resolves without any IMS client (nil) — no API call needed.
	id := "6b6c2dfd-6123-4f5a-8a3a-1f3e6d2a9b7c"
	got, err := ResolveImageID(nil, id)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != id {
		t.Errorf("ResolveImageID(uuid) = %q, want %q", got, id)
	}
}

func TestResolveImageIDEmpty(t *testing.T) {
	if _, err := ResolveImageID(nil, ""); err == nil {
		t.Fatal("expected error for empty image, got nil")
	}
}

func TestResolveAvailabilityZone(t *testing.T) {
	cases := []struct {
		name      string
		machineFD string
		specAZ    string
		want      string
	}{
		{"failure domain wins", "eu-de-02", "eu-de-01", "eu-de-02"},
		{"spec fallback when FD empty", "", "eu-de-01", "eu-de-01"},
		{"empty when neither set", "", "", ""},
	}
	for _, c := range cases {
		if got := ResolveAvailabilityZone(c.machineFD, c.specAZ); got != c.want {
			t.Errorf("%s: ResolveAvailabilityZone = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestSelectSubnetForAZ(t *testing.T) {
	subnets := []infrav1.SubnetSpec{
		{ID: "sn-01", AvailabilityZone: "eu-de-01"},
		{ID: "sn-02", AvailabilityZone: "eu-de-02"},
		{ID: "sn-noaz"},
	}
	cases := []struct {
		name    string
		subnets []infrav1.SubnetSpec
		az      string
		wantID  string
	}{
		{"matches az", subnets, "eu-de-02", "sn-02"},
		{"no match falls back to first", subnets, "eu-de-09", "sn-01"},
		{"empty az falls back to first", subnets, "", "sn-01"},
		{"empty list returns zero", nil, "eu-de-01", ""},
	}
	for _, c := range cases {
		if got := SelectSubnetForAZ(c.subnets, c.az); got.ID != c.wantID {
			t.Errorf("%s: SelectSubnetForAZ = %q, want %q", c.name, got.ID, c.wantID)
		}
	}
}
