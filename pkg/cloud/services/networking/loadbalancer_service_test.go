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
	"sync"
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

// TestLoadBalancerProvisioningStuck relocated from
// internal/controller/lb_timeout_test.go alongside the function itself.
func TestLoadBalancerProvisioningStuck(t *testing.T) {
	now := time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)
	timeout := 10 * time.Minute
	tm := func(d time.Duration) *metav1.Time {
		t := metav1.NewTime(now.Add(d))
		return &t
	}

	cases := []struct {
		name        string
		provStatus  string
		attemptedAt *metav1.Time
		want        bool
	}{
		{"ERROR is always stuck", "ERROR", tm(-time.Second), true},
		{"ERROR stuck even with nil timestamp", "ERROR", nil, true},
		{"pending within timeout is not stuck", "PENDING_CREATE", tm(-5 * time.Minute), false},
		{"pending past timeout is stuck", "PENDING_CREATE", tm(-11 * time.Minute), true},
		{"pending exactly at timeout is not yet stuck", "PENDING_UPDATE", tm(-timeout), false},
		{"pending with nil timestamp never times out", "PENDING_CREATE", nil, false},
	}
	for _, c := range cases {
		if got := LoadBalancerProvisioningStuck(c.provStatus, c.attemptedAt, timeout, now); got != c.want {
			t.Errorf("%s: LoadBalancerProvisioningStuck = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestControlPlaneLBAvailabilityZones relocated from the OTCCluster
// controller's Describe("controlPlaneLBAvailabilityZones", ...) block
// alongside the function itself.
func TestControlPlaneLBAvailabilityZones(t *testing.T) {
	newCluster := func(region string, lb *infrav1.ControlPlaneLoadBalancerSpec) *infrav1.OTCCluster {
		return &infrav1.OTCCluster{
			Spec: infrav1.OTCClusterSpec{
				Region:                   region,
				ControlPlaneLoadBalancer: lb,
			},
		}
	}

	t.Run("uses the spec-provided AZ list when set", func(t *testing.T) {
		c := newCluster("eu-de", &infrav1.ControlPlaneLoadBalancerSpec{
			Enabled:           true,
			AvailabilityZones: []string{"eu-de-02", "eu-de-03"},
		})
		got := controlPlaneLBAvailabilityZones(c)
		want := []string{"eu-de-02", "eu-de-03"}
		if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("derives <region>-01 when the spec list is empty", func(t *testing.T) {
		c := newCluster("eu-nl", &infrav1.ControlPlaneLoadBalancerSpec{Enabled: true})
		got := controlPlaneLBAvailabilityZones(c)
		if len(got) != 1 || got[0] != "eu-nl-01" {
			t.Fatalf("got %v, want [eu-nl-01]", got)
		}
	})

	t.Run("falls back to eu-de-01 when region is empty", func(t *testing.T) {
		c := newCluster("", &infrav1.ControlPlaneLoadBalancerSpec{Enabled: true})
		got := controlPlaneLBAvailabilityZones(c)
		if len(got) != 1 || got[0] != "eu-de-01" {
			t.Fatalf("got %v, want [eu-de-01]", got)
		}
	})
}

// TestLoadBalancerTimeoutConditionEmitsWarningEvent covers the event-emission
// side of setLoadBalancerTimeoutCondition (relocated from the OTCCluster
// controller's events_test.go alongside the function itself; mirrors
// TestNATGatewayTimeoutConditionEmitsWarningEvent).
func TestLoadBalancerTimeoutConditionEmitsWarningEvent(t *testing.T) {
	otc := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
	scheme := serviceTestScheme(t)
	c := ctrlfake.NewClientBuilder().WithScheme(scheme).WithObjects(otc).WithStatusSubresource(otc).Build()
	clusterScope := &scope.ClusterScope{Client: c, OTCCluster: otc}
	rec := record.NewFakeRecorder(4)
	svc := NewService(clusterScope, rec)

	err := svc.setLoadBalancerTimeoutCondition(context.Background(), "ERROR")
	if !errors.Is(err, ErrLoadBalancerTimedOut) {
		t.Fatalf("expected ErrLoadBalancerTimedOut, got %v", err)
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

// TestLoadBalancerTimeoutConditionNilRecorderNoPanic mirrors the controller's
// former nil-Recorder regression test for the same function.
func TestLoadBalancerTimeoutConditionNilRecorderNoPanic(t *testing.T) {
	otc := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
	scheme := serviceTestScheme(t)
	c := ctrlfake.NewClientBuilder().WithScheme(scheme).WithObjects(otc).WithStatusSubresource(otc).Build()
	clusterScope := &scope.ClusterScope{Client: c, OTCCluster: otc}
	svc := NewService(clusterScope, nil)

	err := svc.setLoadBalancerTimeoutCondition(context.Background(), "ERROR")
	if !errors.Is(err, ErrLoadBalancerTimedOut) {
		t.Fatalf("expected ErrLoadBalancerTimedOut, got %v", err)
	}
}

// TestReconcileControlPlaneLBShortCircuitsAfterTimeout mirrors
// TestReconcileNATGatewayShortCircuitsAfterTimeout:
// once ControlPlaneLoadBalancerReady=False(ProvisioningTimeout) is already
// set, ReconcileControlPlaneLB must return ErrLoadBalancerTimedOut
// immediately without touching OTC — the fake server fails the test on any
// request.
func TestReconcileControlPlaneLBShortCircuitsAfterTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("unexpected OTC API call %s %s after ProvisioningTimeout was already set", r.Method, r.URL.Path)
	}))
	defer srv.Close()

	otc := lbTestCluster(infrav1.LoadBalancerTypeShared)
	infrav1.SetCondition(&otc.Status.Conditions, otc.Generation, infrav1.ConditionControlPlaneLoadBalancerReady,
		metav1.ConditionFalse, infrav1.ReasonProvisioningTimeout, "control-plane LB stuck")
	clusterScope := lbClusterScope(t, srv.URL, otc, false)
	svc := NewService(clusterScope, nil)

	if err := svc.ReconcileControlPlaneLB(context.Background()); !errors.Is(err, ErrLoadBalancerTimedOut) {
		t.Fatalf("expected ErrLoadBalancerTimedOut, got %v", err)
	}
}

const (
	lbTestVPCID    = "vpc-1"
	lbTestSubnetID = "sub-1"
	lbTestEIPID    = "eip-1"

	lbSharedID         = "lb-shared-1"
	lbSharedListenerID = "lsn-shared-1"
	lbSharedPoolID     = "pool-shared-1"
	lbSharedMonitorID  = "mon-shared-1"
	lbSharedVIPPortID  = "port-shared-1"

	lbDedicatedID         = "lb-ded-1"
	lbDedicatedListenerID = "lsn-ded-1"
	lbDedicatedPoolID     = "pool-ded-1"
	lbDedicatedMonitorID  = "mon-ded-1"

	lbPublicIPsPathPrefix = "/pid/publicips"
)

// callLog is a thread-safe ordered record of "METHOD PATH" strings the fake
// OTC server observed, used to assert both the exact API call sequence and
// (for the shared backend) that a settle GET was interleaved between child
// mutations.
type callLog struct {
	mu    sync.Mutex
	calls []string
}

func (c *callLog) record(r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, r.Method+" "+r.URL.Path)
}

func (c *callLog) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...)
}

