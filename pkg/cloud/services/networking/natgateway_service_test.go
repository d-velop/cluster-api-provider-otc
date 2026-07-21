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
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
)

// Fake OTC server paths shared across the NAT gateway Service tests.
const (
	natPublicIPsPath = "/pid/publicips"
	natSubnetsPath   = "/pid/subnets"
	natGatewaysPath  = "/nat_gateways"
	natSNATRulesPath = "/snat_rules"
	natTestVPCID     = "vpc-1"
)

// natClusterScope wires a ClusterScope for the NAT gateway Service tests: the
// v1 VPC/EIP/subnet APIs (project-ID-prefixed, client.NetworkV1) and the NAT
// v2 API (unprefixed, client.NAT) both point at the same fake OTC server.
func natClusterScope(t *testing.T, srvURL string, otc *infrav1.OTCCluster) *scope.ClusterScope {
	t.Helper()
	scheme := serviceTestScheme(t)
	c := ctrlfake.NewClientBuilder().WithScheme(scheme).WithObjects(otc).WithStatusSubresource(otc).Build()
	return &scope.ClusterScope{
		Client:     c,
		Cluster:    &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		OTCCluster: otc,
		OTCClient: &cloud.Client{
			NetworkV1: networkV1Client(srvURL),
			NAT: &golangsdk.ServiceClient{
				ProviderClient: &golangsdk.ProviderClient{},
				Endpoint:       srvURL + "/",
			},
		},
	}
}

// natFullFlowState tracks which resources the fake server in
// TestReconcileNATGatewayFullFlow has "created" so far, so each endpoint can
// answer List/Get consistently with prior Create calls.
type natFullFlowState struct {
	gwSubnetCreated bool
	natCreated      bool
	snatCreated     bool
}

func natFullFlowPublicIPsHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		_ = json.NewEncoder(w).Encode(map[string]any{"publicips": []any{}})
	case http.MethodPost:
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"publicip": map[string]any{
			"id": "eip-1", "public_ip_address": "1.2.3.4", "alias": "default-c1-nat",
		}})
	}
}

func natFullFlowSubnetsHandler(state *natFullFlowState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			subnets := []any{}
			if state.gwSubnetCreated {
				subnets = append(subnets, map[string]any{
					"id": "gw-sub-1", "name": "c1-nat-gw", "vpc_id": natTestVPCID,
					"status": StatusActive, "neutron_network_id": "net-1",
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"subnets": subnets})
		case http.MethodPost:
			state.gwSubnetCreated = true
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"subnet": map[string]any{"id": "gw-sub-1"}})
		}
	}
}

func natFullFlowGatewaysHandler(state *natFullFlowState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == natGatewaysPath:
			gws := []any{}
			if state.natCreated {
				gws = append(gws, map[string]any{
					"id": "nat-1", "name": "c1-nat", "router_id": natTestVPCID, "status": StatusActive,
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"nat_gateways": gws})
		case r.Method == http.MethodPost && r.URL.Path == natGatewaysPath:
			state.natCreated = true
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"nat_gateway": map[string]any{
				"id": "nat-1", "status": StatusActive, "internal_network_id": "net-1",
			}})
		case r.Method == http.MethodGet && r.URL.Path == natGatewaysPath+"/nat-1":
			_ = json.NewEncoder(w).Encode(map[string]any{"nat_gateway": map[string]any{"id": "nat-1", "status": StatusActive}})
		}
	}
}

func natFullFlowSNATRulesHandler(state *natFullFlowState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			rules := []any{}
			if state.snatCreated {
				rules = append(rules, map[string]any{"id": "snat-1", "nat_gateway_id": "nat-1", "floating_ip_id": "eip-1"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"snat_rules": rules})
		case http.MethodPost:
			state.snatCreated = true
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"snat_rule": map[string]any{"id": "snat-1"}})
		}
	}
}

// natFullFlowServer starts a fake OTC server that adopts nothing and creates
// every NAT-egress resource fresh: dedicated EIP -> gateway subnet -> NAT
// gateway (ACTIVE immediately) -> SNAT rule.
func natFullFlowServer(t *testing.T) *httptest.Server {
	t.Helper()
	state := &natFullFlowState{}
	subnets := natFullFlowSubnetsHandler(state)
	gateways := natFullFlowGatewaysHandler(state)
	snatRules := natFullFlowSNATRulesHandler(state)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == natPublicIPsPath:
			natFullFlowPublicIPsHandler(w, r)
		case r.URL.Path == natSubnetsPath:
			subnets(w, r)
		case strings.HasPrefix(r.URL.Path, natGatewaysPath):
			gateways(w, r)
		case r.URL.Path == natSNATRulesPath:
			snatRules(w, r)
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
}

