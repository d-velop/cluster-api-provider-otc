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

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
)

func elbTestClient(srv *httptest.Server) *cloud.Client {
	return &cloud.Client{LoadBalancer: &golangsdk.ServiceClient{
		ProviderClient: &golangsdk.ProviderClient{},
		Endpoint:       srv.URL + "/",
	}}
}

// dedicatedBackend binds the dedicated (ELB v3) backend to the fake server.
func dedicatedBackend(srv *httptest.Server) lbBackend {
	return backendForType(elbTestClient(srv), infrav1.LoadBalancerTypeDedicated)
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

	lb, err := dedicatedBackend(srv).get("lb-1")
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
			_, err := dedicatedV3Backend{}.create(lbCreateParams{
				Name: "test-lb", VPCID: tt.vpcID, NeutronSubnetID: tt.neutronSubnetID,
				NeutronNetworkID: tt.neutronNetworkID, EIPID: tt.eipID, AvailabilityZones: tt.azs,
			})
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
	assertLBDeleteCascadeOrderAndEndpoints(t, dedicatedBackend,
		[]string{
			"/healthmonitors/mon-1",
			"/pools/pool-1",
			"/listeners/lsn-1",
			"/loadbalancers/lb-1",
		})
}

// assertLBDeleteCascadeOrderAndEndpoints drives one LB backend's four delete
// methods in the exact order lbTeardown uses (monitor -> pool -> listener ->
// LB) against one fake server, asserting each hits the expected endpoint and
// that the sequence is preserved. Shared by the dedicated (v3) and shared
// (v2) backend tests.
func assertLBDeleteCascadeOrderAndEndpoints(
	t *testing.T,
	newBackend func(*httptest.Server) lbBackend,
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
	b := newBackend(srv)

	if err := b.deleteMonitor("mon-1"); err != nil {
		t.Fatalf("delete monitor: %v", err)
	}
	if err := b.deletePool("pool-1"); err != nil {
		t.Fatalf("delete pool: %v", err)
	}
	if err := b.deleteListener("lsn-1"); err != nil {
		t.Fatalf("delete listener: %v", err)
	}
	if err := b.deleteLoadBalancer("lb-1"); err != nil {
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
	assertLBDelete404Tolerant(t, dedicatedBackend(srv))
}

// assertLBDelete404Tolerant proves every delete on one backend swallows a
// 404; the fake server behind b must answer every request with 404.
func assertLBDelete404Tolerant(t *testing.T, b lbBackend) {
	t.Helper()
	if err := b.deleteMonitor("mon-1"); err != nil {
		t.Errorf("monitor delete should tolerate 404, got %v", err)
	}
	if err := b.deletePool("pool-1"); err != nil {
		t.Errorf("pool delete should tolerate 404, got %v", err)
	}
	if err := b.deleteListener("lsn-1"); err != nil {
		t.Errorf("listener delete should tolerate 404, got %v", err)
	}
	if err := b.deleteLoadBalancer("lb-1"); err != nil {
		t.Errorf("lb delete should tolerate 404, got %v", err)
	}
	if err := b.deregisterMember("pool-1", "mem-1"); err != nil {
		t.Errorf("member delete should tolerate 404, got %v", err)
	}
}

// assertLBDeleteEmptyIDNoOp asserts one LB backend's delete methods
// short-circuit on empty IDs before any API call. lbTeardown passes
// lb.MonitorID/PoolID/ListenerID which are "" for children never created
// (e.g. LB create failed early); those must be silent no-ops, not requests
// against an empty path. Shared by the dedicated (v3) and shared (v2)
// backend tests.
func assertLBDeleteEmptyIDNoOp(t *testing.T, newBackend func(*httptest.Server) lbBackend) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("no request expected for empty id, got %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	b := newBackend(srv)

	if err := b.deleteMonitor(""); err != nil {
		t.Errorf("empty monitor id: %v", err)
	}
	if err := b.deletePool(""); err != nil {
		t.Errorf("empty pool id: %v", err)
	}
	if err := b.deleteListener(""); err != nil {
		t.Errorf("empty listener id: %v", err)
	}
	if err := b.deleteLoadBalancer(""); err != nil {
		t.Errorf("empty lb id: %v", err)
	}
	if err := b.deregisterMember("", "mem-1"); err != nil {
		t.Errorf("empty pool id (member): %v", err)
	}
	if err := b.deregisterMember("pool-1", ""); err != nil {
		t.Errorf("empty member id: %v", err)
	}
}

// TestDeleteEmptyIDNoOp covers the dedicated (ELB v3) backend's empty-id
// guards.
func TestDeleteEmptyIDNoOp(t *testing.T) {
	assertLBDeleteEmptyIDNoOp(t, dedicatedBackend)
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

	if err := dedicatedBackend(srv).deleteLoadBalancer("lb-1"); err == nil {
		t.Fatal("expected non-404 error to propagate, got nil")
	}
}

// TestDedicatedFindMember pins the dedicated (ELB v3) member lookup: the
// backend IP goes out as the `address` query filter, and the result is still
// matched client-side so an unfiltered answer cannot adopt the wrong member.
func TestDedicatedFindMember(t *testing.T) {
	var gotAddress []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/pools/pool-1/members" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusNotFound)
			return
		}
		gotAddress = r.URL.Query()["address"]
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"members": []any{
				map[string]any{"id": "mem-other", "address": "10.0.0.9"},
				map[string]any{"id": "mem-1", "address": "10.0.0.5"},
			},
		})
	}))
	defer srv.Close()
	b := dedicatedBackend(srv)

	id, err := b.findMember("pool-1", "10.0.0.5")
	if err != nil {
		t.Fatalf("findMember: %v", err)
	}
	if id != "mem-1" {
		t.Errorf("expected mem-1 (matched by address), got %q", id)
	}
	if len(gotAddress) != 1 || gotAddress[0] != "10.0.0.5" {
		t.Errorf("expected query address=10.0.0.5, got %v", gotAddress)
	}

	id, err = b.findMember("pool-1", "10.0.0.77")
	if err != nil {
		t.Fatalf("findMember (no match): %v", err)
	}
	if id != "" {
		t.Errorf("expected no member for an unregistered address, got %q", id)
	}
}

