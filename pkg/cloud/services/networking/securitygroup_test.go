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
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
)

// Neutron endpoints the SG fixtures exercise.
const (
	sgPath      = "/security-groups"
	sgRulesPath = "/security-group-rules"
	testSGName  = "c1-controlplane"
)

func sgClusterScope(srvURL string) *scope.ClusterScope {
	return &scope.ClusterScope{
		Cluster:    &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		OTCCluster: &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		OTCClient: &cloud.Client{Network: &golangsdk.ServiceClient{
			ProviderClient: &golangsdk.ProviderClient{},
			Endpoint:       srvURL + "/",
		}},
	}
}

// neutronSG renders a Neutron security group JSON object.
func neutronSG(id, description string, ruleObjs []map[string]any) map[string]any {
	return map[string]any{
		"id":                   id,
		"name":                 testSGName,
		"description":          description,
		"security_group_rules": ruleObjs,
	}
}

func TestReconcileAdoptedSecurityGroupCreatesMissingRules(t *testing.T) {
	// Crash between SG create and rule create leaves an adopted, rule-less SG.
	// Reconcile must converge it: every wanted rule missing from the group gets
	// created on the next pass.
	var ruleCreates []string
	desc := securityGroupDescription("default", "c1")
	sg := neutronSG("sg-1", desc, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == sgPath:
			_ = json.NewEncoder(w).Encode(map[string]any{"security_groups": []any{sg}})
		case r.Method == http.MethodGet && r.URL.Path == sgPath+"/sg-1":
			_ = json.NewEncoder(w).Encode(map[string]any{"security_group": sg})
		case r.Method == http.MethodPost && r.URL.Path == sgRulesPath:
			var body map[string]map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			ruleCreates = append(ruleCreates, fmt.Sprintf("%v", body["security_group_rule"]["port_range_min"]))
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"security_group_rule": map[string]any{"id": "r-new"}})
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	spec := infrav1.SecurityGroupSpec{
		Name: testSGName,
		Rules: []infrav1.SecurityGroupRule{
			{
				Direction: "ingress", Protocol: "tcp",
				PortRangeMin: ptr.To[int32](6443), PortRangeMax: ptr.To[int32](6443), RemoteIPPrefix: "0.0.0.0/0",
			},
			{
				Direction: "ingress", Protocol: "tcp",
				PortRangeMin: ptr.To[int32](22), PortRangeMax: ptr.To[int32](22), RemoteIPPrefix: "0.0.0.0/0",
			},
		},
	}
	got, err := reconcileSecurityGroup(sgClusterScope(srv.URL), spec)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.ID != "sg-1" {
		t.Fatalf("expected adoption of sg-1, got %q", got.ID)
	}
	if len(ruleCreates) != 2 {
		t.Fatalf("expected 2 missing rules to be created on the adopted SG, got %d (%v)", len(ruleCreates), ruleCreates)
	}
}

func TestReconcileAdoptedSecurityGroupIdempotentWhenRulesPresent(t *testing.T) {
	desc := securityGroupDescription("default", "c1")
	ruleObjs := []map[string]any{{
		"id": "r-1", "direction": "ingress", "ethertype": "IPv4", "protocol": "tcp",
		"port_range_min": 6443, "port_range_max": 6443, "remote_ip_prefix": "0.0.0.0/0",
	}}
	sg := neutronSG("sg-1", desc, ruleObjs)
	ruleCreated := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == sgPath:
			_ = json.NewEncoder(w).Encode(map[string]any{"security_groups": []any{sg}})
		case r.Method == http.MethodGet && r.URL.Path == sgPath+"/sg-1":
			_ = json.NewEncoder(w).Encode(map[string]any{"security_group": sg})
		case r.Method == http.MethodPost && r.URL.Path == sgRulesPath:
			ruleCreated = true
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"security_group_rule": map[string]any{"id": "r-dup"}})
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	spec := infrav1.SecurityGroupSpec{
		Name: testSGName,
		Rules: []infrav1.SecurityGroupRule{
			{
				Direction: "ingress", Protocol: "tcp",
				PortRangeMin: ptr.To[int32](6443), PortRangeMax: ptr.To[int32](6443), RemoteIPPrefix: "0.0.0.0/0",
			},
		},
	}
	if _, err := reconcileSecurityGroup(sgClusterScope(srv.URL), spec); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ruleCreated {
		t.Fatal("no rule create expected when all wanted rules already exist")
	}
}

