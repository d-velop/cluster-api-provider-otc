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
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"k8s.io/client-go/tools/record"
)

// externallyManagedFixture wires an OTCCluster carrying the CAPI managed-by
// annotation, owned by a Cluster. No identityRef: any code path that tries to
// build an OTC client (i.e. anything past the externally-managed gate on the
// normal path) would flow into scope creation and be visible in the result.
func externallyManagedFixture(t *testing.T, deleting bool) (*OTCClusterReconciler, *infrav1.OTCCluster) {
	t.Helper()
	otcCluster := &infrav1.OTCCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "ext1", Namespace: "default",
			Annotations: map[string]string{clusterv1.ManagedByAnnotation: "external-system"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: clusterv1.GroupVersion.String(), Kind: "Cluster", Name: "ext1", UID: "uid-1",
			}},
		},
		Spec: infrav1.OTCClusterSpec{Region: "eu-de"},
	}
	if deleting {
		now := metav1.Now()
		otcCluster.DeletionTimestamp = &now
		otcCluster.Finalizers = []string{otcClusterFinalizer}
	}
	cluster := &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "ext1", Namespace: "default"}}
	c := ctrlfake.NewClientBuilder().WithScheme(ccmConfigScheme(t)).
		WithObjects(otcCluster, cluster).WithStatusSubresource(otcCluster).Build()
	return &OTCClusterReconciler{Client: c, Recorder: record.NewFakeRecorder(24)}, otcCluster
}

// TestExternallyManagedSkipsReconcile: a labeled OTCCluster must be left
// completely alone — no finalizer added, no status flip, no error.
func TestExternallyManagedSkipsReconcile(t *testing.T) {
	r, otcCluster := externallyManagedFixture(t, false)
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(otcCluster)}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &infrav1.OTCCluster{}
	if err := r.Get(context.Background(), client.ObjectKeyFromObject(otcCluster), got); err != nil {
		t.Fatal(err)
	}
	if len(got.Finalizers) != 0 {
		t.Errorf("finalizers = %v, want none on an externally managed OTCCluster", got.Finalizers)
	}
	if got.Status.Ready {
		t.Error("Ready must not be set by this controller for externally managed infra")
	}
}

// TestExternallyManagedDeleteReleasesFinalizerWithoutTeardown: deletion must
// release our finalizer WITHOUT any cloud teardown (the fixture has no OTC
// client — a teardown attempt would nil-panic or error loudly).
func TestExternallyManagedDeleteReleasesFinalizerWithoutTeardown(t *testing.T) {
	r, otcCluster := externallyManagedFixture(t, true)
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(otcCluster)}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &infrav1.OTCCluster{}
	err := r.Get(context.Background(), client.ObjectKeyFromObject(otcCluster), got)
	if err == nil {
		t.Fatalf("expected the OTCCluster to be gone after finalizer release, still present with finalizers %v", got.Finalizers)
	}
}
