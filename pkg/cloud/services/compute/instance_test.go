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
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/ecs/v1/cloudservers"
)

func TestExtractInternalIPs(t *testing.T) {
	addresses := map[string][]cloudservers.Address{
		"my-network": {
			{Addr: "10.0.0.5", Version: "4"},
		},
	}

	ips, _ := extractInternalAddrs(addresses)
	if len(ips) != 1 {
		t.Fatalf("expected 1 IP, got %d", len(ips))
	}
	if ips[0] != "10.0.0.5" {
		t.Fatalf("expected 10.0.0.5, got %s", ips[0])
	}
}

func TestExtractInternalIPsEmpty(t *testing.T) {
	ips, _ := extractInternalAddrs(map[string][]cloudservers.Address{})
	if len(ips) != 0 {
		t.Fatalf("expected 0 IPs, got %d", len(ips))
	}
}

func TestExtractInternalIPsIPv6Filtered(t *testing.T) {
	addresses := map[string][]cloudservers.Address{
		"my-network": {
			{Addr: "2001:db8::1", Version: "6"},
			{Addr: "10.0.0.5", Version: "4"},
		},
	}

	ips, _ := extractInternalAddrs(addresses)
	if len(ips) != 1 {
		t.Fatalf("expected 1 IP (IPv6 filtered), got %d", len(ips))
	}
	if ips[0] != "10.0.0.5" {
		t.Fatalf("expected 10.0.0.5, got %s", ips[0])
	}
}

func TestInterpretJobSuccess(t *testing.T) {
	js := &cloudservers.JobStatus{
		Status: "SUCCESS",
		Entities: cloudservers.JobEntity{
			SubJobs: []cloudservers.SubJob{
				{Entities: map[string]string{"server_id": "srv-123"}},
			},
		},
	}
	got := interpretJob(js, true)
	if got.Phase != JobSuccess {
		t.Fatalf("phase: got %q want %q", got.Phase, JobSuccess)
	}
	if got.ServerID != "srv-123" {
		t.Fatalf("serverID: got %q want srv-123", got.ServerID)
	}
	if got.FailReason != "" {
		t.Fatalf("failReason: got %q want empty string", got.FailReason)
	}
}

func TestInterpretJobSuccessNoSubJobsIsRunning(t *testing.T) {
	js := &cloudservers.JobStatus{Status: "SUCCESS"} // SubJobs empty
	got := interpretJob(js, true)
	if got.Phase != JobRunning {
		t.Fatalf("phase: got %q want %q (empty SubJobs must not panic)", got.Phase, JobRunning)
	}
}

func TestInterpretCreateJobFail(t *testing.T) {
	js := &cloudservers.JobStatus{Status: "FAIL", FailReason: "quota exceeded", ErrorCode: "Ecs.0001"}
	got := interpretJob(js, true)
	if got.Phase != JobFailed {
		t.Fatalf("phase: got %q want %q", got.Phase, JobFailed)
	}
	if got.FailReason == "" {
		t.Fatalf("failReason should be populated")
	}

	// Test ErrorCode fallback when FailReason is empty
	js2 := &cloudservers.JobStatus{Status: "FAIL", FailReason: "", ErrorCode: "Ecs.0001"}
	got2 := interpretJob(js2, true)
	if got2.Phase != JobFailed {
		t.Fatalf("fallback: phase got %q want %q", got2.Phase, JobFailed)
	}
	if got2.FailReason != "Ecs.0001" {
		t.Fatalf("fallback: failReason got %q want Ecs.0001", got2.FailReason)
	}
}

func TestInterpretJobRunning(t *testing.T) {
	statusLabels := map[string]string{
		"RUNNING": "RUNNING",
		"INIT":    "INIT",
		"":        "empty",
	}
	for status, label := range statusLabels {
		t.Run(label, func(t *testing.T) {
			got := interpretJob(&cloudservers.JobStatus{Status: status}, true)
			if got.Phase != JobRunning {
				t.Fatalf("status %q: got phase %q want %q", status, got.Phase, JobRunning)
			}
		})
	}
}

func TestGetJobSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/jobs/job-1" {
			http.Error(w, "unexpected path: "+r.URL.Path, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "SUCCESS",
			"job_id": "job-1",
			"entities": map[string]any{
				"sub_jobs": []map[string]any{
					{"entities": map[string]string{"server_id": "srv-xyz"}},
				},
			},
		})
	}))
	defer srv.Close()

	sc := &scope.MachineScope{OTCClient: &cloud.Client{
		ComputeV1: &golangsdk.ServiceClient{
			ProviderClient: &golangsdk.ProviderClient{},
			Endpoint:       srv.URL + "/",
		},
	}}

	got, err := GetCreateJob(sc.OTCClient, "job-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Phase != JobSuccess || got.ServerID != "srv-xyz" {
		t.Fatalf("got %+v, want SUCCESS/srv-xyz", got)
	}
}

