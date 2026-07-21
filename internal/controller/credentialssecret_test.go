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
	"context"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

func credentialsScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, infrav1.AddToScheme} {
		if err := add(s); err != nil {
			t.Fatalf("add to scheme: %v", err)
		}
	}
	return s
}

func clusterReferencingSecret(name, secretName string) *infrav1.OTCCluster {
	c := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}}
	if secretName != "" {
		c.Spec.IdentityRef = &infrav1.OTCIdentityReference{Name: secretName}
	}
	return c
}

func credentialsSecret(finalizers ...string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name:       "otc-credentials",
		Namespace:  "default",
		Finalizers: finalizers,
	}}
}

func secretFinalizers(t *testing.T, c ctrlclient.Client) []string {
	t.Helper()
	got := &corev1.Secret{}
	if err := c.Get(context.Background(), ctrlclient.ObjectKey{Name: "otc-credentials", Namespace: "default"}, got); err != nil {
		t.Fatalf("get secret: %v", err)
	}
	return got.Finalizers
}

func TestEnsureCredentialsSecretFinalizer(t *testing.T) {
	scheme := credentialsScheme(t)

	t.Run("adds the finalizer and is idempotent", func(t *testing.T) {
		c := ctrlfake.NewClientBuilder().WithScheme(scheme).WithObjects(credentialsSecret()).Build()
		r := &OTCClusterReconciler{Client: c}
		otc := clusterReferencingSecret("c1", "otc-credentials")
		for i := range 2 {
			if err := r.ensureCredentialsSecretFinalizer(context.Background(), otc); err != nil {
				t.Fatalf("call %d: %v", i, err)
			}
		}
		fins := secretFinalizers(t, c)
		if !slices.Contains(fins, credentialsSecretFinalizer) || len(fins) != 1 {
			t.Fatalf("expected exactly the credentials finalizer, got %v", fins)
		}
	})

	t.Run("no identityRef -> no-op", func(t *testing.T) {
		c := ctrlfake.NewClientBuilder().WithScheme(scheme).Build()
		r := &OTCClusterReconciler{Client: c}
		if err := r.ensureCredentialsSecretFinalizer(context.Background(), clusterReferencingSecret("c1", "")); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

func TestReleaseCredentialsSecretFinalizer(t *testing.T) {
	scheme := credentialsScheme(t)

	t.Run("sole referencing cluster -> finalizer removed", func(t *testing.T) {
		otc := clusterReferencingSecret("c1", "otc-credentials")
		c := ctrlfake.NewClientBuilder().WithScheme(scheme).
			WithObjects(credentialsSecret(credentialsSecretFinalizer), otc).Build()
		r := &OTCClusterReconciler{Client: c}
		if err := r.releaseCredentialsSecretFinalizer(context.Background(), otc); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if fins := secretFinalizers(t, c); slices.Contains(fins, credentialsSecretFinalizer) {
			t.Fatalf("expected finalizer removed, got %v", fins)
		}
	})

	t.Run("another cluster still references the secret -> finalizer kept", func(t *testing.T) {
		otc := clusterReferencingSecret("c1", "otc-credentials")
		other := clusterReferencingSecret("c2", "otc-credentials")
		c := ctrlfake.NewClientBuilder().WithScheme(scheme).
			WithObjects(credentialsSecret(credentialsSecretFinalizer), otc, other).Build()
		r := &OTCClusterReconciler{Client: c}
		if err := r.releaseCredentialsSecretFinalizer(context.Background(), otc); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if fins := secretFinalizers(t, c); !slices.Contains(fins, credentialsSecretFinalizer) {
			t.Fatalf("expected finalizer kept while c2 references the secret, got %v", fins)
		}
	})

	t.Run("secret already gone -> no error", func(t *testing.T) {
		otc := clusterReferencingSecret("c1", "otc-credentials")
		c := ctrlfake.NewClientBuilder().WithScheme(scheme).WithObjects(otc).Build()
		r := &OTCClusterReconciler{Client: c}
		if err := r.releaseCredentialsSecretFinalizer(context.Background(), otc); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}
