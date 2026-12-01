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

package compute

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

	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
)

// computeTestScheme registers the types the fake mgmt client needs for the
// Service tests (OTCMachine + its status subresource, plus Machine/Cluster
// referenced by MachineScope).
// mustMachineScope builds a persisting MachineScope through the constructor
// (params.OTCClient replaces authentication) and fails the test on error.
func mustMachineScope(t *testing.T, params scope.MachineScopeParams) *scope.MachineScope {
	t.Helper()
	ms, err := scope.NewMachineScope(context.Background(), params)
	if err != nil {
		t.Fatalf("NewMachineScope: %v", err)
	}
	return ms
}

func computeTestScheme(t *testing.T) *runtime.Scheme {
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

// networkV1TestClient builds a ServiceClient pointed at the fake server with
// the project-ID prefix the v1 VPC/EIP/subnet APIs require (mirrors
// networking.networkV1Client).
func networkV1TestClient(srvURL string) *golangsdk.ServiceClient {
	return &golangsdk.ServiceClient{
		ProviderClient: &golangsdk.ProviderClient{ProjectID: "pid"},
		Endpoint:       srvURL + "/",
	}
}

// elbV2TestClient builds a ServiceClient pointed at the fake server for the
// shared Neutron LBaaS v2 API (mirrors networking.elbV2TestClient).
func elbV2TestClient(srvURL string) *golangsdk.ServiceClient {
	return &golangsdk.ServiceClient{
		ProviderClient: &golangsdk.ProviderClient{},
		Endpoint:       srvURL + "/",
	}
}

// TestEnsureMachineFIPAdoptsExisting proves that when an EIP with the
// deterministic "<machine>-fip" name already exists in OTC, EnsureMachineFIP
// adopts it instead of allocating a new one (closes the read-cache race that
// can otherwise burn duplicate EIPs).
func TestEnsureMachineFIPAdoptsExisting(t *testing.T) {
	const machineName = "m1"
	const eipName = machineName + "-fip"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/pid/publicips":
			if r.URL.Query().Get("marker") != "" {
				_ = json.NewEncoder(w).Encode(map[string]any{"publicips": []any{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"publicips": []any{
				map[string]any{"id": "eip-1", "public_ip_address": "9.9.9.9", "alias": eipName},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/pid/publicips/eip-1":
			_ = json.NewEncoder(w).Encode(map[string]any{"publicip": map[string]any{
				"id": "eip-1", "public_ip_address": "9.9.9.9", "port_id": "port-1",
			}})
		case r.Method == http.MethodPost:
			t.Fatalf("unexpected POST %s: adopting an existing FIP must not allocate a new one", r.URL.Path)
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	scheme := computeTestScheme(t)
	otcMachine := &infrav1.OTCMachine{ObjectMeta: metav1.ObjectMeta{Name: machineName, Namespace: "default"}}
	c := ctrlfake.NewClientBuilder().WithScheme(scheme).WithObjects(otcMachine).WithStatusSubresource(otcMachine).Build()
	machineScope := mustMachineScope(t, scope.MachineScopeParams{
		Client:     c,
		Cluster:    &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		Machine:    &clusterv1.Machine{ObjectMeta: metav1.ObjectMeta{Name: machineName, Namespace: "default"}},
		OTCCluster: &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		OTCMachine: otcMachine,
		OTCClient:  &cloud.Client{NetworkV1: networkV1TestClient(srv.URL)},
	})
	svc := NewService(machineScope, nil)

	fip, err := svc.EnsureMachineFIP(context.Background(), "port-1")
	if err != nil {
		t.Fatalf("EnsureMachineFIP: %v", err)
	}
	if fip.ID != "eip-1" || fip.Address != "9.9.9.9" {
		t.Fatalf("expected adopted FIP eip-1/9.9.9.9, got %+v", fip)
	}

	got := &infrav1.OTCMachine{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: machineName}, got); err != nil {
		t.Fatal(err)
	}
	if got.Status.FloatingIP == nil || got.Status.FloatingIP.ID != "eip-1" {
		t.Fatalf("expected the adopted FIP to be persisted to the mgmt server, got %+v", got.Status.FloatingIP)
	}
}

// TestEnsureControlPlaneLBMemberIdempotent covers the shared-LB (Neutron
// LBaaS v2) backend: when a pool member for this node's address already
// exists, EnsureControlPlaneLBMember must not re-register it, and must
// persist the recovered member ID to Status.PoolMemberID.
func TestEnsureControlPlaneLBMemberIdempotent(t *testing.T) {
	const poolID = "pool-1"
	const memberAddr = "10.0.0.5"
	const memberID = "member-1"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/pid/subnets":
			_ = json.NewEncoder(w).Encode(map[string]any{"subnets": []any{
				map[string]any{
					"id": "sub-1", "vpc_id": "vpc-1",
					"neutron_network_id": "net-1", "neutron_subnet_id": "nsub-1",
				},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/lbaas/pools/"+poolID+"/members":
			_ = json.NewEncoder(w).Encode(map[string]any{"members": []any{
				map[string]any{"id": memberID, "address": memberAddr},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/lbaas/pools/"+poolID+"/members":
			t.Fatalf("unexpected POST %s: an existing pool member must not be re-registered", r.URL.Path)
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	scheme := computeTestScheme(t)
	otcMachine := &infrav1.OTCMachine{ObjectMeta: metav1.ObjectMeta{Name: "cp1", Namespace: "default"}}
	otcCluster := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
	otcCluster.Status.Network.VPCID = "vpc-1"
	otcCluster.Status.Network.Subnets = []infrav1.SubnetSpec{{ID: "sub-1", CIDR: "10.0.0.0/24"}}
	otcCluster.Status.Network.ControlPlaneLoadBalancer = &infrav1.LoadBalancerStatus{
		Type: infrav1.LoadBalancerTypeShared, PoolID: poolID,
	}
	c := ctrlfake.NewClientBuilder().WithScheme(scheme).WithObjects(otcMachine).WithStatusSubresource(otcMachine).Build()
	machineScope := mustMachineScope(t, scope.MachineScopeParams{
		Client:     c,
		Cluster:    &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		Machine:    &clusterv1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "cp1", Namespace: "default"}},
		OTCCluster: otcCluster,
		OTCMachine: otcMachine,
		OTCClient: &cloud.Client{
			NetworkV1:      networkV1TestClient(srv.URL),
			LoadBalancerV2: elbV2TestClient(srv.URL),
		},
	})
	svc := NewService(machineScope, nil)

	details := &InstanceDetails{ID: "srv-1", Status: "ACTIVE", InternalIPs: []string{memberAddr}}
	if err := svc.EnsureControlPlaneLBMember(context.Background(), details); err != nil {
		t.Fatalf("EnsureControlPlaneLBMember: %v", err)
	}

	if otcMachine.Status.PoolMemberID == nil || *otcMachine.Status.PoolMemberID != memberID {
		t.Fatalf("expected Status.PoolMemberID=%q, got %v", memberID, otcMachine.Status.PoolMemberID)
	}

	got := &infrav1.OTCMachine{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "cp1"}, got); err != nil {
		t.Fatal(err)
	}
	if got.Status.PoolMemberID == nil || *got.Status.PoolMemberID != memberID {
		t.Fatalf("expected the recovered member ID to be persisted to the mgmt server, got %v", got.Status.PoolMemberID)
	}
}