func TestFindSecurityGroupSkipsForeignGroupWithSameName(t *testing.T) {
	// A pre-existing user SG that happens to carry our derived name must NOT be
	// adopted (we would inject rules into it and treat it as ours): only groups
	// carrying our description marker are adopted; otherwise a new SG is created.
	foreign := neutronSG("sg-user", "the user's own group", nil)
	created := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == sgPath:
			_ = json.NewEncoder(w).Encode(map[string]any{"security_groups": []any{foreign}})
		case r.Method == http.MethodPost && r.URL.Path == sgPath:
			created = true
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"security_group": neutronSG("sg-ours", securityGroupDescription("default", "c1"), nil),
			})
		case r.Method == http.MethodGet && r.URL.Path == sgPath+"/sg-ours":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"security_group": neutronSG("sg-ours", securityGroupDescription("default", "c1"), nil),
			})
		case r.Method == http.MethodPost && r.URL.Path == sgRulesPath:
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"security_group_rule": map[string]any{"id": "r-1"}})
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	got, err := reconcileSecurityGroup(sgClusterScope(srv.URL), infrav1.SecurityGroupSpec{Name: testSGName})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !created || got.ID != "sg-ours" {
		t.Fatalf("expected a fresh SG instead of adopting the foreign one, got ID=%q created=%v", got.ID, created)
	}
}