// TestReconcileNATGatewayFullFlow drives ReconcileNATGateway against
// natFullFlowServer and asserts the final in-memory AND persisted (mgmt
// server) status match.
func TestReconcileNATGatewayFullFlow(t *testing.T) {
	srv := natFullFlowServer(t)
	defer srv.Close()

	otc := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
	otc.Status.Network.VPCID = natTestVPCID
	otc.Status.Network.Subnets = []infrav1.SubnetSpec{{ID: "sub-1", CIDR: "10.0.0.0/24"}}
	clusterScope := natClusterScope(t, srv.URL, otc)
	svc := NewService(clusterScope, nil)

	ctx := context.Background()
	var err error
	for range 10 {
		err = svc.ReconcileNATGateway(ctx)
		if err == nil {
			break
		}
		if _, ok := AsRetryLater(err); !ok {
			t.Fatalf("ReconcileNATGateway: %v", err)
		}
	}
	if err != nil {
		t.Fatalf("ReconcileNATGateway did not converge: %v", err)
	}

	nat := otc.Status.Network.NATGateway
	if nat == nil {
		t.Fatal("expected Status.Network.NATGateway to be set")
	}
	if nat.EIP.ID != "eip-1" || nat.GatewaySubnetID != "gw-sub-1" || nat.ID != "nat-1" || nat.SNATRuleID != "snat-1" {
		t.Fatalf("unexpected NAT status: %+v", nat)
	}
	if nat.CreationAttemptedAt == nil {
		t.Fatal("expected CreationAttemptedAt to be set")
	}

	got := &infrav1.OTCCluster{}
	if err := clusterScope.Get(ctx, client.ObjectKey{Namespace: "default", Name: "c1"}, got); err != nil {
		t.Fatal(err)
	}
	gotNAT := got.Status.Network.NATGateway
	if gotNAT == nil || gotNAT.EIP.ID != "eip-1" || gotNAT.GatewaySubnetID != "gw-sub-1" ||
		gotNAT.ID != "nat-1" || gotNAT.SNATRuleID != "snat-1" {
		t.Fatalf("expected the mgmt-server copy to match, got %+v", gotNAT)
	}
}

// TestReconcileNATGatewayTimeoutSetsConditionAndSentinel seeds a gateway
// that's been stuck in PENDING_CREATE for longer than NATProvisioningTimeout:
// ReconcileNATGateway must fail loud with the sentinel and a persisted
// NATGatewayReady=False(ProvisioningTimeout) condition rather than requeue
// forever.
func TestReconcileNATGatewayTimeoutSetsConditionAndSentinel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == natSNATRulesPath:
			_ = json.NewEncoder(w).Encode(map[string]any{"snat_rules": []any{}})
		case r.Method == http.MethodGet && r.URL.Path == natGatewaysPath+"/nat-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"nat_gateway": map[string]any{"id": "nat-1", "status": "PENDING_CREATE"},
			})
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	otc := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
	otc.Status.Network.VPCID = natTestVPCID
	otc.Status.Network.Subnets = []infrav1.SubnetSpec{{ID: "sub-1", CIDR: "10.0.0.0/24"}}
	attemptedAt := metav1.NewTime(time.Now().Add(-20 * time.Minute))
	otc.Status.Network.NATGateway = &infrav1.NATGatewayStatus{
		EIP:                 &infrav1.FloatingIPStatus{ID: "eip-1", Address: "1.2.3.4"},
		GatewaySubnetID:     "gw-sub-1",
		ID:                  "nat-1",
		CreationAttemptedAt: &attemptedAt,
	}
	clusterScope := natClusterScope(t, srv.URL, otc)
	rec := record.NewFakeRecorder(4)
	svc := NewService(clusterScope, rec)

	ctx := context.Background()
	err := svc.ReconcileNATGateway(ctx)
	if !errors.Is(err, ErrNATGatewayTimedOut) {
		t.Fatalf("expected ErrNATGatewayTimedOut, got %v", err)
	}

	cond := infrav1.FindCondition(otc.Status.Conditions, infrav1.ConditionNATGatewayReady)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != infrav1.ReasonProvisioningTimeout {
		t.Fatalf("expected NATGatewayReady=False(ProvisioningTimeout), got %+v", cond)
	}

	got := &infrav1.OTCCluster{}
	if err := clusterScope.Get(ctx, client.ObjectKey{Namespace: "default", Name: "c1"}, got); err != nil {
		t.Fatal(err)
	}
	gotCond := infrav1.FindCondition(got.Status.Conditions, infrav1.ConditionNATGatewayReady)
	if gotCond == nil || gotCond.Status != metav1.ConditionFalse || gotCond.Reason != infrav1.ReasonProvisioningTimeout {
		t.Fatalf("expected the condition to be persisted to the mgmt server, got %+v", gotCond)
	}
}

