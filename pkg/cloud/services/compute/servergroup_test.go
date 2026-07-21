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
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

func novaTestClient(srv *httptest.Server) *cloud.Client {
	return &cloud.Client{Compute: &golangsdk.ServiceClient{
		ProviderClient: &golangsdk.ProviderClient{},
		Endpoint:       srv.URL + "/",
	}}
}

func machineWithLabels(labels map[string]string) *clusterv1.Machine {
	return &clusterv1.Machine{ObjectMeta: metav1.ObjectMeta{Labels: labels}}
}

func TestServerGroupNameForMachine(t *testing.T) {
	cases := []struct {
		name    string
		machine *clusterv1.Machine
		want    string
	}{
		// Namespace-qualified: two clusters with the same name in different
		// namespaces of one OTC project must not share (and destroy) each
		// other's server groups.
		{
			"control plane",
			machineWithLabels(map[string]string{clusterv1.MachineControlPlaneLabel: ""}),
			"ns1-c1-control-plane",
		},
		{
			"worker deployment",
			machineWithLabels(map[string]string{clusterv1.MachineDeploymentNameLabel: "md-a"}),
			"ns1-c1-md-md-a",
		},
		{"standalone (no pool labels)", machineWithLabels(map[string]string{"foo": "bar"}), ""},
		{"nil machine", nil, ""},
	}
	for _, c := range cases {
		if got := ServerGroupNameForMachine("ns1", "c1", c.machine); got != c.want {
			t.Errorf("%s: ServerGroupNameForMachine = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestFindOrCreateServerGroupReusesExisting(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			t.Errorf("must not POST when a group already exists")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"server_groups": []map[string]any{
				{"id": "sg-existing", "name": "c1-control-plane", "policies": []string{"anti-affinity"}},
			},
		})
	}))
	defer srv.Close()

	id, err := FindOrCreateServerGroup(novaTestClient(srv), "c1-control-plane", "anti-affinity")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if id != "sg-existing" {
		t.Fatalf("got %q, want sg-existing", id)
	}
}

func TestFindOrCreateServerGroupCreatesWhenAbsent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"server_groups": []map[string]any{}})
			return
		}
		// POST /os-server-groups
		var body map[string]map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		pols, _ := body["server_group"]["policies"].([]any)
		if len(pols) != 1 || pols[0] != "anti-affinity" {
			http.Error(w, "expected anti-affinity policy", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"server_group": map[string]any{"id": "sg-new", "name": body["server_group"]["name"], "policies": pols},
		})
	}))
	defer srv.Close()

	id, err := FindOrCreateServerGroup(novaTestClient(srv), "c1-md-md-a", "anti-affinity")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if id != "sg-new" {
		t.Fatalf("got %q, want sg-new", id)
	}
}

// A burst of same-pool machines (MaxConcurrentReconciles) must converge on ONE
// server group. Without the per-name lock they would all list-miss and all POST,
// producing duplicate groups that fragment anti-affinity membership.
func TestFindOrCreateServerGroupConcurrentNoDuplicate(t *testing.T) {
	var mu sync.Mutex
	var created []map[string]any
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"server_groups": created})
			return
		}
		posts++
		var body map[string]map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		name, _ := body["server_group"]["name"].(string)
		id := fmt.Sprintf("sg-%d", posts)
		g := map[string]any{"id": id, "name": name, "policies": []string{"anti-affinity"}}
		created = append(created, g)
		_ = json.NewEncoder(w).Encode(map[string]any{"server_group": g})
	}))
	defer srv.Close()

	const n = 8
	var wg sync.WaitGroup
	ids := make([]string, n)
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ids[i], errs[i] = FindOrCreateServerGroup(novaTestClient(srv), "c1-md-burst", "anti-affinity")
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("call %d: unexpected error: %v", i, err)
		}
	}
	mu.Lock()
	gotPosts := posts
	mu.Unlock()
	if gotPosts != 1 {
		t.Fatalf("expected exactly 1 POST (no duplicate group), got %d", gotPosts)
	}
	for i := 1; i < n; i++ {
		if ids[i] != ids[0] {
			t.Fatalf("all callers must converge on one group id, got %v", ids)
		}
	}
}

func TestFindOrCreateServerGroupNilClient(t *testing.T) {
	if _, err := FindOrCreateServerGroup(&cloud.Client{}, "c1-control-plane", "anti-affinity"); err == nil {
		t.Fatal("expected error when Compute client is nil")
	}
}

