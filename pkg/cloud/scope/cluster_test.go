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

package scope

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
)

func scopeTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, infrav1.AddToScheme, clusterv1.AddToScheme} {
		if err := add(s); err != nil {
			t.Fatalf("add to scheme: %v", err)
		}
	}
	return s
}

func otcClusterWithIdentity(secretName string) *infrav1.OTCCluster {
	c := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
	if secretName != "" {
		c.Spec.IdentityRef = &infrav1.OTCIdentityReference{Name: secretName}
	}
	return c
}

func capiCluster() *clusterv1.Cluster {
	return &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
}

func TestNewClusterScopeMissingSecretFails(t *testing.T) {
	// A missing credentials Secret must surface as an error from the
	// constructor: service code relies on the scope's OTC client never
	// being nil.
	c := ctrlfake.NewClientBuilder().WithScheme(scopeTestScheme(t)).Build()
	_, err := NewClusterScope(context.Background(), ClusterScopeParams{
		Client:     c,
		Cluster:    capiCluster(),
		OTCCluster: otcClusterWithIdentity("otc-credentials"),
	})
	if err == nil {
		t.Fatal("expected error when the credentials secret does not exist")
	}
}

func TestNewClusterScopeSecretMissingKeysFails(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "otc-credentials", Namespace: "default"},
		Data:       map[string][]byte{"accessKey": []byte("ak")}, // secretKey/domainName missing
	}
	c := ctrlfake.NewClientBuilder().WithScheme(scopeTestScheme(t)).WithObjects(secret).Build()
	_, err := NewClusterScope(context.Background(), ClusterScopeParams{
		Client:     c,
		Cluster:    capiCluster(),
		OTCCluster: otcClusterWithIdentity("otc-credentials"),
	})
	if err == nil {
		t.Fatal("expected error when the credentials secret lacks required keys")
	}
}

func TestNewClusterScopeNoIdentityRefFails(t *testing.T) {
	// Without credentials nothing can be reconciled. The constructor fails
	// loud so the reconciler reports CredentialsUnavailable, instead of
	// handing out a scope whose nil OTC client every service would have to
	// guard against.
	c := ctrlfake.NewClientBuilder().WithScheme(scopeTestScheme(t)).Build()
	_, err := NewClusterScope(context.Background(), ClusterScopeParams{
		Client:     c,
		Cluster:    capiCluster(),
		OTCCluster: otcClusterWithIdentity(""),
	})
	if err == nil {
		t.Fatal("expected error without identityRef")
	}
}

func TestNewMachineScopeMissingSecretFails(t *testing.T) {
	c := ctrlfake.NewClientBuilder().WithScheme(scopeTestScheme(t)).Build()
	_, err := NewMachineScope(context.Background(), MachineScopeParams{
		Client:     c,
		Cluster:    capiCluster(),
		Machine:    &clusterv1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "m1", Namespace: "default"}},
		OTCCluster: otcClusterWithIdentity("otc-credentials"),
		OTCMachine: &infrav1.OTCMachine{ObjectMeta: metav1.ObjectMeta{Name: "m1", Namespace: "default"}},
	})
	if err == nil {
		t.Fatal("expected error when the credentials secret does not exist")
	}
}

func TestIdentitySecretKey(t *testing.T) {
	t.Run("nil identityRef -> not found", func(t *testing.T) {
		if _, ok := IdentitySecretKey(otcClusterWithIdentity("")); ok {
			t.Fatal("expected ok=false without identityRef")
		}
	})
	t.Run("resolves to the cluster's own namespace", func(t *testing.T) {
		key, ok := IdentitySecretKey(otcClusterWithIdentity("otc-credentials"))
		if !ok || key != (client.ObjectKey{Namespace: "default", Name: "otc-credentials"}) {
			t.Fatalf("got %v ok=%v", key, ok)
		}
	})
}

func TestNewClusterScopeInjectedClientSkipsAuth(t *testing.T) {
	// A pre-built OTC client replaces authentication: no identityRef, no
	// Secret, no IAM round-trip — the injection point tests and tooling use.
	oc := otcClusterWithIdentity("")
	c := ctrlfake.NewClientBuilder().WithScheme(scopeTestScheme(t)).WithObjects(oc).Build()
	injected := &cloud.Client{}
	s, err := NewClusterScope(context.Background(), ClusterScopeParams{
		Client: c, Cluster: capiCluster(), OTCCluster: oc, OTCClient: injected,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s.OTCClient != injected {
		t.Fatal("expected the injected OTC client to be used as-is")
	}
}
