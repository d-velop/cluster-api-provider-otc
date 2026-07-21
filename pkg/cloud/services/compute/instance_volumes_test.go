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

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

func TestVolumeMetadata(t *testing.T) {
	if m := volumeMetadata(infrav1.VolumeSpec{}); m != nil {
		t.Fatalf("unencrypted volume should have nil metadata, got %v", m)
	}
	if m := volumeMetadata(infrav1.VolumeSpec{Encrypted: true}); len(m) != 1 || m["__system__encrypted"] != "1" {
		t.Fatalf("encrypted (no key) should be {__system__encrypted:1}, got %v", m)
	}
	m := volumeMetadata(infrav1.VolumeSpec{Encrypted: true, KMSKeyID: "cmk-1"})
	if len(m) != 2 || m["__system__encrypted"] != "1" || m["__system__cmkid"] != "cmk-1" {
		t.Fatalf("encrypted+key mismatch, got %v", m)
	}
	// KMSKeyID without Encrypted is ignored.
	if m := volumeMetadata(infrav1.VolumeSpec{KMSKeyID: "cmk-1"}); m != nil {
		t.Fatalf("KMSKeyID without Encrypted must be ignored, got %v", m)
	}
}

func TestToDataVolumes(t *testing.T) {
	if dv := toDataVolumes(nil); dv != nil {
		t.Fatalf("nil specs should map to nil, got %v", dv)
	}
	specs := []infrav1.VolumeSpec{
		{Type: "SSD", Size: 100},
		{Type: "SAS", Size: 200, Encrypted: true, KMSKeyID: "cmk-1"},
	}
	dv := toDataVolumes(specs)
	if len(dv) != 2 {
		t.Fatalf("expected 2 data volumes, got %d", len(dv))
	}
	if dv[0].VolumeType != "SSD" || dv[0].Size != 100 || dv[0].Metadata != nil {
		t.Fatalf("dv[0] mismatch: %+v", dv[0])
	}
	if dv[1].VolumeType != "SAS" || dv[1].Size != 200 ||
		dv[1].Metadata["__system__encrypted"] != "1" || dv[1].Metadata["__system__cmkid"] != "cmk-1" {
		t.Fatalf("dv[1] mismatch: %+v", dv[1])
	}
}