// listHandler returns an HTTP handler that serves the given server groups on
// GET and dispatches DELETEs to del (which records the id and sets the status).
func sgTestServer(t *testing.T, groups []map[string]any, del func(id string, w http.ResponseWriter)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"server_groups": groups})
			return
		}
		parts := strings.Split(strings.TrimRight(r.URL.Path, "/"), "/")
		del(parts[len(parts)-1], w)
	}))
}

func TestDeleteServerGroupsForClusterMatchesOnlyOwnShapes(t *testing.T) {
	var deleted []string
	// Includes a sibling cluster (c1-2), an unrelated user group (c1-backup),
	// and another cluster (c2) — none of which belong to cluster "c1".
	groups := []map[string]any{
		{"id": "sg-cp", "name": "ns1-c1-control-plane"},
		{"id": "sg-md", "name": "ns1-c1-md-md-a"},
		{"id": "sg-sibling-cp", "name": "ns1-c1-2-control-plane"},
		{"id": "sg-user", "name": "ns1-c1-backup"},
		{"id": "sg-other", "name": "ns1-c2-control-plane"},
		// Same cluster name, different namespace: must survive c1/ns1 teardown.
		{"id": "sg-other-ns", "name": "ns2-c1-control-plane"},
	}
	srv := sgTestServer(t, groups, func(id string, w http.ResponseWriter) {
		deleted = append(deleted, id)
		w.WriteHeader(http.StatusNoContent)
	})
	defer srv.Close()

	if err := DeleteServerGroupsForCluster(novaTestClient(srv), "ns1", "c1"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(deleted) != 2 {
		t.Fatalf("expected exactly 2 deletes (c1's own groups), got %v", deleted)
	}
	for _, id := range deleted {
		if id != "sg-cp" && id != "sg-md" {
			t.Fatalf("deleted a group not owned by c1: %q (all: %v)", id, deleted)
		}
	}
}

func TestDeleteServerGroupsForCluster404Tolerant(t *testing.T) {
	srv := sgTestServer(t,
		[]map[string]any{{"id": "sg-cp", "name": "ns1-c1-control-plane"}},
		func(id string, w http.ResponseWriter) {
			http.Error(w, `{"itemNotFound":{"code":404}}`, http.StatusNotFound)
		})
	defer srv.Close()

	if err := DeleteServerGroupsForCluster(novaTestClient(srv), "ns1", "c1"); err != nil {
		t.Errorf("404 on delete must be tolerated, got %v", err)
	}
}

// A genuine (non-404) delete error must be surfaced, but only after every
// matching group has still been attempted (best-effort teardown).
func TestDeleteServerGroupsForClusterSurfacesFirstErrorAfterAttemptingAll(t *testing.T) {
	var deleted []string
	srv := sgTestServer(t,
		[]map[string]any{
			{"id": "sg-cp", "name": "ns1-c1-control-plane"},
			{"id": "sg-md", "name": "ns1-c1-md-md-a"},
		},
		func(id string, w http.ResponseWriter) {
			deleted = append(deleted, id)
			if id == "sg-cp" {
				http.Error(w, `{"conflict":{"code":409}}`, http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	defer srv.Close()

	err := DeleteServerGroupsForCluster(novaTestClient(srv), "ns1", "c1")
	if err == nil {
		t.Fatal("expected the non-404 delete error to be surfaced, got nil")
	}
	if len(deleted) != 2 {
		t.Fatalf("both matching groups must be attempted despite the error, got %v", deleted)
	}
}

func TestDeleteServerGroupsForClusterEmptyNameNoOp(t *testing.T) {
	srv := sgTestServer(t, nil, func(id string, w http.ResponseWriter) {
		t.Errorf("no request expected for empty cluster name, got delete of %q", id)
		w.WriteHeader(http.StatusInternalServerError)
	})
	defer srv.Close()
	if err := DeleteServerGroupsForCluster(novaTestClient(srv), "ns1", ""); err != nil {
		t.Errorf("empty cluster name must be a no-op returning nil, got %v", err)
	}
}

func TestDeleteServerGroupsForClusterNilClient(t *testing.T) {
	if err := DeleteServerGroupsForCluster(&cloud.Client{}, "ns1", "c1"); err == nil {
		t.Fatal("expected error when Compute client is nil")
	}
}