// countSuffix counts calls whose path has the given suffix (any method).
func countSuffix(calls []string, suffix string) int {
	n := 0
	for _, c := range calls {
		if strings.HasSuffix(c, suffix) {
			n++
		}
	}
	return n
}

// indexOf returns the index of the first call matching "METHOD PATH-suffix",
// searching from `from`, or -1.
func indexOf(calls []string, from int, method, pathSuffix string) int {
	for i := from; i < len(calls); i++ {
		if strings.HasPrefix(calls[i], method+" ") && strings.HasSuffix(calls[i], pathSuffix) {
			return i
		}
	}
	return -1
}

// lbClusterScope wires a ClusterScope for the LB Service tests: the v1
// subnet/EIP APIs (project-ID-prefixed, client.NetworkV1) and the chosen ELB
// backend client both point at the same fake OTC server.
func lbClusterScope(t *testing.T, srvURL string, otc *infrav1.OTCCluster, dedicated bool) *scope.ClusterScope {
	t.Helper()
	scheme := serviceTestScheme(t)
	c := ctrlfake.NewClientBuilder().WithScheme(scheme).WithObjects(otc).WithStatusSubresource(otc).Build()
	otcClient := &cloud.Client{NetworkV1: networkV1Client(srvURL)}
	elbClient := &golangsdk.ServiceClient{ProviderClient: &golangsdk.ProviderClient{}, Endpoint: srvURL + "/"}
	if dedicated {
		otcClient.LoadBalancer = elbClient
	} else {
		otcClient.LoadBalancerV2 = elbClient
	}
	return &scope.ClusterScope{
		Client:     c,
		Cluster:    &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		OTCCluster: otc,
		OTCClient:  otcClient,
	}
}