// computeScope returns a MachineScope whose ComputeV1 client points at the
// given test server.
func computeScope(srvURL string) *scope.MachineScope {
	return &scope.MachineScope{OTCClient: &cloud.Client{
		ComputeV1: &golangsdk.ServiceClient{
			ProviderClient: &golangsdk.ProviderClient{},
			Endpoint:       srvURL + "/",
		},
	}}
}

// createScope returns a MachineScope wired for SubmitInstanceCreate: Nova
// (Compute) and ECS (ComputeV1) clients on the same test server, and the
// owning cluster in namespace "default".
func createScope(srvURL string) *scope.MachineScope {
	svc := func() *golangsdk.ServiceClient {
		return &golangsdk.ServiceClient{
			ProviderClient: &golangsdk.ProviderClient{},
			Endpoint:       srvURL + "/",
		}
	}
	return &scope.MachineScope{
		Cluster:    &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		OTCCluster: &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		Machine:    &clusterv1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "m1", Namespace: "default"}},
		OTCMachine: &infrav1.OTCMachine{
			ObjectMeta: metav1.ObjectMeta{Name: "m1", Namespace: "default"},
			Spec:       infrav1.OTCMachineSpec{Flavor: "s2.large.2", Image: infrav1.ImageRef{ID: "img-1"}},
		},
		OTCClient: &cloud.Client{Compute: svc(), ComputeV1: svc()},
	}
}

// instanceCreateInput is the minimal valid input for SubmitInstanceCreate.
var instanceCreateInput = ReconcileInstanceInput{VPCID: "vpc-1", SubnetID: "sub-1"}

// Endpoints the SubmitInstanceCreate fixtures exercise.
const (
	novaListPath  = "/servers/detail"            // Nova V2 list (orphan-recovery lookup)
	ecsCreatePath = "/cloudservers"              // ECS v1.1 async create
	foreignID     = "srv-other"                  // the same-name candidate instance
	ecsGetPath    = "/cloudservers/" + foreignID // ECS v1 detail (ownership-tag read)
)

func TestSubmitInstanceCreateStampsOwnershipTag(t *testing.T) {
	// ECS instances are found by bare Machine name at orphan recovery, and
	// Machine names are only cluster-qualified — the create must stamp an
	// ownership marker so recovery can tell this cluster's instance from a
	// same-named one in another namespace.
	var createBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == novaListPath:
			_ = json.NewEncoder(w).Encode(map[string]any{"servers": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == ecsCreatePath:
			_ = json.NewDecoder(r.Body).Decode(&createBody)
			_ = json.NewEncoder(w).Encode(map[string]any{"job_id": "job-1"})
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	jobID, _, err := SubmitInstanceCreate(createScope(srv.URL), instanceCreateInput)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if jobID != "job-1" {
		t.Fatalf("expected job-1, got %q", jobID)
	}
	server, _ := createBody["server"].(map[string]any)
	tags, _ := server["server_tags"].([]any)
	for _, raw := range tags {
		tag, _ := raw.(map[string]any)
		if tag["key"] == ownershipTagKey && tag["value"] == "default.c1" {
			return
		}
	}
	t.Fatalf("expected ownership server_tag %s=default.c1 on the create request, got %v",
		ownershipTagKey, server["server_tags"])
}

func TestSubmitInstanceCreateAdoptionGuardedByOwnershipTag(t *testing.T) {
	novaServer := map[string]any{"id": foreignID, "name": "m1"}
	ecsGet := func(tags []string) func(w http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			_ = json.NewEncoder(w).Encode(map[string]any{"server": map[string]any{
				"id": foreignID, "tags": tags,
			}})
		}
	}

	t.Run("same-name instance without marker is not adopted", func(t *testing.T) {
		created := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == novaListPath:
				_ = json.NewEncoder(w).Encode(map[string]any{"servers": []any{novaServer}})
			case r.Method == http.MethodGet && r.URL.Path == ecsGetPath:
				ecsGet([]string{"team=platform"})(w)
			case r.Method == http.MethodPost && r.URL.Path == ecsCreatePath:
				created = true
				_ = json.NewEncoder(w).Encode(map[string]any{"job_id": "job-1"})
			default:
				http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
			}
		}))
		defer srv.Close()

		_, instanceID, err := SubmitInstanceCreate(createScope(srv.URL), instanceCreateInput)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if instanceID == foreignID || !created {
			t.Fatalf("expected a fresh create instead of adopting the unmarked instance (id=%q created=%v)",
				instanceID, created)
		}
	})

	t.Run("same-name instance owned by another cluster is not adopted", func(t *testing.T) {
		created := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == novaListPath:
				_ = json.NewEncoder(w).Encode(map[string]any{"servers": []any{novaServer}})
			case r.Method == http.MethodGet && r.URL.Path == ecsGetPath:
				ecsGet([]string{ownershipTagKey + "=other-ns.c1"})(w)
			case r.Method == http.MethodPost && r.URL.Path == ecsCreatePath:
				created = true
				_ = json.NewEncoder(w).Encode(map[string]any{"job_id": "job-1"})
			default:
				http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
			}
		}))
		defer srv.Close()

		_, instanceID, err := SubmitInstanceCreate(createScope(srv.URL), instanceCreateInput)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if instanceID == foreignID || !created {
			t.Fatalf("expected a fresh create instead of adopting another cluster's instance (id=%q created=%v)",
				instanceID, created)
		}
	})

	t.Run("own marked instance is adopted", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == novaListPath:
				_ = json.NewEncoder(w).Encode(map[string]any{"servers": []any{novaServer}})
			case r.Method == http.MethodGet && r.URL.Path == ecsGetPath:
				ecsGet([]string{ownershipTagKey + "=default.c1"})(w)
			case r.Method == http.MethodPost && r.URL.Path == ecsCreatePath:
				t.Error("must not create when our own instance already exists")
			default:
				http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
			}
		}))
		defer srv.Close()

		jobID, instanceID, err := SubmitInstanceCreate(createScope(srv.URL), instanceCreateInput)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if jobID != "" || instanceID != foreignID {
			t.Fatalf("expected adoption of srv-other, got job=%q id=%q", jobID, instanceID)
		}
	})
}

