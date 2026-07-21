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

package networking

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
)

// serviceTestScheme registers the types the fake mgmt client needs for the
// Service tests (OTCCluster + its status subresource, plus the owning
// Cluster type referenced by ClusterScope).
func serviceTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := infrav1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := clusterv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

// networkV1Client builds a ServiceClient pointed at the fake server with the
// project-ID prefix the v1 VPC/EIP/subnet APIs require.
func networkV1Client(srvURL string) *golangsdk.ServiceClient {
	return &golangsdk.ServiceClient{
		ProviderClient: &golangsdk.ProviderClient{ProjectID: "pid"},
		Endpoint:       srvURL + "/",
	}
}

func TestReconcileControlPlaneFIPAdoptsBeforeAllocating(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/pid/publicips":
			// EIP list uses marker-based pagination: a page with a "marker" query
			// param is the follow-up request the SDK issues after any non-empty
			// page, and must come back empty or the pager loops forever.
			if r.URL.Query().Get("marker") != "" {
				_ = json.NewEncoder(w).Encode(map[string]any{"publicips": []any{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"publicips": []any{
				map[string]any{"id": "eip-cp-1", "public_ip_address": "9.9.9.9", "alias": "default-c1-cp"},
			}})
		case r.Method == http.MethodPost:
			t.Fatalf("unexpected POST %s: adopting an existing EIP must not allocate a new one", r.URL.Path)
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	scheme := serviceTestScheme(t)
	otc := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
	c := ctrlfake.NewClientBuilder().WithScheme(scheme).WithObjects(otc).WithStatusSubresource(otc).Build()
	clusterScope := &scope.ClusterScope{
		Client:     c,
		Cluster:    &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		OTCCluster: otc,
		OTCClient:  &cloud.Client{NetworkV1: networkV1Client(srv.URL)},
	}
	svc := NewService(clusterScope, nil)

	if err := svc.ReconcileControlPlaneFIP(context.Background()); err != nil {
		t.Fatalf("ReconcileControlPlaneFIP: %v", err)
	}

	if otc.Status.Network.ControlPlaneFIP == nil ||
		otc.Status.Network.ControlPlaneFIP.ID != "eip-cp-1" ||
		otc.Status.Network.ControlPlaneFIP.Address != "9.9.9.9" {
		t.Fatalf("expected adopted FIP eip-cp-1/9.9.9.9, got %+v", otc.Status.Network.ControlPlaneFIP)
	}

	got := &infrav1.OTCCluster{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "c1"}, got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Network.ControlPlaneFIP == nil || got.Status.Network.ControlPlaneFIP.ID != "eip-cp-1" {
		t.Fatalf("expected the adopted FIP to be persisted to the mgmt server, got %+v", got.Status.Network.ControlPlaneFIP)
	}
}