// lbTestCluster builds the OTCCluster fixture common to all three tests: a
// control-plane FIP and subnet already reconciled (the two guards
// reconcileControlPlaneLB checks before touching the LB), and
// ControlPlaneLoadBalancer enabled with the given backend type.
func lbTestCluster(lbType infrav1.LoadBalancerType) *infrav1.OTCCluster {
	otc := &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}}
	otc.Status.Network.VPCID = lbTestVPCID
	otc.Status.Network.Subnets = []infrav1.SubnetSpec{{ID: lbTestSubnetID, CIDR: "10.0.0.0/24"}}
	otc.Status.Network.ControlPlaneFIP = &infrav1.FloatingIPStatus{ID: lbTestEIPID, Address: "9.9.9.9"}
	otc.Spec.ControlPlaneLoadBalancer = &infrav1.ControlPlaneLoadBalancerSpec{Enabled: true, Type: lbType}
	return otc
}

// subnetHandler answers the GetSubnetNeutronIDs lookup both backends need to
// resolve the control-plane subnet's neutron network/subnet ids.
func subnetHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"subnets": []any{
		map[string]any{
			"id": lbTestSubnetID, "vpc_id": lbTestVPCID,
			"neutron_network_id": "neutron-net-1", "neutron_subnet_id": "neutron-subnet-1",
		},
	}})
}

// driveToConvergence repeatedly calls ReconcileControlPlaneLB, tolerating
// RetryLaterError, until it returns nil or a non-retry error, or the
// iteration budget runs out (mirrors the NAT gateway Service tests' drive
// loop). Fails the test if the reconcile does not converge.
func driveToConvergence(t *testing.T, svc *Service) {
	t.Helper()
	ctx := context.Background()
	var err error
	for range 10 {
		err = svc.ReconcileControlPlaneLB(ctx)
		if err == nil {
			return
		}
		if _, ok := AsRetryLater(err); !ok {
			t.Fatalf("ReconcileControlPlaneLB: %v", err)
		}
	}
	t.Fatalf("ReconcileControlPlaneLB did not converge: %v", err)
}

// lbChildFlowState tracks the listener/pool/monitor a full-flow fake server
// has "created" so far, so each endpoint can answer List/Get consistently
// with prior Create calls. Shared between the v2 and v3 fixtures — the two
// products' child APIs use the same response envelopes and differ only in
// path prefix and IDs.
type lbChildFlowState struct {
	listenerCreated bool
	poolCreated     bool
	monitorID       string
}

// lbListenersHandler answers the listener find (list) and create calls.
func lbListenersHandler(state *lbChildFlowState, listenerID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			list := []any{}
			if state.listenerCreated {
				list = append(list, map[string]any{"id": listenerID, "protocol_port": 6443})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"listeners": list})
		case http.MethodPost:
			state.listenerCreated = true
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"listener": map[string]any{"id": listenerID}})
		}
	}
}

