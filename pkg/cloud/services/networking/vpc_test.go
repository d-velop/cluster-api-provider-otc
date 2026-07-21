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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
)

// Fixture endpoints: v1 VPC CRUD and the v2 tag-read for the fixture VPC.
const (
	vpcsPath    = "/pid/vpcs"
	vpcTagsPath = "/pid/vpcs/vpc-1/tags"
)

// vpcClusterScope wires both the v1 (VPC CRUD) and v2 (tags) clients to the
// same test server. Paths: /pid/vpcs... (v1) and /pid/vpcs/<id>/tags... (v2).
func vpcClusterScope(srvURL string) *scope.ClusterScope {
	svc := func() *golangsdk.ServiceClient {
		return &golangsdk.ServiceClient{
			ProviderClient: &golangsdk.ProviderClient{ProjectID: "pid"},
			Endpoint:       srvURL + "/",
		}
	}
	return &scope.ClusterScope{
		Cluster:    &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		OTCCluster: &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		OTCClient:  &cloud.Client{NetworkV1: svc(), Network: svc()},
	}
}

func TestReconcileVPCTagsCreatedVPC(t *testing.T) {
	// Every VPC this provider creates carries an ownership tag; the delete
	// path only removes tagged VPCs, so an adopted pre-existing user VPC can
	// never be destroyed at teardown.
	var tagBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == vpcsPath:
			_ = json.NewEncoder(w).Encode(map[string]any{"vpcs": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == vpcsPath:
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"vpc": map[string]any{"id": "vpc-1"}})
		case r.Method == http.MethodPost && r.URL.Path == "/pid/vpcs/vpc-1/tags/action":
			_ = json.NewDecoder(r.Body).Decode(&tagBody)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	id, err := ReconcileVPC(vpcClusterScope(srv.URL))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if id != "vpc-1" {
		t.Fatalf("expected vpc-1, got %q", id)
	}
	if tagBody == nil {
		t.Fatal("expected the created VPC to be tagged as owned")
	}
	tagList, _ := tagBody["tags"].([]any)
	if tagBody["action"] != "create" || len(tagList) != 1 {
		t.Fatalf("unexpected tag action body: %v", tagBody)
	}
	tag, _ := tagList[0].(map[string]any)
	if tag["key"] != ownedTagKey || tag["value"] != "default.c1" {
		t.Fatalf("unexpected ownership tag: %v", tag)
	}
}

