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
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	clusterctlv1 "sigs.k8s.io/cluster-api/cmd/clusterctl/api/v1alpha3"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestGenerateSSHKeyPair(t *testing.T) {
	priv, pub, err := generateSSHKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if priv == "" {
		t.Fatal("expected non-empty private key")
	}
	if pub == "" {
		t.Fatal("expected non-empty public key")
	}
	if len(pub) < 7 || pub[:7] != "ssh-rsa" {
		t.Fatalf("unexpected public key format: %q", pub[:min(20, len(pub))])
	}
}

// TestStorePrivateKeyCarriesMoveLabel: the SSH-key Secret is outside the CAPI
// ownership graph, so clusterctl move only pivots it when it carries the move
// label. Without it, the new management cluster sees Secret-missing +
// OTC-key-present, and the stale-pair rule regenerates the keypair — silently
// invalidating the operator's saved private key.
func TestStorePrivateKeyCarriesMoveLabel(t *testing.T) {
	c := fake.NewClientBuilder().Build()
	if err := storePrivateKey(context.Background(), c, "default", "c1", "PRIVATE"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := &corev1.Secret{}
	key := client.ObjectKey{Namespace: "default", Name: "c1-ssh-private-key"}
	if err := c.Get(context.Background(), key, got); err != nil {
		t.Fatalf("secret not created: %v", err)
	}
	if _, ok := got.Labels[clusterctlv1.ClusterctlMoveLabel]; !ok {
		t.Fatalf("expected the %s label on the SSH-key Secret, got labels %v",
			clusterctlv1.ClusterctlMoveLabel, got.Labels)
	}
}
