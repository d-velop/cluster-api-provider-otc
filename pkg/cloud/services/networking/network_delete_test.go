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
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
)

const (
	natGatewayDeletePath = "/nat_gateways/nat-1"
	snatRuleDeletePath   = "/snat_rules/snat-1"
)

// deleteTestClusterScope wires a ClusterScope for the DeleteNetwork tests: all
// four client fields the teardown touches (NetworkV1 for VPC/subnet/EIP, Network
// for security-groups + VPC tags, NAT for the NAT v2 API, LoadBalancerV2 for the
// shared control-plane LB) point at the same fake OTC server.
func deleteTestClusterScope(t *testing.T, srvURL string, otc *infrav1.OTCCluster) *scope.ClusterScope {
	t.Helper()
	scheme := serviceTestScheme(t)
	c := ctrlfake.NewClientBuilder().WithScheme(scheme).WithObjects(otc).WithStatusSubresource(otc).Build()
	pidClient := func() *golangsdk.ServiceClient {
		return &golangsdk.ServiceClient{ProviderClient: &golangsdk.ProviderClient{ProjectID: "pid"}, Endpoint: srvURL + "/"}
	}
	plainClient := func() *golangsdk.ServiceClient {
		return &golangsdk.ServiceClient{ProviderClient: &golangsdk.ProviderClient{}, Endpoint: srvURL + "/"}
	}
	return &scope.ClusterScope{
		Client:     c,
		Cluster:    &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		OTCCluster: otc,
		OTCClient: &cloud.Client{
			NetworkV1:      pidClient(),
			Network:        pidClient(),
			NAT:            plainClient(),
			LoadBalancerV2: plainClient(),
		},
	}
}

// deleteOrderTestCluster builds the full OTCCluster fixture for
// TestDeleteNetworkOrderAndPolicy: security groups, a NAT gateway with its
// SNAT rule/EIP/gateway-subnet, a shared control-plane LB with all three
// children, one worker subnet, and a control-plane EIP.
func deleteOrderTestCluster() *infrav1.OTCCluster {
	otc := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
	otc.Status.Network.VPCID = lbTestVPCID
	otc.Status.Network.SecurityGroups = []infrav1.SecurityGroupSpec{{ID: "sg-1"}, {ID: "sg-2"}}
	otc.Status.Network.NATGateway = &infrav1.NATGatewayStatus{
		ID:              "nat-1",
		EIP:             &infrav1.FloatingIPStatus{ID: "eip-nat-1", Address: "2.2.2.2"},
		SNATRuleID:      "snat-1",
		GatewaySubnetID: "gw-sub-1",
	}
	otc.Status.Network.ControlPlaneLoadBalancer = &infrav1.LoadBalancerStatus{
		ID: "lb-1", Type: infrav1.LoadBalancerTypeShared,
		ListenerID: "lsn-1", PoolID: "pool-1", MonitorID: "mon-1",
	}
	otc.Status.Network.Subnets = []infrav1.SubnetSpec{{ID: "sub-1", CIDR: "10.0.0.0/24"}}
	otc.Status.Network.ControlPlaneFIP = &infrav1.FloatingIPStatus{ID: "eip-cp-1", Address: "9.9.9.9"}
	return otc
}

// deleteOrderTestServer starts a fake OTC server that succeeds every DELETE
// (and the VPC ownership-tag GET) the full teardown issues for
// deleteOrderTestCluster, recording each request into the returned callLog.
func deleteOrderTestServer(t *testing.T) (*httptest.Server, *callLog) {
	t.Helper()
	calls := &callLog{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.record(r)
		switch {
		case r.URL.Path == "/pid/vpcs/vpc-1/tags" && r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"tags": []map[string]any{
				{"key": ownedTagKey, "value": "default.c1"},
			}})
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	return srv, calls
}

