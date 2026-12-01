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

package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
	"k8s.io/client-go/tools/record"
)

// Endpoints the delete fixtures exercise.
const (
	createJobPath      = "/jobs/job-1"
	instanceDeletePath = "/cloudservers/delete"
)

// deletingOTCMachine returns an OTCMachine carrying the finalizer and an
// in-flight create job (no InstanceID yet) — the state a machine is in when it
// is deleted while OTC is still building its ECS instance.
func deletingOTCMachine(jobID string) *infrav1.OTCMachine {
	m := &infrav1.OTCMachine{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "m1",
			Namespace:  "default",
			Finalizers: []string{otcMachineFinalizer},
		},
	}
	m.Status.JobID = &jobID
	return m
}

func machineDeleteFixture(t *testing.T, srvURL string, otcMachine *infrav1.OTCMachine) (*OTCMachineReconciler, *scope.MachineScope) {
	t.Helper()
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{infrav1.AddToScheme, clusterv1.AddToScheme} {
		if err := add(s); err != nil {
			t.Fatalf("add to scheme: %v", err)
		}
	}
	c := ctrlfake.NewClientBuilder().
		WithScheme(s).
		WithObjects(otcMachine).
		WithStatusSubresource(&infrav1.OTCMachine{}).
		Build()
	r := &OTCMachineReconciler{Client: c, Recorder: record.NewFakeRecorder(24)}
	svc := func() *golangsdk.ServiceClient {
		return &golangsdk.ServiceClient{
			ProviderClient: &golangsdk.ProviderClient{},
			Endpoint:       srvURL + "/",
		}
	}
	ms := mustMachineScope(t, scope.MachineScopeParams{
		Client:     c,
		Cluster:    &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		Machine:    &clusterv1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "m1", Namespace: "default"}},
		OTCCluster: &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		OTCMachine: otcMachine,
		OTCClient:  &cloud.Client{ComputeV1: svc(), LoadBalancer: svc()},
	})
	return r, ms
}

// reconcileDeleteUntilDone drives reconcileDelete through its requeue passes
// (the instance delete is async: submit, then poll), bounded to a few
// iterations.
func reconcileDeleteUntilDone(t *testing.T, r *OTCMachineReconciler, ms *scope.MachineScope) {
	t.Helper()
	for pass := 1; pass <= 5; pass++ {
		res, err := r.reconcileDelete(context.Background(), ms)
		if err != nil {
			t.Fatalf("pass %d: unexpected error: %v", pass, err)
		}
		if res.IsZero() {
			return
		}
	}
	t.Fatal("reconcileDelete did not finish within 5 passes")
}

func machineFinalizers(t *testing.T, c ctrlclient.Client) []string {
	t.Helper()
	got := &infrav1.OTCMachine{}
	if err := c.Get(context.Background(), ctrlclient.ObjectKey{Name: "m1", Namespace: "default"}, got); err != nil {
		t.Fatalf("get otcmachine: %v", err)
	}
	return got.Finalizers
}

