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

	"k8s.io/utils/ptr"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

// TestResolveKeyPairName: a user-provided spec.sshKeyName (BYO keypair) wins
// over the generated namespace-qualified per-cluster name.
func TestResolveKeyPairName(t *testing.T) {
	generated := &infrav1.OTCCluster{}
	if got := resolveKeyPairName("ns1", "c1", generated); got != "ns1-c1-keypair" {
		t.Errorf("generated name = %q, want ns1-c1-keypair", got)
	}
	byo := &infrav1.OTCCluster{Spec: infrav1.OTCClusterSpec{SSHKeyName: ptr.To("team-key")}}
	if got := resolveKeyPairName("ns1", "c1", byo); got != "team-key" {
		t.Errorf("BYO name = %q, want team-key", got)
	}
}