// TestDeleteNetworkOrderAndPolicy drives DeleteNetwork against a fully seeded
// status with every delete succeeding, and asserts the exact request order:
// SGs -> SNAT -> NAT gw -> NAT EIP -> NAT gw subnet -> LB monitor -> pool ->
// listener -> LB -> subnets -> CP EIP -> VPC (tag check then delete). This
// ordering exists because OTC enforces resource dependencies (a NAT gateway
// pins its subnet, an LB VIP pins its subnet) — getting it wrong either leaks
// billable resources or wedges the finalizer on a 409.
func TestDeleteNetworkOrderAndPolicy(t *testing.T) {
	srv, calls := deleteOrderTestServer(t)
	defer srv.Close()

	otc := deleteOrderTestCluster()
	clusterScope := deleteTestClusterScope(t, srv.URL, otc)
	svc := NewService(clusterScope, nil)

	if err := svc.DeleteNetwork(context.Background()); err != nil {
		t.Fatalf("DeleteNetwork: %v", err)
	}

	want := []string{
		"DELETE /security-groups/sg-1",
		"DELETE /security-groups/sg-2",
		"DELETE /snat_rules/snat-1",
		"DELETE /nat_gateways/nat-1",
		"DELETE /pid/publicips/eip-nat-1",
		"DELETE /pid/vpcs/vpc-1/subnets/gw-sub-1",
		"DELETE /lbaas/healthmonitors/mon-1",
		"DELETE /lbaas/pools/pool-1",
		"DELETE /lbaas/listeners/lsn-1",
		"DELETE /lbaas/loadbalancers/lb-1",
		"DELETE /pid/vpcs/vpc-1/subnets/sub-1",
		"DELETE /pid/publicips/eip-cp-1",
		"GET /pid/vpcs/vpc-1/tags",
		"DELETE /pid/vpcs/vpc-1",
	}
	got := calls.snapshot()
	if len(got) != len(want) {
		t.Fatalf("expected %d calls, got %d: %v", len(want), len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("call %d: expected %s, got %s (full order: %v)", i, want[i], got[i], got)
		}
	}
}

