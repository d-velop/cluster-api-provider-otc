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

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
)

func elbTestClient(srv *httptest.Server) *cloud.Client {
	return &cloud.Client{LoadBalancer: &golangsdk.ServiceClient{
		ProviderClient: &golangsdk.ProviderClient{},
		Endpoint:       srv.URL + "/",
	}}
}

func TestGetLoadBalancerParsesStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ServiceURL("loadbalancers", id) => endpoint + "loadbalancers/" + id
		// With Endpoint = srv.URL + "/", the path is /loadbalancers/lb-1
		if r.URL.Path != "/loadbalancers/lb-1" {
			http.Error(w, "unexpected path: "+r.URL.Path, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"loadbalancer": map[string]any{
				"id":                  "lb-1",
				"provisioning_status": "ACTIVE",
				"vip_address":         "192.168.0.7",
				"vip_port_id":         "port-9",
			},
		})
	}))
	defer srv.Close()

	lb, err := GetLoadBalancer(elbTestClient(srv), "lb-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if lb.ProvisioningStatus != "ACTIVE" || lb.VIPAddress != "192.168.0.7" || lb.VIPPortID != "port-9" {
		t.Fatalf("got %+v", lb)
	}
}

func TestCreateControlPlaneLBRequiresArgs(t *testing.T) {
	tests := []struct {
		name             string
		vpcID            string
		neutronSubnetID  string
		neutronNetworkID string
		eipID            string
		azs              []string
	}{
		{
			name:             "empty vpcID",
			vpcID:            "",
			neutronSubnetID:  "nsubnet",
			neutronNetworkID: "nnet",
			eipID:            "eip",
			azs:              []string{"eu-de-01"},
		},
		{
			name:             "empty neutronSubnetID",
			vpcID:            "vpc",
			neutronSubnetID:  "",
			neutronNetworkID: "nnet",
			eipID:            "eip",
			azs:              []string{"eu-de-01"},
		},
		{
			name:             "empty neutronNetworkID",
			vpcID:            "vpc",
			neutronSubnetID:  "nsubnet",
			neutronNetworkID: "",
			eipID:            "eip",
			azs:              []string{"eu-de-01"},
		},
		{
			name:             "empty eipID",
			vpcID:            "vpc",
			neutronSubnetID:  "nsubnet",
			neutronNetworkID: "nnet",
			eipID:            "",
			azs:              []string{"eu-de-01"},
		},
		{
			name:             "empty azs",
			vpcID:            "vpc",
			neutronSubnetID:  "nsubnet",
			neutronNetworkID: "nnet",
			eipID:            "eip",
			azs:              []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := CreateControlPlaneLB(&cloud.Client{}, "test-lb",
				tt.vpcID, tt.neutronSubnetID, tt.neutronNetworkID, tt.eipID, tt.azs)
			if err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

// The four tests below keep the dedicated (ELB v3) backend's delete-path
// coverage at parity with the shared (v2) backend's
// TestSharedDeleteCascadeOrderAndEndpoints / TestSharedDelete404Tolerant /
// TestSharedDeleteEmptyIDNoOp / TestDeleteSharedLoadBalancerPropagatesError.

func TestDeleteCascadeOrderAndEndpoints(t *testing.T) {
	assertLBDeleteCascadeOrderAndEndpoints(t, elbTestClient,
		DeleteHealthMonitor, DeletePool, DeleteListener, DeleteLoadBalancer,
		[]string{
			"/healthmonitors/mon-1",
			"/pools/pool-1",
			"/listeners/lsn-1",
			"/loadbalancers/lb-1",
		})
}

// assertLBDeleteCascadeOrderAndEndpoints drives one LB backend's four delete
// functions in the exact order reconcileDelete uses (monitor -> pool ->
// listener -> LB) against one fake server, asserting each hits the expected
// endpoint and that the sequence is preserved. Shared by the dedicated (v3)
// and shared (v2) backend tests.
func assertLBDeleteCascadeOrderAndEndpoints(
	t *testing.T,
	newClient func(*httptest.Server) *cloud.Client,
	deleteMonitor, deletePool, deleteListener, deleteLB func(*cloud.Client, string) error,
	want []string,
) {
	t.Helper()
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			http.Error(w, "unexpected method "+r.Method, http.StatusBadRequest)
			return
		}
		calls = append(calls, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	c := newClient(srv)

	if err := deleteMonitor(c, "mon-1"); err != nil {
		t.Fatalf("delete monitor: %v", err)
	}
	if err := deletePool(c, "pool-1"); err != nil {
		t.Fatalf("delete pool: %v", err)
	}
	if err := deleteListener(c, "lsn-1"); err != nil {
		t.Fatalf("delete listener: %v", err)
	}
	if err := deleteLB(c, "lb-1"); err != nil {
		t.Fatalf("delete lb: %v", err)
	}

	if len(calls) != len(want) {
		t.Fatalf("expected %d DELETEs, got %d: %v", len(want), len(calls), calls)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("cascade step %d: expected DELETE %s, got %s (full order: %v)", i, want[i], calls[i], calls)
		}
	}
}

// TestDelete404Tolerant proves every child delete swallows a 404, mirroring
// TestSharedDelete404Tolerant: the cascade relies on this so a finalizer
// retry after a partial teardown does not fail on already-gone children.
func TestDelete404Tolerant(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"code":"404"}`, http.StatusNotFound)
	}))
	defer srv.Close()
	c := elbTestClient(srv)

	if err := DeleteHealthMonitor(c, "mon-1"); err != nil {
		t.Errorf("monitor delete should tolerate 404, got %v", err)
	}
	if err := DeletePool(c, "pool-1"); err != nil {
		t.Errorf("pool delete should tolerate 404, got %v", err)
	}
	if err := DeleteListener(c, "lsn-1"); err != nil {
		t.Errorf("listener delete should tolerate 404, got %v", err)
	}
	if err := DeleteLoadBalancer(c, "lb-1"); err != nil {
		t.Errorf("lb delete should tolerate 404, got %v", err)
	}
	if err := DeregisterPoolMember(c, "pool-1", "mem-1"); err != nil {
		t.Errorf("member delete should tolerate 404, got %v", err)
	}
}

// assertLBDeleteEmptyIDNoOp asserts one LB backend's child-delete primitives
// short-circuit on empty IDs before any API call. reconcileDelete passes
// lb.MonitorID/PoolID/ListenerID which are "" for children never created
// (e.g. LB create failed early); those must be silent no-ops, not requests
// against an empty path. Shared by the dedicated (v3) and shared (v2)
// backend tests.
func assertLBDeleteEmptyIDNoOp(
	t *testing.T,
	newClient func(*httptest.Server) *cloud.Client,
	deleteMonitor, deletePool, deleteListener, deleteLB func(*cloud.Client, string) error,
	deleteMember func(*cloud.Client, string, string) error,
) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("no request expected for empty id, got %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	c := newClient(srv)

	if err := deleteMonitor(c, ""); err != nil {
		t.Errorf("empty monitor id: %v", err)
	}
	if err := deletePool(c, ""); err != nil {
		t.Errorf("empty pool id: %v", err)
	}
	if err := deleteListener(c, ""); err != nil {
		t.Errorf("empty listener id: %v", err)
	}
	if err := deleteLB(c, ""); err != nil {
		t.Errorf("empty lb id: %v", err)
	}
	if err := deleteMember(c, "", "mem-1"); err != nil {
		t.Errorf("empty pool id (member): %v", err)
	}
	if err := deleteMember(c, "pool-1", ""); err != nil {
		t.Errorf("empty member id: %v", err)
	}
}

// TestDeleteEmptyIDNoOp covers the dedicated (ELB v3) backend's empty-id
// guards.
func TestDeleteEmptyIDNoOp(t *testing.T) {
	assertLBDeleteEmptyIDNoOp(t, elbTestClient,
		DeleteHealthMonitor, DeletePool, DeleteListener, DeleteLoadBalancer,
		DeregisterPoolMember)
}

// TestDeleteLoadBalancerPropagatesError mirrors
// TestDeleteSharedLoadBalancerPropagatesError: a non-404 failure must surface
// as an error since reconcileDelete treats the LB delete as fatal (a leaked
// LB pins the control-plane EIP).
func TestDeleteLoadBalancerPropagatesError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"code":"LB.0409","message":"in use"}`, http.StatusConflict)
	}))
	defer srv.Close()

	if err := DeleteLoadBalancer(elbTestClient(srv), "lb-1"); err == nil {
		t.Fatal("expected non-404 error to propagate, got nil")
	}
}