func TestSubmitInstanceDeleteGoneIsNoOp(t *testing.T) {
	// An instance deleted out-of-band (console, quota cleanup) must not wedge
	// the Machine finalizer: SubmitInstanceDelete reports "already gone"
	// (empty job ID) without submitting a delete job.
	deleteCalled := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/cloudservers/srv-gone":
			http.Error(w, `{"error":{"code":"Ecs.0114","message":"instance not found"}}`, http.StatusNotFound)
		case r.Method == http.MethodPost && r.URL.Path == "/cloudservers/delete":
			deleteCalled = true
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"job_id":"job-del"}`))
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	jobID, err := SubmitInstanceDelete(computeScope(srv.URL).OTCClient, "srv-gone")
	if err != nil {
		t.Fatalf("expected nil error for already-deleted instance, got: %v", err)
	}
	if jobID != "" || deleteCalled {
		t.Fatalf("delete job must not be submitted for a missing instance (jobID=%q called=%v)", jobID, deleteCalled)
	}
}

func TestSubmitInstanceDeleteExisting(t *testing.T) {
	// Submit is non-blocking: it returns the job ID without polling the job.
	jobPolled := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/cloudservers/srv-1":
			_, _ = w.Write([]byte(`{"server":{"id":"srv-1","status":"ACTIVE"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/cloudservers/delete":
			_, _ = w.Write([]byte(`{"job_id":"job-del"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/jobs/job-del":
			jobPolled = true
			_, _ = w.Write([]byte(`{"status":"SUCCESS","job_id":"job-del"}`))
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	jobID, err := SubmitInstanceDelete(computeScope(srv.URL).OTCClient, "srv-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if jobID != "job-del" {
		t.Fatalf("expected job-del, got %q", jobID)
	}
	if jobPolled {
		t.Fatal("submit must not block on the delete job")
	}
}

func TestGetDeleteJob(t *testing.T) {
	cases := []struct {
		name, body, wantPhase string
	}{
		{"success", `{"status":"SUCCESS","job_id":"j"}`, JobSuccess},
		{"fail", `{"status":"FAIL","job_id":"j","fail_reason":"boom"}`, JobFailed},
		{"running", `{"status":"RUNNING","job_id":"j"}`, JobRunning},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			got, err := GetDeleteJob(computeScope(srv.URL).OTCClient, "j")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Phase != tc.wantPhase {
				t.Fatalf("phase: got %q want %q", got.Phase, tc.wantPhase)
			}
		})
	}
}

func TestSchedulerHintFor(t *testing.T) {
	if got := schedulerHintFor(""); got != nil {
		t.Errorf("empty server group id should yield nil hint, got %+v", got)
	}
	got := schedulerHintFor("sg-1")
	if got == nil || got.Group != "sg-1" {
		t.Fatalf("expected hint with Group=sg-1, got %+v", got)
	}
}