// lbPoolsHandler answers the pool find/create list root and the per-pool Get
// (which the find-monitor primitives read for healthmonitor_id).
func lbPoolsHandler(state *lbChildFlowState, poolID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pools"):
			list := []any{}
			if state.poolCreated {
				list = append(list, map[string]any{"id": poolID})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"pools": list})
		case r.Method == http.MethodPost:
			state.poolCreated = true
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"pool": map[string]any{"id": poolID}})
		default: // GET .../pools/<id>
			_ = json.NewEncoder(w).Encode(map[string]any{"pool": map[string]any{
				"id": poolID, "healthmonitor_id": state.monitorID,
			}})
		}
	}
}

func lbHealthMonitorsHandler(state *lbChildFlowState, monitorID string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		state.monitorID = monitorID
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"healthmonitor": map[string]any{"id": monitorID}})
	}
}

// lbSharedPublicIPHandler answers the AssociateEIPIfFree GET (free until
// bound) and PUT (binds to the LB's VIP port) for the shared backend, which
// has no inline publicip field at create.
func lbSharedPublicIPHandler(eipBound *bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			port := ""
			if *eipBound {
				port = lbSharedVIPPortID
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"publicip": map[string]any{"id": lbTestEIPID, "port_id": port}})
		case http.MethodPut:
			*eipBound = true
			_ = json.NewEncoder(w).Encode(map[string]any{"publicip": map[string]any{
				"id": lbTestEIPID, "port_id": lbSharedVIPPortID,
			}})
		}
	}
}

// lbSharedLoadBalancersHandler answers the v2 lbaas/loadbalancers find,
// create, and get-status (settle-poll) calls. The LB is ACTIVE immediately —
// this fixture asserts settle-*calls happen*, not that they retry.
func lbSharedLoadBalancersHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/lbaas/loadbalancers"):
			_ = json.NewEncoder(w).Encode(map[string]any{"loadbalancers": []any{}})
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"loadbalancer": map[string]any{
				"id": lbSharedID, "provisioning_status": StatusActive,
				"vip_address": "192.168.0.9", "vip_port_id": lbSharedVIPPortID,
			}})
		default: // GET .../lbaas/loadbalancers/lb-shared-1
			_ = json.NewEncoder(w).Encode(map[string]any{"loadbalancer": map[string]any{
				"id": lbSharedID, "provisioning_status": StatusActive,
			}})
		}
	}
}

// lbSharedFullFlowServer starts a fake OTC server that adopts nothing and
// creates the whole shared control-plane LB fresh: LB -> bind EIP -> listener
// -> pool -> monitor. Every request is recorded to the returned callLog so
// callers can assert on ordering (the settle loop).
func lbSharedFullFlowServer(t *testing.T) (*httptest.Server, *callLog) {
	t.Helper()
	state := &lbChildFlowState{}
	eipBound := false
	calls := &callLog{}
	publicIPs := lbSharedPublicIPHandler(&eipBound)
	loadbalancers := lbSharedLoadBalancersHandler()
	listeners := lbListenersHandler(state, lbSharedListenerID)
	pools := lbPoolsHandler(state, lbSharedPoolID)
	monitors := lbHealthMonitorsHandler(state, lbSharedMonitorID)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.record(r)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == natSubnetsPath:
			subnetHandler(w, r)
		case strings.HasPrefix(r.URL.Path, lbPublicIPsPathPrefix):
			publicIPs(w, r)
		case strings.HasSuffix(r.URL.Path, "/lbaas/healthmonitors"):
			monitors(w, r)
		case strings.Contains(r.URL.Path, "/lbaas/pools"):
			pools(w, r)
		case strings.Contains(r.URL.Path, "/lbaas/listeners"):
			listeners(w, r)
		case strings.Contains(r.URL.Path, "/lbaas/loadbalancers"):
			loadbalancers(w, r)
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
	return srv, calls
}