// TestDedicatedFindMemberGuardsAndErrors covers the two non-happy paths: an
// empty pool ID or address is a silent miss without any API call (the pool
// may not exist yet), and a list failure surfaces instead of reading as "no
// member" — which would make the caller register a duplicate.
func TestDedicatedFindMemberGuardsAndErrors(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		http.Error(w, `{"code":"ELB.0500"}`, http.StatusInternalServerError)
	}))
	defer srv.Close()
	b := dedicatedBackend(srv)

	for _, tc := range []struct{ poolID, address string }{{"", "10.0.0.5"}, {"pool-1", ""}} {
		id, err := b.findMember(tc.poolID, tc.address)
		if err != nil || id != "" {
			t.Errorf("findMember(%q, %q): expected silent miss, got id=%q err=%v", tc.poolID, tc.address, id, err)
		}
	}
	if requests != 0 {
		t.Fatalf("expected no API call for empty arguments, got %d", requests)
	}

	if _, err := b.findMember("pool-1", "10.0.0.5"); err == nil {
		t.Fatal("expected a list failure to propagate, got nil")
	}
}

// TestDedicatedRegisterMember pins the dedicated (ELB v3) member create: the
// node is registered on the control-plane port with the subnet's neutron
// subnet ID sent as subnet_cidr_id, and the new member's ID is returned.
func TestDedicatedRegisterMember(t *testing.T) {
	var body struct {
		Member struct {
			Address      string `json:"address"`
			ProtocolPort int    `json:"protocol_port"`
			SubnetCidrID string `json:"subnet_cidr_id"`
		} `json:"member"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/pools/pool-1/members" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected", http.StatusNotFound)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"member": map[string]any{"id": "mem-1", "address": "10.0.0.5"},
		})
	}))
	defer srv.Close()

	id, err := dedicatedBackend(srv).registerMember("pool-1", "10.0.0.5", "neutron-sub-1")
	if err != nil {
		t.Fatalf("registerMember: %v", err)
	}
	if id != "mem-1" {
		t.Errorf("expected member id mem-1, got %q", id)
	}
	if body.Member.Address != "10.0.0.5" {
		t.Errorf("expected address 10.0.0.5, got %q", body.Member.Address)
	}
	if body.Member.ProtocolPort != controlPlanePort {
		t.Errorf("expected protocol_port %d, got %d", controlPlanePort, body.Member.ProtocolPort)
	}
	if body.Member.SubnetCidrID != "neutron-sub-1" {
		t.Errorf("expected subnet_cidr_id neutron-sub-1, got %q", body.Member.SubnetCidrID)
	}
}

// TestDedicatedRegisterMemberGuardsAndErrors covers the non-happy paths: an
// empty pool ID or address is rejected before any API call, and a create
// failure surfaces as an error.
func TestDedicatedRegisterMemberGuardsAndErrors(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		http.Error(w, `{"code":"ELB.8905","message":"quota exceeded"}`, http.StatusConflict)
	}))
	defer srv.Close()
	b := dedicatedBackend(srv)

	for _, tc := range []struct{ poolID, address string }{{"", "10.0.0.5"}, {"pool-1", ""}} {
		if _, err := b.registerMember(tc.poolID, tc.address, "neutron-sub-1"); err == nil {
			t.Errorf("registerMember(%q, %q): expected an error for empty arguments", tc.poolID, tc.address)
		}
	}
	if requests != 0 {
		t.Fatalf("expected no API call for empty arguments, got %d", requests)
	}

	if _, err := b.registerMember("pool-1", "10.0.0.5", "neutron-sub-1"); err == nil {
		t.Fatal("expected a create failure to propagate, got nil")
	}
}
