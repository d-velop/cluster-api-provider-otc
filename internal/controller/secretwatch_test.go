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
	"sort"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

func otcClusterWithIdentity(name, ns, refName string) *infrav1.OTCCluster {
	c := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}}
	if refName != "" {
		c.Spec.IdentityRef = &infrav1.OTCIdentityReference{Name: refName}
	}
	return c
}

func TestSecretToOTCClusters(t *testing.T) {
	scheme := infraScheme(t)
	clusters := []client.Object{
		// same namespace + name -> match
		otcClusterWithIdentity("c-match", "default", "creds"),
		otcClusterWithIdentity("c-match2", "default", "creds"),
		// same secret name but different namespace -> no match (refs are
		// same-namespace by definition)
		otcClusterWithIdentity("c-otherns", "other", "creds"),
		// different secret name -> no match
		otcClusterWithIdentity("c-diffname", "default", "other-creds"),
		// no IdentityRef -> skipped
		otcClusterWithIdentity("c-noref", "default", ""),
	}
	c := ctrlfake.NewClientBuilder().WithScheme(scheme).WithObjects(clusters...).Build()
	r := &OTCClusterReconciler{Client: c}

	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "creds", Namespace: "default"}}
	reqs := r.secretToOTCClusters(context.Background(), secret)

	got := make([]string, 0, len(reqs))
	for _, req := range reqs {
		got = append(got, req.Namespace+"/"+req.Name)
	}
	sort.Strings(got)
	want := []string{"default/c-match", "default/c-match2"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("secretToOTCClusters(creds@default) = %v, want %v", got, want)
	}
}

func TestSecretToOTCClustersNonSecret(t *testing.T) {
	r := &OTCClusterReconciler{Client: ctrlfake.NewClientBuilder().WithScheme(infraScheme(t)).Build()}
	// A non-Secret object must map to nothing (no panic).
	if reqs := r.secretToOTCClusters(context.Background(), &infrav1.OTCCluster{}); reqs != nil {
		t.Fatalf("expected nil for non-Secret object, got %v", reqs)
	}
}