// TestDeleteNetworkTransientNATRace proves the NAT gateway delete's
// RuleHasNotBeenDeleted race (OTC still asynchronously removing the SNAT rule
// deleted a moment earlier) is retried via RetryLaterError, not leaked as an
// orphan billable gateway. A second pass, with the fake now succeeding, must
// converge.
func TestDeleteNetworkTransientNATRace(t *testing.T) {
	attempt := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case snatRuleDeletePath:
			w.WriteHeader(http.StatusNoContent)
		case natGatewayDeletePath:
			attempt++
			if attempt == 1 {
				http.Error(w, `{"NeutronError": {"type": "RuleHasNotBeenDeleted", "message": "Rule has not been deleted."}}`,
					http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("unexpected call %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	otc := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
	otc.Status.Network.NATGateway = &infrav1.NATGatewayStatus{ID: "nat-1", SNATRuleID: "snat-1"}
	clusterScope := deleteTestClusterScope(t, srv.URL, otc)
	svc := NewService(clusterScope, nil)

	err := svc.DeleteNetwork(context.Background())
	rl, ok := AsRetryLater(err)
	if !ok {
		t.Fatalf("expected *RetryLaterError, got %v", err)
	}
	if rl.After != 10*time.Second {
		t.Fatalf("expected After=10s, got %v", rl.After)
	}

	if err := svc.DeleteNetwork(context.Background()); err != nil {
		t.Fatalf("expected the second pass to converge, got %v", err)
	}
}

// TestDeleteNetworkSubnetRouteRace proves the NAT gateway subnet delete's
// VPC.0210 race (routes from the just-deleted gateway still being cleaned up)
// is retried via RetryLaterError rather than leaked — leaking the subnet here
// also cascades into leaking the VPC.
func TestDeleteNetworkSubnetRouteRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case natGatewayDeletePath:
			w.WriteHeader(http.StatusNoContent)
		case "/pid/vpcs/vpc-1/subnets/gw-sub-1":
			http.Error(w, `{"code": "VPC.0210", "message": "Subnet has been used by routes"}`, http.StatusBadRequest)
		default:
			t.Fatalf("unexpected call %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	otc := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
	otc.Status.Network.VPCID = lbTestVPCID
	otc.Status.Network.NATGateway = &infrav1.NATGatewayStatus{ID: "nat-1", GatewaySubnetID: "gw-sub-1"}
	clusterScope := deleteTestClusterScope(t, srv.URL, otc)
	svc := NewService(clusterScope, nil)

	err := svc.DeleteNetwork(context.Background())
	if _, ok := AsRetryLater(err); !ok {
		t.Fatalf("expected *RetryLaterError, got %v", err)
	}
}

// TestDeleteNetworkFatalLB proves the control-plane LB delete is NOT
// best-effort like its children: a 500 must propagate as a plain (non-retry)
// error so the finalizer's exponential backoff retries the whole teardown —
// otherwise the LB pins the control-plane EIP released after it, leaking both.
func TestDeleteNetworkFatalLB(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/lbaas/healthmonitors/mon-1", "/lbaas/pools/pool-1", "/lbaas/listeners/lsn-1":
			w.WriteHeader(http.StatusNoContent)
		case "/lbaas/loadbalancers/lb-1":
			http.Error(w, `{"code":"ELB.5000","message":"internal error"}`, http.StatusInternalServerError)
		default:
			t.Fatalf("unexpected call %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	otc := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
	otc.Status.Network.ControlPlaneLoadBalancer = &infrav1.LoadBalancerStatus{
		ID: "lb-1", Type: infrav1.LoadBalancerTypeShared,
		ListenerID: "lsn-1", PoolID: "pool-1", MonitorID: "mon-1",
	}
	clusterScope := deleteTestClusterScope(t, srv.URL, otc)
	svc := NewService(clusterScope, nil)

	err := svc.DeleteNetwork(context.Background())
	if err == nil {
		t.Fatal("expected an error from the fatal LB delete")
	}
	if _, ok := AsRetryLater(err); ok {
		t.Fatalf("expected a plain error, not a RetryLaterError: %v", err)
	}
}

// TestDeleteNetworkLeakEmitsOrphanEvents proves the best-effort NAT teardown
// leaks are operable: when the SNAT rule, NAT gateway, and NAT EIP deletes all
// fail terminally (500, not the transient races), DeleteNetwork still
// converges (log-and-continue policy) but emits one OrphanedResource Warning
// event per leaked resource on the owning Cluster.
func TestDeleteNetworkLeakEmitsOrphanEvents(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case snatRuleDeletePath, natGatewayDeletePath, "/pid/publicips/eip-nat-1":
			http.Error(w, `{"code":"NAT.9999","message":"internal error"}`, http.StatusInternalServerError)
		default:
			t.Fatalf("unexpected call %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	otc := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
	otc.Status.Network.NATGateway = &infrav1.NATGatewayStatus{
		ID:         "nat-1",
		SNATRuleID: "snat-1",
		EIP:        &infrav1.FloatingIPStatus{ID: "eip-nat-1", Address: "2.2.2.2"},
	}
	clusterScope := deleteTestClusterScope(t, srv.URL, otc)
	rec := record.NewFakeRecorder(8)
	svc := NewService(clusterScope, rec)

	if err := svc.DeleteNetwork(context.Background()); err != nil {
		t.Fatalf("leaks must not fail DeleteNetwork, got %v", err)
	}

	wantIDs := []string{"snat-1", "nat-1", "eip-nat-1"}
	for _, id := range wantIDs {
		select {
		case e := <-rec.Events:
			if !strings.Contains(e, "Warning") || !strings.Contains(e, "OrphanedResource") || !strings.Contains(e, id) {
				t.Fatalf("expected an OrphanedResource Warning naming %s, got %q", id, e)
			}
		default:
			t.Fatalf("expected an OrphanedResource event for %s, none recorded", id)
		}
	}
	select {
	case e := <-rec.Events:
		t.Fatalf("unexpected extra event %q", e)
	default:
	}
}

// TestDeleteNetworkSkipsUserProvidedIDs proves resources the operator brought
// by ID in the spec (security group, subnet, VPC) are never deleted, however
// they ended up in status — they are user-managed. The fake fails the test on
// any request at all: with every status resource user-provided, DeleteNetwork
// must not touch the OTC API.
func TestDeleteNetworkSkipsUserProvidedIDs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected OTC API call for a user-provided resource: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	otc := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
	otc.Spec.Network.VPC.ID = "vpc-user"
	otc.Spec.Network.SecurityGroups = []infrav1.SecurityGroupSpec{{ID: "sg-user"}}
	otc.Spec.Network.Subnets = []infrav1.SubnetSpec{{ID: "sub-user"}}
	otc.Status.Network.VPCID = "vpc-user"
	otc.Status.Network.SecurityGroups = []infrav1.SecurityGroupSpec{{ID: "sg-user"}}
	otc.Status.Network.Subnets = []infrav1.SubnetSpec{{ID: "sub-user"}}
	clusterScope := deleteTestClusterScope(t, srv.URL, otc)
	svc := NewService(clusterScope, nil)

	if err := svc.DeleteNetwork(context.Background()); err != nil {
		t.Fatalf("DeleteNetwork: %v", err)
	}
}