func TestDeleteVPCGuardedByOwnershipTag(t *testing.T) {
	t.Run("owned VPC is deleted", func(t *testing.T) {
		deleted := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == vpcTagsPath:
				_ = json.NewEncoder(w).Encode(map[string]any{"tags": []map[string]any{
					{"key": ownedTagKey, "value": "default.c1"},
				}})
			case r.Method == http.MethodDelete && r.URL.Path == "/pid/vpcs/vpc-1":
				deleted = true
				w.WriteHeader(http.StatusNoContent)
			default:
				http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
			}
		}))
		defer srv.Close()

		if err := DeleteVPC(vpcClusterScope(srv.URL), "vpc-1"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !deleted {
			t.Fatal("expected the owned VPC to be deleted")
		}
	})

	t.Run("unowned VPC is left in place", func(t *testing.T) {
		// A pre-existing user VPC adopted by name (or a legacy VPC created
		// before tagging) has no ownership tag: teardown must leak it (with a
		// log) rather than destroy it.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == vpcTagsPath:
				_ = json.NewEncoder(w).Encode(map[string]any{"tags": []map[string]any{
					{"key": "team", "value": "platform"},
				}})
			case r.Method == http.MethodDelete:
				t.Error("an unowned VPC must not be deleted")
				w.WriteHeader(http.StatusNoContent)
			default:
				http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
			}
		}))
		defer srv.Close()

		if err := DeleteVPC(vpcClusterScope(srv.URL), "vpc-1"); err != nil {
			t.Fatalf("expected a clean skip for an unowned VPC, got: %v", err)
		}
	})

	t.Run("owned by a different cluster is left in place", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == vpcTagsPath:
				_ = json.NewEncoder(w).Encode(map[string]any{"tags": []map[string]any{
					{"key": ownedTagKey, "value": "other-ns.other-cluster"},
				}})
			case r.Method == http.MethodDelete:
				t.Error("another cluster's VPC must not be deleted")
				w.WriteHeader(http.StatusNoContent)
			default:
				http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
			}
		}))
		defer srv.Close()

		if err := DeleteVPC(vpcClusterScope(srv.URL), "vpc-1"); err != nil {
			t.Fatalf("expected a clean skip, got: %v", err)
		}
	})

	t.Run("VPC already gone", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"code":"VPC.0002","message":"not found"}`, http.StatusNotFound)
		}))
		defer srv.Close()
		if err := DeleteVPC(vpcClusterScope(srv.URL), "vpc-1"); err != nil {
			t.Fatalf("expected nil for an already-deleted VPC, got: %v", err)
		}
	})
}

func TestReconcileVPCAdoptionGuardedByOwnershipTag(t *testing.T) {
	// Adoption by the DERIVED name must require the ownership tag: VPC names
	// are only cluster-qualified ("<cluster>-vpc"), so two same-named clusters
	// in different namespaces of one OTC project would otherwise adopt — and
	// then tear down — each other's infrastructure.
	listAndTags := func(tags []map[string]any, createForbidden bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == vpcsPath:
				_ = json.NewEncoder(w).Encode(map[string]any{"vpcs": []map[string]any{
					{"id": "vpc-1", "name": "c1-vpc"},
				}})
			case r.Method == http.MethodGet && r.URL.Path == vpcTagsPath:
				_ = json.NewEncoder(w).Encode(map[string]any{"tags": tags})
			case r.Method == http.MethodPost && r.URL.Path == vpcsPath:
				if createForbidden {
					t.Error("must not create a VPC while a same-name VPC exists")
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"vpc": map[string]any{"id": "vpc-new"}})
			case r.Method == http.MethodPost && r.URL.Path == "/pid/vpcs/vpc-new/tags/action":
				w.WriteHeader(http.StatusNoContent)
			default:
				http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
			}
		}
	}

	t.Run("owned same-name VPC is adopted", func(t *testing.T) {
		srv := httptest.NewServer(listAndTags([]map[string]any{
			{"key": ownedTagKey, "value": "default.c1"},
		}, true))
		defer srv.Close()

		id, err := ReconcileVPC(vpcClusterScope(srv.URL))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if id != "vpc-1" {
			t.Fatalf("expected the owned VPC to be adopted, got %q", id)
		}
	})

	t.Run("untagged same-name VPC fails loud instead of adopting", func(t *testing.T) {
		srv := httptest.NewServer(listAndTags([]map[string]any{
			{"key": "team", "value": "platform"},
		}, true))
		defer srv.Close()

		_, err := ReconcileVPC(vpcClusterScope(srv.URL))
		if err == nil {
			t.Fatal("expected an error for an untagged same-name VPC")
		}
	})

	t.Run("same-name VPC owned by another cluster fails loud", func(t *testing.T) {
		srv := httptest.NewServer(listAndTags([]map[string]any{
			{"key": ownedTagKey, "value": "other-ns.c1"},
		}, true))
		defer srv.Close()

		_, err := ReconcileVPC(vpcClusterScope(srv.URL))
		if err == nil {
			t.Fatal("expected an error for a VPC owned by another cluster")
		}
	})

	t.Run("explicit spec name adopts without a tag (BYO)", func(t *testing.T) {
		// A user-provided spec.network.vpc.name is explicit intent to use that
		// VPC; the delete path's tag guard keeps it safe at teardown.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == vpcsPath:
				_ = json.NewEncoder(w).Encode(map[string]any{"vpcs": []map[string]any{
					{"id": "vpc-byo", "name": "byo-vpc"},
				}})
			default:
				http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
			}
		}))
		defer srv.Close()

		cs := vpcClusterScope(srv.URL)
		cs.OTCCluster.Spec.Network.VPC.Name = "byo-vpc"
		id, err := ReconcileVPC(cs)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if id != "vpc-byo" {
			t.Fatalf("expected the explicitly named VPC to be adopted, got %q", id)
		}
	})
}
