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
	"strings"
	"testing"

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
)

func elbV2TestClient(srv *httptest.Server) *cloud.Client {
	return &cloud.Client{LoadBalancerV2: &golangsdk.ServiceClient{
		ProviderClient: &golangsdk.ProviderClient{},
		Endpoint:       srv.URL + "/",
	}}
}

func TestCreateSharedControlPlaneLB(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// v2 rootURL = ServiceURL("lbaas", "loadbalancers") => /lbaas/loadbalancers
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/lbaas/loadbalancers") {
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusNotFound)
			return
		}
		var body map[string]map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["loadbalancer"]["vip_subnet_id"] != "nsubnet" {
			http.Error(w, "missing vip_subnet_id", http.StatusBadRequest)
			return
		}
		if _, hasGuaranteed := body["loadbalancer"]["guaranteed"]; hasGuaranteed {
			http.Error(w, "guaranteed must not be sent to v2", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"loadbalancer": map[string]any{
				"id":                  "lb-shared-1",
				"provisioning_status": "PENDING_CREATE",
				"vip_address":         "192.168.0.9",
				"vip_port_id":         "port-shared-1",
			},
		})
	}))
	defer srv.Close()

	lb, err := CreateSharedControlPlaneLB(elbV2TestClient(srv), "test-cp", "nsubnet")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if lb.ID != "lb-shared-1" || lb.VIPPortID != "port-shared-1" {
		t.Fatalf("got %+v", lb)
	}
}

func TestCreateSharedControlPlaneLBRequiresArgs(t *testing.T) {
	if _, err := CreateSharedControlPlaneLB(&cloud.Client{}, "n", ""); err == nil {
		t.Fatal("expected error on empty neutronSubnetID")
	}
	if _, err := CreateSharedControlPlaneLB(&cloud.Client{}, "", "nsubnet"); err == nil {
		t.Fatal("expected error on empty name")
	}
}

func TestCreateSharedListenerPostsToV2(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/lbaas/listeners") {
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusNotFound)
			return
		}
		var body map[string]map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["listener"]["protocol"] != "TCP" || body["listener"]["loadbalancer_id"] != "lb-shared-1" {
			http.Error(w, "bad listener opts", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"listener": map[string]any{"id": "lsn-1", "protocol_port": 6443},
		})
	}))
	defer srv.Close()

	id, err := CreateSharedListener(elbV2TestClient(srv), "lb-shared-1", "test-cp")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if id != "lsn-1" {
		t.Fatalf("got %q", id)
	}
}

// TestSharedDeleteCascadeOrderAndEndpoints drives the four shared-LB delete
// functions in the teardown order against one fake server, asserting each
// hits the correct Neutron LBaaS v2 endpoint; see
// assertLBDeleteCascadeOrderAndEndpoints. This locks the teardown cascade
// that was previously only validated by a live E2E run.
func TestSharedDeleteCascadeOrderAndEndpoints(t *testing.T) {
	assertLBDeleteCascadeOrderAndEndpoints(t, elbV2TestClient,
		DeleteSharedHealthMonitor, DeleteSharedPool, DeleteSharedListener,
		DeleteSharedLoadBalancer,
		[]string{
			"/lbaas/healthmonitors/mon-1",
			"/lbaas/pools/pool-1",
			"/lbaas/listeners/lsn-1",
			"/lbaas/loadbalancers/lb-1",
		})
}

// TestSharedDelete404Tolerant proves every child delete swallows a 404. The
// cascade relies on this: after a partial teardown the finalizer re-runs, and
// children already gone must not fail the retry.
func TestSharedDelete404Tolerant(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"code":"404"}`, http.StatusNotFound)
	}))
	defer srv.Close()
	c := elbV2TestClient(srv)

	if err := DeleteSharedHealthMonitor(c, "mon-1"); err != nil {
		t.Errorf("monitor delete should tolerate 404, got %v", err)
	}
	if err := DeleteSharedPool(c, "pool-1"); err != nil {
		t.Errorf("pool delete should tolerate 404, got %v", err)
	}
	if err := DeleteSharedListener(c, "lsn-1"); err != nil {
		t.Errorf("listener delete should tolerate 404, got %v", err)
	}
	if err := DeleteSharedLoadBalancer(c, "lb-1"); err != nil {
		t.Errorf("lb delete should tolerate 404, got %v", err)
	}
	if err := DeleteSharedPoolMember(c, "pool-1", "mem-1"); err != nil {
		t.Errorf("member delete should tolerate 404, got %v", err)
	}
}

// TestSharedDeleteEmptyIDNoOp covers the shared (v2) backend's empty-id
// guards; see assertLBDeleteEmptyIDNoOp for the contract.
func TestSharedDeleteEmptyIDNoOp(t *testing.T) {
	assertLBDeleteEmptyIDNoOp(t, elbV2TestClient,
		DeleteSharedHealthMonitor, DeleteSharedPool, DeleteSharedListener,
		DeleteSharedLoadBalancer, DeleteSharedPoolMember)
}

// TestDeleteSharedLoadBalancerPropagatesError proves a non-404 failure surfaces
// as an error. reconcileDelete treats the LB delete as fatal (returns it so the
// finalizer retries) precisely because a leaked LB pins the control-plane EIP;
// if this swallowed errors, the retry loop would never trigger.
func TestDeleteSharedLoadBalancerPropagatesError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"code":"LB.0409","message":"in use"}`, http.StatusConflict)
	}))
	defer srv.Close()

	if err := DeleteSharedLoadBalancer(elbV2TestClient(srv), "lb-1"); err == nil {
		t.Fatal("expected non-404 error to propagate, got nil")
	}
}
