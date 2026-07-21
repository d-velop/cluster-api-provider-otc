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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
)

func TestNATGatewaySubnetCIDR(t *testing.T) {
	cases := []struct {
		vpcCIDR string
		want    string
		wantErr bool
	}{
		// Last /28 of the VPC CIDR: far from the low ranges users typically
		// allocate their subnets in.
		{vpcCIDR: "192.168.0.0/16", want: "192.168.255.240/28"},
		{vpcCIDR: "10.0.0.0/8", want: "10.255.255.240/28"},
		{vpcCIDR: "10.1.2.0/24", want: "10.1.2.240/28"},
		{vpcCIDR: "172.16.0.0/12", want: "172.31.255.240/28"},
		{vpcCIDR: "10.0.0.0/28", want: "10.0.0.0/28"},
		{vpcCIDR: "10.0.0.0/29", wantErr: true}, // VPC too small for a /28
		{vpcCIDR: "not-a-cidr", wantErr: true},
	}
	for _, tc := range cases {
		got, err := natGatewaySubnetCIDR(tc.vpcCIDR)
		if tc.wantErr {
			if err == nil {
				t.Errorf("%s: expected error, got %q", tc.vpcCIDR, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: unexpected error: %v", tc.vpcCIDR, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s: got %q want %q", tc.vpcCIDR, got, tc.want)
		}
	}
}

func subnetClusterScope(srvURL string) *scope.ClusterScope {
	return &scope.ClusterScope{
		Cluster:    &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		OTCCluster: &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		// The v1 subnet API prefixes paths with the project ID.
		OTCClient: &cloud.Client{NetworkV1: &golangsdk.ServiceClient{
			ProviderClient: &golangsdk.ProviderClient{ProjectID: "pid"},
			Endpoint:       srvURL + "/",
		}},
	}
}

// subnetCreateServer serves an empty subnet list and captures the create body.
func subnetCreateServer(t *testing.T, captured *map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/pid/subnets":
			_ = json.NewEncoder(w).Encode(map[string]any{"subnets": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == "/pid/subnets":
			var body map[string]map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			*captured = body["subnet"]
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"subnet": map[string]any{"id": "sub-1"}})
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	}))
}

func TestReconcileSubnetDNSDefaultsAndOverride(t *testing.T) {
	t.Run("defaults to OTC internal resolvers", func(t *testing.T) {
		var captured map[string]any
		srv := subnetCreateServer(t, &captured)
		defer srv.Close()
		_, err := reconcileSubnet(subnetClusterScope(srv.URL), "vpc-1", infrav1.SubnetSpec{Name: "s1", CIDR: "10.0.0.0/24"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if captured["primary_dns"] != DefaultPrimaryDNS || captured["secondary_dns"] != DefaultSecondaryDNS {
			t.Fatalf("expected default DNS %s/%s, got %v/%v",
				DefaultPrimaryDNS, DefaultSecondaryDNS, captured["primary_dns"], captured["secondary_dns"])
		}
	})

	t.Run("spec.dns overrides", func(t *testing.T) {
		var captured map[string]any
		srv := subnetCreateServer(t, &captured)
		defer srv.Close()
		spec := infrav1.SubnetSpec{Name: "s1", CIDR: "10.0.0.0/24", DNS: []string{"10.0.0.2", "10.0.0.3"}}
		if _, err := reconcileSubnet(subnetClusterScope(srv.URL), "vpc-1", spec); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if captured["primary_dns"] != "10.0.0.2" || captured["secondary_dns"] != "10.0.0.3" {
			t.Fatalf("expected overridden DNS, got %v/%v", captured["primary_dns"], captured["secondary_dns"])
		}
	})
}