// TestReconcileControlPlaneLBSharedFullFlow drives the shared (Neutron LBaaS
// v2) backend through a full happy-path convergence: LB create -> ACTIVE ->
// bind EIP -> listener -> pool -> monitor, each create serialized through a
// settle-poll (v2's PENDING_UPDATE semantics). Locks in that the collapsed
// machine still settles between every child mutation for this backend, and
// that the final in-memory AND persisted status match.
func TestReconcileControlPlaneLBSharedFullFlow(t *testing.T) {
	srv, calls := lbSharedFullFlowServer(t)
	defer srv.Close()

	otc := lbTestCluster(infrav1.LoadBalancerTypeShared)
	clusterScope := lbClusterScope(t, srv.URL, otc, false)
	driveToConvergence(t, NewService(clusterScope, nil))

	lb := otc.Status.Network.ControlPlaneLoadBalancer
	if lb == nil {
		t.Fatal("expected Status.Network.ControlPlaneLoadBalancer to be set")
	}
	if lb.ID != lbSharedID || lb.Type != infrav1.LoadBalancerTypeShared || lb.VIPPortID != lbSharedVIPPortID ||
		lb.ListenerID != lbSharedListenerID || lb.PoolID != lbSharedPoolID || lb.MonitorID != lbSharedMonitorID {
		t.Fatalf("unexpected LB status: %+v", lb)
	}
	if lb.CreationAttemptedAt == nil {
		t.Fatal("expected CreationAttemptedAt to be set")
	}

	got := &infrav1.OTCCluster{}
	if err := clusterScope.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "c1"}, got); err != nil {
		t.Fatal(err)
	}
	gotLB := got.Status.Network.ControlPlaneLoadBalancer
	if gotLB == nil || gotLB.ID != lbSharedID || gotLB.ListenerID != lbSharedListenerID ||
		gotLB.PoolID != lbSharedPoolID || gotLB.MonitorID != lbSharedMonitorID {
		t.Fatalf("expected the mgmt-server copy to match, got %+v", gotLB)
	}

	assertSharedSettleLoop(t, calls.snapshot())
}

// TestReconcileControlPlaneLBSteadyStateSkipsRedundantSettle: on an
// already-converged (Ready) shared-backend cluster, a reconcile must poll the
// LB status once (step 2) and the EIP once (step 3's AssociateEIPIfFree
// check) but must NOT settle-poll the LB a second time — bindEIP made no
// mutation (the EIP was already correctly bound), so there is nothing to wait
// for. A redundant settle would cost an extra LB-status GET on every single
// steady-state reconcile, forever.
func TestReconcileControlPlaneLBSteadyStateSkipsRedundantSettle(t *testing.T) {
	srv, calls := lbSharedFullFlowServer(t)
	defer srv.Close()

	otc := lbTestCluster(infrav1.LoadBalancerTypeShared)
	clusterScope := lbClusterScope(t, srv.URL, otc, false)
	svc := NewService(clusterScope, nil)
	driveToConvergence(t, svc)

	before := len(calls.snapshot())
	if err := svc.ReconcileControlPlaneLB(context.Background()); err != nil {
		t.Fatalf("steady-state reconcile: %v", err)
	}
	steadyStateCalls := calls.snapshot()[before:]

	lbStatusGETs := countSuffix(steadyStateCalls, "/lbaas/loadbalancers/"+lbSharedID)
	if lbStatusGETs != 1 {
		t.Errorf("steady-state reconcile made %d LB-status GETs, want exactly 1 (got calls: %v)",
			lbStatusGETs, steadyStateCalls)
	}
	if len(steadyStateCalls) != 2 {
		t.Errorf("steady-state reconcile made %d OTC calls, want exactly 2 (LB get + EIP get), got: %v",
			len(steadyStateCalls), steadyStateCalls)
	}
}