// TestReconcileNATGatewayShortCircuitsAfterTimeout seeds the
// ProvisioningTimeout condition directly: ReconcileNATGateway must return the
// sentinel immediately, without issuing a single OTC API call (the fake
// server fails the test on any request).
func TestReconcileNATGatewayShortCircuitsAfterTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("unexpected OTC API call %s %s after ProvisioningTimeout was already set", r.Method, r.URL.Path)
	}))
	defer srv.Close()

	otc := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
	otc.Status.Network.VPCID = natTestVPCID
	otc.Status.Network.Subnets = []infrav1.SubnetSpec{{ID: "sub-1", CIDR: "10.0.0.0/24"}}
	infrav1.SetCondition(&otc.Status.Conditions, otc.Generation, infrav1.ConditionNATGatewayReady,
		metav1.ConditionFalse, infrav1.ReasonProvisioningTimeout, "NAT gateway stuck")
	clusterScope := natClusterScope(t, srv.URL, otc)
	svc := NewService(clusterScope, nil)

	if err := svc.ReconcileNATGateway(context.Background()); !errors.Is(err, ErrNATGatewayTimedOut) {
		t.Fatalf("expected ErrNATGatewayTimedOut, got %v", err)
	}
}

// TestNATGatewayTimeoutConditionEmitsWarningEvent covers the event-emission
// side of setNATGatewayTimeoutCondition (relocated from the OTCCluster
// controller's events_test.go alongside the function itself).
func TestNATGatewayTimeoutConditionEmitsWarningEvent(t *testing.T) {
	otc := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
	scheme := serviceTestScheme(t)
	c := ctrlfake.NewClientBuilder().WithScheme(scheme).WithObjects(otc).WithStatusSubresource(otc).Build()
	clusterScope := &scope.ClusterScope{Client: c, OTCCluster: otc}
	rec := record.NewFakeRecorder(4)
	svc := NewService(clusterScope, rec)

	err := svc.setNATGatewayTimeoutCondition(context.Background(), "PENDING_CREATE")
	if !errors.Is(err, ErrNATGatewayTimedOut) {
		t.Fatalf("expected ErrNATGatewayTimedOut, got %v", err)
	}

	select {
	case e := <-rec.Events:
		if !strings.Contains(e, "Warning") || !strings.Contains(e, "ProvisioningTimeout") {
			t.Fatalf("expected a ProvisioningTimeout Warning event, got %q", e)
		}
	default:
		t.Fatal("expected an event to be recorded")
	}
}

// TestNATGatewayTimeoutConditionNilRecorderNoPanic mirrors the controller's
// former nil-Recorder regression test for the same function.
func TestNATGatewayTimeoutConditionNilRecorderNoPanic(t *testing.T) {
	otc := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
	scheme := serviceTestScheme(t)
	c := ctrlfake.NewClientBuilder().WithScheme(scheme).WithObjects(otc).WithStatusSubresource(otc).Build()
	clusterScope := &scope.ClusterScope{Client: c, OTCCluster: otc}
	svc := NewService(clusterScope, nil)

	err := svc.setNATGatewayTimeoutCondition(context.Background(), "PENDING_CREATE")
	if !errors.Is(err, ErrNATGatewayTimedOut) {
		t.Fatalf("expected ErrNATGatewayTimedOut, got %v", err)
	}
}
