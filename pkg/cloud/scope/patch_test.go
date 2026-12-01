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
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
)

// clientKey builds the ObjectKey used to re-fetch an object after a patch.
func clientKey(ns, name string) client.ObjectKey {
	return client.ObjectKey{Namespace: ns, Name: name}
}

func TestClusterScopePatchObjectPersistsSpecAndStatus(t *testing.T) {
	s := runtime.NewScheme()
	if err := infrav1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := clusterv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	oc := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "default"}}
	cl := ctrlfake.NewClientBuilder().WithScheme(s).WithObjects(oc).WithStatusSubresource(oc).Build()
	cs, err := NewClusterScope(context.Background(), ClusterScopeParams{
		Client: cl, Cluster: capiCluster(), OTCCluster: oc, OTCClient: &cloud.Client{},
	})
	if err != nil {
		t.Fatalf("NewClusterScope: %v", err)
	}

	oc.Status.Network.VPCID = "vpc-1"
	oc.Spec.ControlPlaneEndpoint = infrav1.APIEndpoint{Host: "1.2.3.4", Port: 6443}
	if err := cs.PatchObject(context.Background()); err != nil {
		t.Fatalf("PatchObject: %v", err)
	}
	// Second mutation against the refreshed baseline must also persist.
	oc.Status.Network.NATGateway = &infrav1.NATGatewayStatus{ID: "nat-1"}
	if err := cs.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got := &infrav1.OTCCluster{}
	if err := cl.Get(context.Background(), clientKey("default", "c"), got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Network.VPCID != "vpc-1" || got.Spec.ControlPlaneEndpoint.Host != "1.2.3.4" {
		t.Errorf("first patch lost: %+v", got)
	}
	if got.Status.Network.NATGateway == nil || got.Status.Network.NATGateway.ID != "nat-1" {
		t.Errorf("second patch lost: %+v", got.Status.Network)
	}
}

func TestMachineScopePatchObjectPersistsSpecAndStatus(t *testing.T) {
	s := runtime.NewScheme()
	if err := infrav1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := clusterv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	om := &infrav1.OTCMachine{ObjectMeta: metav1.ObjectMeta{Name: "m", Namespace: "default"}}
	cl := ctrlfake.NewClientBuilder().WithScheme(s).WithObjects(om).WithStatusSubresource(om).Build()
	ms, err := NewMachineScope(context.Background(), MachineScopeParams{
		Client:     cl,
		Cluster:    capiCluster(),
		Machine:    &clusterv1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "m", Namespace: "default"}},
		OTCCluster: otcClusterWithIdentity(""),
		OTCMachine: om,
		OTCClient:  &cloud.Client{},
	})
	if err != nil {
		t.Fatalf("NewMachineScope: %v", err)
	}

	jobID := "job-1"
	om.Status.JobID = &jobID
	providerID := "otc:///instance-1"
	om.Spec.ProviderID = &providerID
	if err := ms.PatchObject(context.Background()); err != nil {
		t.Fatalf("PatchObject: %v", err)
	}
	// Second mutation against the refreshed baseline must also persist.
	om.Status.Ready = true
	if err := ms.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got := &infrav1.OTCMachine{}
	if err := cl.Get(context.Background(), clientKey("default", "m"), got); err != nil {
		t.Fatal(err)
	}
	jobOK := got.Status.JobID != nil && *got.Status.JobID == "job-1"
	providerOK := got.Spec.ProviderID != nil && *got.Spec.ProviderID == "otc:///instance-1"
	if !jobOK || !providerOK {
		t.Errorf("first patch lost: %+v", got)
	}
	if !got.Status.Ready {
		t.Errorf("second patch lost: %+v", got.Status)
	}
}

// TestStructLiteralScopeCannotPatch pins the contract patch.go documents: a
// scope assembled without its constructor has no diff baseline and must
// refuse to persist rather than silently patching nothing.
func TestStructLiteralScopeCannotPatch(t *testing.T) {
	cs := &ClusterScope{OTCCluster: &infrav1.OTCCluster{}}
	if err := cs.PatchObject(context.Background()); !errors.Is(err, errNoPatchHelper) {
		t.Fatalf("expected errNoPatchHelper, got %v", err)
	}
	if err := cs.Close(context.Background()); !errors.Is(err, errNoPatchHelper) {
		t.Fatalf("expected errNoPatchHelper, got %v", err)
	}
}