// assertSharedSettleLoop locks in v2's PENDING_UPDATE serialization: a GET of
// the LB's own status (the settle poll) must appear between the EIP bind and
// the listener create, between the listener create and the pool create, and
// between the pool create and the monitor create.
func assertSharedSettleLoop(t *testing.T, all []string) {
	t.Helper()
	statusGetSuffix := "/lbaas/loadbalancers/" + lbSharedID
	bindIdx := indexOf(all, 0, http.MethodPut, "/"+lbTestEIPID)
	listenerCreateIdx := indexOf(all, 0, http.MethodPost, "/lbaas/listeners")
	poolCreateIdx := indexOf(all, 0, http.MethodPost, "/lbaas/pools")
	monitorCreateIdx := indexOf(all, 0, http.MethodPost, "/lbaas/healthmonitors")
	if bindIdx < 0 || listenerCreateIdx < 0 || poolCreateIdx < 0 || monitorCreateIdx < 0 {
		t.Fatalf("expected all four mutations to have occurred, got calls: %v", all)
	}
	if idx := indexOf(all, bindIdx, http.MethodGet, statusGetSuffix); idx < 0 || idx > listenerCreateIdx {
		t.Fatalf("expected a settle GET between EIP bind and listener create, got calls: %v", all)
	}
	if idx := indexOf(all, listenerCreateIdx, http.MethodGet, statusGetSuffix); idx < 0 || idx > poolCreateIdx {
		t.Fatalf("expected a settle GET between listener create and pool create, got calls: %v", all)
	}
	if idx := indexOf(all, poolCreateIdx, http.MethodGet, statusGetSuffix); idx < 0 || idx > monitorCreateIdx {
		t.Fatalf("expected a settle GET between pool create and monitor create, got calls: %v", all)
	}
}

// TestReconcileControlPlaneLBDedicatedFullFlow drives the dedicated (ELB v3)
// backend through a full happy-path convergence. Unlike shared, the EIP is
// bound inline at create (no separate bind call, no bind endpoint at all)
// and children are never followed by a settle-poll.
func TestReconcileControlPlaneLBDedicatedFullFlow(t *testing.T) {
	srv, calls, createBody := lbDedicatedFullFlowServer(t)
	defer srv.Close()

	otc := lbTestCluster(infrav1.LoadBalancerTypeDedicated)
	clusterScope := lbClusterScope(t, srv.URL, otc, true)
	driveToConvergence(t, NewService(clusterScope, nil))

	lb := otc.Status.Network.ControlPlaneLoadBalancer
	if lb == nil || lb.ID != lbDedicatedID || lb.Type != infrav1.LoadBalancerTypeDedicated ||
		lb.ListenerID != lbDedicatedListenerID || lb.PoolID != lbDedicatedPoolID ||
		lb.MonitorID != lbDedicatedMonitorID {
		t.Fatalf("unexpected LB status: %+v", lb)
	}

	got := &infrav1.OTCCluster{}
	if err := clusterScope.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "c1"}, got); err != nil {
		t.Fatal(err)
	}
	gotLB := got.Status.Network.ControlPlaneLoadBalancer
	if gotLB == nil || gotLB.ID != lbDedicatedID || gotLB.MonitorID != lbDedicatedMonitorID {
		t.Fatalf("expected the mgmt-server copy to match, got %+v", gotLB)
	}

	// EIP bound inline at create: the request body must carry the EIP id.
	ids, _ := (*createBody)["loadbalancer"]["publicip_ids"].([]any)
	if len(ids) != 1 || ids[0] != lbTestEIPID {
		t.Fatalf("expected create body publicip_ids=[%s], got %+v", lbTestEIPID, (*createBody)["loadbalancer"])
	}

	// No settle GETs: exactly one GET to the LB's own status (the initial
	// post-create active check) — none interspersed between child creations.
	all := calls.snapshot()
	if n := countSuffix(all, "/loadbalancers/"+lbDedicatedID); n != 1 {
		t.Fatalf("expected exactly 1 GET of the LB's own status (no settle-between-children), got %d: %v", n, all)
	}
}

// lbDedicatedLoadBalancersHandler answers the v3 loadbalancers find, create
// (capturing the request body into *createBody so the test can assert the
// inline publicip_ids), and get-status calls. ACTIVE immediately.
func lbDedicatedLoadBalancersHandler(createBody *map[string]map[string]any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/loadbalancers"):
			_ = json.NewEncoder(w).Encode(map[string]any{"loadbalancers": []any{}})
		case r.Method == http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(createBody)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"loadbalancer": map[string]any{
				"id": lbDedicatedID, "provisioning_status": StatusActive,
				"vip_address": "192.168.1.9", "vip_port_id": "port-ded-1",
			}})
		default: // GET .../loadbalancers/lb-ded-1
			_ = json.NewEncoder(w).Encode(map[string]any{"loadbalancer": map[string]any{
				"id": lbDedicatedID, "provisioning_status": StatusActive,
			}})
		}
	}
}