func TestMachineReconcileDeleteWithInflightCreateJob(t *testing.T) {
	t.Run("create job still running -> requeue, finalizer kept", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == createJobPath {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":"RUNNING","job_id":"job-1"}`))
				return
			}
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}))
		defer srv.Close()

		r, ms := machineDeleteFixture(t, srv.URL, deletingOTCMachine("job-1"))
		res, err := r.reconcileDelete(context.Background(), ms)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.RequeueAfter == 0 {
			t.Fatal("expected requeue while the create job is still running")
		}
		if len(machineFinalizers(t, r.Client)) == 0 {
			t.Fatal("finalizer must not be removed while an instance may still materialize")
		}
	})

	t.Run("create job succeeded -> instance deleted, finalizer removed", func(t *testing.T) {
		deleteCalled := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == createJobPath:
				_, _ = w.Write([]byte(`{"status":"SUCCESS","job_id":"job-1","entities":{"sub_jobs":[{"entities":{"server_id":"srv-1"}}]}}`))
			case r.Method == http.MethodGet && r.URL.Path == "/cloudservers/srv-1":
				_, _ = w.Write([]byte(`{"server":{"id":"srv-1","status":"ACTIVE"}}`))
			case r.Method == http.MethodPost && r.URL.Path == instanceDeletePath:
				deleteCalled = true
				_, _ = w.Write([]byte(`{"job_id":"job-del"}`))
			case r.Method == http.MethodGet && r.URL.Path == "/jobs/job-del":
				_, _ = w.Write([]byte(`{"status":"SUCCESS","job_id":"job-del"}`))
			default:
				http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
			}
		}))
		defer srv.Close()

		r, ms := machineDeleteFixture(t, srv.URL, deletingOTCMachine("job-1"))
		reconcileDeleteUntilDone(t, r, ms)
		if !deleteCalled {
			t.Fatal("expected the instance produced by the create job to be deleted")
		}
		if len(machineFinalizers(t, r.Client)) != 0 {
			t.Fatal("expected finalizer to be removed after instance deletion")
		}
	})

	t.Run("create job failed -> nothing to delete, finalizer removed", func(t *testing.T) {
		deleteCalled := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == createJobPath:
				_, _ = w.Write([]byte(`{"status":"FAIL","job_id":"job-1","fail_reason":"quota exceeded"}`))
			case r.Method == http.MethodPost && r.URL.Path == instanceDeletePath:
				deleteCalled = true
				_, _ = w.Write([]byte(`{"job_id":"job-del"}`))
			default:
				http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
			}
		}))
		defer srv.Close()

		r, ms := machineDeleteFixture(t, srv.URL, deletingOTCMachine("job-1"))
		if _, err := r.reconcileDelete(context.Background(), ms); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if deleteCalled {
			t.Fatal("no instance exists after a failed create job; delete must not be submitted")
		}
		if len(machineFinalizers(t, r.Client)) != 0 {
			t.Fatal("expected finalizer to be removed after a failed create job")
		}
	})
}

func TestMachineReconcileDeleteDrainsPoolMemberFirst(t *testing.T) {
	// The ELB backend member must be deregistered BEFORE the instance is
	// deleted — the other way around leaves a dead backend in the pool for
	// the duration of the delete (CAPA drains first, too).
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == "/pools/pool-1/members/mem-1":
			calls = append(calls, "member-delete")
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/cloudservers/srv-1":
			_, _ = w.Write([]byte(`{"server":{"id":"srv-1","status":"ACTIVE"}}`))
		case r.Method == http.MethodPost && r.URL.Path == instanceDeletePath:
			calls = append(calls, "instance-delete")
			_, _ = w.Write([]byte(`{"job_id":"job-del"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/jobs/job-del":
			_, _ = w.Write([]byte(`{"status":"SUCCESS","job_id":"job-del"}`))
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	m := &infrav1.OTCMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "m1", Namespace: "default", Finalizers: []string{otcMachineFinalizer}},
	}
	instanceID, memberID := "srv-1", "mem-1"
	m.Status.InstanceID = &instanceID
	m.Status.PoolMemberID = &memberID

	r, ms := machineDeleteFixture(t, srv.URL, m)
	ms.OTCCluster.Status.Network.ControlPlaneLoadBalancer = &infrav1.LoadBalancerStatus{
		Type:   infrav1.LoadBalancerTypeDedicated,
		PoolID: "pool-1",
	}
	reconcileDeleteUntilDone(t, r, ms)

	if len(calls) < 2 || calls[0] != "member-delete" {
		t.Fatalf("expected pool member deregistration before instance delete, got call order %v", calls)
	}
	if len(machineFinalizers(t, r.Client)) != 0 {
		t.Fatal("expected finalizer removed after teardown")
	}
	for i, c := range calls[1:] {
		if c == "member-delete" {
			t.Fatalf("member delete repeated at position %d: %v", i+1, calls)
		}
	}
}