func TestSecurityGroupMarkerIsNamespaceQualified(t *testing.T) {
	// SG names are only cluster-qualified, and Neutron SGs are project-global:
	// without the namespace in the ownership marker, two same-named clusters in
	// different namespaces would adopt (and later delete) each other's groups.
	var createdDescription string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == sgPath:
			_ = json.NewEncoder(w).Encode(map[string]any{"security_groups": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == sgPath:
			var body struct {
				SecurityGroup struct {
					Description string `json:"description"`
				} `json:"security_group"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			createdDescription = body.SecurityGroup.Description
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"security_group": neutronSG("sg-1", createdDescription, nil),
			})
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	// Scope namespace is "default" (sgClusterScope); the marker must embed it.
	_, err := reconcileSecurityGroup(sgClusterScope(srv.URL), infrav1.SecurityGroupSpec{Name: testSGName})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(createdDescription, "default/c1") {
		t.Fatalf("SG ownership marker %q is not namespace-qualified (want it to contain %q)",
			createdDescription, "default/c1")
	}
}

func TestDefaultWorkerSGHasIntraClusterAllowRule(t *testing.T) {
	// Cross-node pod/CNI traffic (VXLAN, Geneve, node-to-node) needs an
	// intra-cluster allow: every machine joins both default SGs, so a self rule
	// on the worker SG covers the whole cluster.
	sgs := getDefaultSecurityGroups("c1", false, nil)
	var worker *infrav1.SecurityGroupSpec
	for i := range sgs {
		if sgs[i].Name == "c1-worker" {
			worker = &sgs[i]
		}
	}
	if worker == nil {
		t.Fatal("worker SG missing from defaults")
	}
	for _, r := range worker.Rules {
		if r.Direction == "ingress" && r.RemoteGroupID == selfSecurityGroup && r.Protocol == "" && r.PortRangeMin == nil {
			return // found the any-protocol self rule
		}
	}
	t.Fatalf("worker SG lacks an any-protocol self (intra-cluster) ingress rule: %+v", worker.Rules)
}

func TestDefaultControlPlaneSGName(t *testing.T) {
	if got := DefaultControlPlaneSGName("c1"); got != "c1-controlplane" {
		t.Errorf("DefaultControlPlaneSGName(%q) = %q, want %q", "c1", got, "c1-controlplane")
	}
}

func TestGetDefaultSecurityGroupsControlPlaneNameMatchesHelper(t *testing.T) {
	sgs := getDefaultSecurityGroups("c1", false, nil)
	var cp *infrav1.SecurityGroupSpec
	for i := range sgs {
		if sgs[i].Name == DefaultControlPlaneSGName("c1") {
			cp = &sgs[i]
		}
	}
	if cp == nil {
		t.Fatalf("no security group in defaults named %q (got names: %v)",
			DefaultControlPlaneSGName("c1"), sgNames(sgs))
	}
}

func sgNames(sgs []infrav1.SecurityGroupSpec) []string {
	names := make([]string, len(sgs))
	for i, sg := range sgs {
		names[i] = sg.Name
	}
	return names
}

// TestDefaultCPSGAllowedCIDRs proves spec.controlPlaneAllowedCIDRs replaces
// the 0.0.0.0/0 API-server rule with one 6443 rule per CIDR, while the LB
// health-probe rule (100.125.0.0/16) survives independently.
func TestDefaultCPSGAllowedCIDRs(t *testing.T) {
	sgs := getDefaultSecurityGroups("c1", true, []string{"203.0.113.0/24", "198.51.100.7/32"})
	var cp *infrav1.SecurityGroupSpec
	for i := range sgs {
		if sgs[i].Name == testSGName {
			cp = &sgs[i]
		}
	}
	if cp == nil {
		t.Fatal("control-plane SG missing from defaults")
	}
	var apiSources []string
	for _, r := range cp.Rules {
		if r.PortRangeMin != nil && *r.PortRangeMin == 6443 && r.RemoteIPPrefix != "" {
			apiSources = append(apiSources, r.RemoteIPPrefix)
		}
	}
	want := map[string]bool{"203.0.113.0/24": true, "198.51.100.7/32": true, "100.125.0.0/16": true}
	if len(apiSources) != len(want) {
		t.Fatalf("6443 rule sources = %v, want exactly %v", apiSources, want)
	}
	for _, s := range apiSources {
		if !want[s] {
			t.Errorf("unexpected 6443 source %q (0.0.0.0/0 must be gone)", s)
		}
	}
}

// TestDefaultCPSGAllowedCIDRsEmptyKeepsOpen: empty list keeps the current
// open default (0.0.0.0/0) — restriction is strictly opt-in.
func TestDefaultCPSGAllowedCIDRsEmptyKeepsOpen(t *testing.T) {
	sgs := getDefaultSecurityGroups("c1", false, nil)
	for _, sg := range sgs {
		if sg.Name != "c1-controlplane" {
			continue
		}
		for _, r := range sg.Rules {
			if r.PortRangeMin != nil && *r.PortRangeMin == 6443 && r.RemoteIPPrefix == "0.0.0.0/0" {
				return
			}
		}
	}
	t.Fatal("expected the open 0.0.0.0/0 6443 rule when no allowed CIDRs are set")
}

// TestBuildRuleCreateOpts pins the spec-rule → Neutron request mapping,
// in particular that the "self" sentinel resolves to the SG being created
// (node-to-node rules) and that RemoteGroupID/RemoteIPPrefix stay mutually
// exclusive on the wire.
func TestBuildRuleCreateOpts(t *testing.T) {
	tcp := "tcp"
	port := ptr.To[int32](6443)
	tests := []struct {
		name             string
		rule             infrav1.SecurityGroupRule
		wantRemoteGroup  string
		wantRemotePrefix string
	}{
		{
			name:            "self resolves to the SG's own ID",
			rule:            infrav1.SecurityGroupRule{Direction: "ingress", RemoteGroupID: selfSecurityGroup},
			wantRemoteGroup: "sg-own",
		},
		{
			name:            "explicit remote group passes through",
			rule:            infrav1.SecurityGroupRule{Direction: "ingress", RemoteGroupID: "sg-other"},
			wantRemoteGroup: "sg-other",
		},
		{
			name:             "no remote group falls back to the IP prefix",
			rule:             infrav1.SecurityGroupRule{Direction: "ingress", RemoteIPPrefix: "10.0.0.0/8"},
			wantRemotePrefix: "10.0.0.0/8",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildRuleCreateOpts("sg-own", tt.rule)
			if got.SecGroupID != "sg-own" {
				t.Errorf("SecGroupID = %q, want %q", got.SecGroupID, "sg-own")
			}
			if string(got.Direction) != tt.rule.Direction {
				t.Errorf("Direction = %q, want %q", got.Direction, tt.rule.Direction)
			}
			if got.RemoteGroupID != tt.wantRemoteGroup {
				t.Errorf("RemoteGroupID = %q, want %q", got.RemoteGroupID, tt.wantRemoteGroup)
			}
			if got.RemoteIPPrefix != tt.wantRemotePrefix {
				t.Errorf("RemoteIPPrefix = %q, want %q", got.RemoteIPPrefix, tt.wantRemotePrefix)
			}
		})
	}

	got := buildRuleCreateOpts("sg-own", infrav1.SecurityGroupRule{
		Direction: "ingress", Protocol: tcp, PortRangeMin: port, PortRangeMax: port, RemoteIPPrefix: "0.0.0.0/0",
	})
	if string(got.Protocol) != tcp {
		t.Errorf("Protocol = %q, want %q", got.Protocol, tcp)
	}
	if got.PortRangeMin == nil || *got.PortRangeMin != 6443 || got.PortRangeMax == nil || *got.PortRangeMax != 6443 {
		t.Errorf("port range = %v-%v, want 6443-6443", got.PortRangeMin, got.PortRangeMax)
	}
}