// lbDedicatedFullFlowServer starts a fake OTC server for the dedicated (ELB
// v3) full flow. It fails the test on ANY EIP-association API call — the
// dedicated backend binds the EIP inline at create, never separately. Returns
// the call log and a pointer to the captured LB create request body.
func lbDedicatedFullFlowServer(t *testing.T) (*httptest.Server, *callLog, *map[string]map[string]any) {
	t.Helper()
	state := &lbChildFlowState{}
	createBody := &map[string]map[string]any{}
	calls := &callLog{}
	loadbalancers := lbDedicatedLoadBalancersHandler(createBody)
	listeners := lbListenersHandler(state, lbDedicatedListenerID)
	pools := lbPoolsHandler(state, lbDedicatedPoolID)
	monitors := lbHealthMonitorsHandler(state, lbDedicatedMonitorID)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.record(r)
		if strings.HasPrefix(r.URL.Path, lbPublicIPsPathPrefix) {
			t.Errorf("dedicated backend must not call the EIP association API, got %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected EIP call", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == natSubnetsPath:
			subnetHandler(w, r)
		case strings.HasSuffix(r.URL.Path, "/healthmonitors"):
			monitors(w, r)
		case strings.Contains(r.URL.Path, "/pools"):
			pools(w, r)
		case strings.Contains(r.URL.Path, "/listeners"):
			listeners(w, r)
		case strings.Contains(r.URL.Path, "/loadbalancers"):
			loadbalancers(w, r)
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
	return srv, calls, createBody
}

// TestReconcileControlPlaneLBStuckError proves a control-plane LB that OTC
// reports stuck in ERROR fails loud instead of retrying forever: the
// dedicated backend's active-check sees ERROR immediately (no need to fast
// forward a timeout clock, since LoadBalancerProvisioningStuck treats ERROR
// as terminal regardless of elapsed time), and both the sentinel error and
// the ControlPlaneLoadBalancerReady=False(ProvisioningTimeout) condition must
// be observable in-memory and on the persisted mgmt copy.
func TestReconcileControlPlaneLBStuckError(t *testing.T) {
	stuckLB := map[string]any{"loadbalancer": map[string]any{"id": "lb-err-1", "provisioning_status": StatusError}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == natSubnetsPath:
			subnetHandler(w, r)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/loadbalancers"):
			_ = json.NewEncoder(w).Encode(map[string]any{"loadbalancers": []any{}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/loadbalancers"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(stuckLB)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/loadbalancers/lb-err-1"):
			_ = json.NewEncoder(w).Encode(stuckLB)
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	otc := lbTestCluster(infrav1.LoadBalancerTypeDedicated)
	clusterScope := lbClusterScope(t, srv.URL, otc, true)
	svc := NewService(clusterScope, nil)

	err := svc.ReconcileControlPlaneLB(context.Background())
	if !errors.Is(err, ErrLoadBalancerTimedOut) {
		t.Fatalf("expected ErrLoadBalancerTimedOut, got %v", err)
	}

	cond := infrav1.FindCondition(otc.Status.Conditions, infrav1.ConditionControlPlaneLoadBalancerReady)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != infrav1.ReasonProvisioningTimeout {
		t.Fatalf("expected ControlPlaneLoadBalancerReady=False(ProvisioningTimeout), got %+v", cond)
	}

	got := &infrav1.OTCCluster{}
	if err := clusterScope.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "c1"}, got); err != nil {
		t.Fatal(err)
	}
	gotCond := infrav1.FindCondition(got.Status.Conditions, infrav1.ConditionControlPlaneLoadBalancerReady)
	if gotCond == nil || gotCond.Status != metav1.ConditionFalse || gotCond.Reason != infrav1.ReasonProvisioningTimeout {
		t.Fatalf("expected the condition to be persisted to the mgmt server, got %+v", gotCond)
	}
}
