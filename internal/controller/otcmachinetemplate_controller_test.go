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
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/services/compute"
)

// capacityFixture wires a template (optionally owned by a Cluster whose
// infrastructureRef points at an OTCCluster without identityRef, so no OTC
// auth is attempted) plus a reconciler with a stubbed flavor lookup.
func capacityFixture(t *testing.T, owned bool, stub func(string) (compute.FlavorCapacity, error)) (*OTCMachineTemplateReconciler, *infrav1.OTCMachineTemplate) {
	t.Helper()
	tmpl := &infrav1.OTCMachineTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "tmpl-1", Namespace: "default"},
		Spec: infrav1.OTCMachineTemplateSpec{
			Template: infrav1.OTCMachineTemplateResource{
				Spec: infrav1.OTCMachineSpec{Flavor: "c3.large.2"},
			},
		},
	}
	objs := []client.Object{tmpl}
	if owned {
		cluster := &clusterv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"},
			Spec: clusterv1.ClusterSpec{
				InfrastructureRef: clusterv1.ContractVersionedObjectReference{
					APIGroup: infrav1.GroupVersion.Group, Kind: "OTCCluster", Name: "c1",
				},
			},
		}
		otcCluster := &infrav1.OTCCluster{
			ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"},
			Spec:       infrav1.OTCClusterSpec{Region: "eu-de"},
		}
		tmpl.OwnerReferences = []metav1.OwnerReference{{
			APIVersion: clusterv1.GroupVersion.String(), Kind: "Cluster", Name: "c1", UID: "uid-1",
		}}
		objs = append(objs, cluster, otcCluster)
	}
	c := ctrlfake.NewClientBuilder().WithScheme(ccmConfigScheme(t)).
		WithObjects(objs...).WithStatusSubresource(&infrav1.OTCMachineTemplate{}).Build()
	r := &OTCMachineTemplateReconciler{
		Client: c,
		flavorCapacityFor: func(_ *scope.ClusterScope, flavor string) (compute.FlavorCapacity, error) {
			return stub(flavor)
		},
	}
	return r, tmpl
}

func TestMachineTemplateCapacityResolved(t *testing.T) {
	r, tmpl := capacityFixture(t, true, func(flavor string) (compute.FlavorCapacity, error) {
		if flavor != "c3.large.2" {
			t.Errorf("flavor lookup got %q, want c3.large.2", flavor)
		}
		return compute.FlavorCapacity{VCPUs: 2, RAMMiB: 4096}, nil
	})
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(tmpl)}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &infrav1.OTCMachineTemplate{}
	if err := r.Get(context.Background(), client.ObjectKeyFromObject(tmpl), got); err != nil {
		t.Fatal(err)
	}
	if cpu := got.Status.Capacity.Cpu().Value(); cpu != 2 {
		t.Errorf("capacity cpu = %d, want 2", cpu)
	}
	if mem := got.Status.Capacity.Memory().Value(); mem != 4096*1024*1024 {
		t.Errorf("capacity memory = %d, want %d", mem, 4096*1024*1024)
	}
}

func TestMachineTemplateCapacitySkipsWithoutOwnerCluster(t *testing.T) {
	called := false
	r, tmpl := capacityFixture(t, false, func(string) (compute.FlavorCapacity, error) {
		called = true
		return compute.FlavorCapacity{}, nil
	})
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(tmpl)}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if called {
		t.Error("flavor lookup must not run without an owner Cluster")
	}
	got := &infrav1.OTCMachineTemplate{}
	if err := r.Get(context.Background(), client.ObjectKeyFromObject(tmpl), got); err != nil {
		t.Fatal(err)
	}
	if len(got.Status.Capacity) != 0 {
		t.Errorf("capacity = %v, want empty", got.Status.Capacity)
	}
}

func TestMachineTemplateCapacityShortCircuitsWhenSet(t *testing.T) {
	called := false
	r, tmpl := capacityFixture(t, true, func(string) (compute.FlavorCapacity, error) {
		called = true
		return compute.FlavorCapacity{VCPUs: 2, RAMMiB: 4096}, nil
	})
	// First pass resolves; second pass must not call the stub again.
	key := client.ObjectKeyFromObject(tmpl)
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	called = false
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	if called {
		t.Error("flavor lookup must not run once capacity is set")
	}
}
