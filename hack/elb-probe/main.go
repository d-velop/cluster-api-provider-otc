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

// Command elb-probe checks whether the OTC shared/classic ELB v2 (Neutron
// LBaaS v2) API is reachable in a given region/project, alongside the dedicated
// ELB v3 endpoint. Non-destructive: authenticates and lists only.
//
// Usage (credentials via env, never printed; see hack/internal/otcenv):
//
//	OTC_ACCESS_KEY=... OTC_SECRET_KEY=... OTC_DOMAIN_NAME=... \
//	  OTC_PROJECT_NAME=... OTC_REGION=eu-de \
//	  OTC_SECURITY_TOKEN=...  # required only for temporary AK/SK (otc-auth; see hack/terraform/bootstrap) \
//	  go run ./hack/elb-probe
package main

import (
	"fmt"
	"os"
	"strings"

	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/identity/v3/roles"
	lbv2 "github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v2/extensions/lbaas_v2/loadbalancers"

	"github.com/d-velop/cluster-api-provider-otc/hack/internal/otcenv"
)

func main() {
	// cloud.NewClient builds all provider service clients, ELB v2/v3 included —
	// a region/project without the shared ELB v2 catalog entry surfaces here as
	// a client error rather than the per-endpoint probe below.
	c, err := otcenv.Client()
	if err != nil {
		fmt.Printf("FATAL: %v\n", err)
		os.Exit(2)
	}
	fmt.Printf("auth OK  region=%s projectID=%s\n", c.Credentials.Region, c.Provider.ProjectID)

	listELBRoles(c.Provider)

	// --- dedicated ELB v3 (what the provider uses today) ---
	fmt.Printf("ELBv3 (dedicated): endpoint=%s\n", c.LoadBalancer.ResourceBase)

	// --- shared / classic ELB v2 (Neutron LBaaS v2) ---
	v2 := c.LoadBalancerV2
	fmt.Printf("ELBv2 (shared):   endpoint=%s\n", v2.ResourceBase)

	pages, err := lbv2.List(v2, lbv2.ListOpts{}).AllPages()
	if err != nil {
		fmt.Printf("ELBv2 (shared):   list FAILED: %v\n", err)
		fmt.Println("VERDICT: v2 endpoint present but API rejected the call — likely disabled/deprecated for this project.")
		os.Exit(1)
	}
	lbs, err := lbv2.ExtractLoadBalancers(pages)
	if err != nil {
		fmt.Printf("ELBv2 (shared):   extract FAILED: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("ELBv2 (shared):   list OK — %d existing shared LB(s)\n", len(lbs))
	fmt.Println("VERDICT: shared ELB v2 API is reachable in this region/project.")
}

// listELBRoles prints OTC IAM system roles whose name mentions ELB, so we can
// find the exact system_all_N identifier for ELB FullAccess to assign in
// terraform. Best-effort: skipped silently if the credential can't read IAM.
func listELBRoles(provider *golangsdk.ProviderClient) {
	idClient, err := openstack.NewIdentityV3(provider, golangsdk.EndpointOpts{})
	if err != nil {
		fmt.Printf("roles: identity client error: %v\n", err)
		return
	}
	pages, err := roles.List(idClient, roles.ListOpts{}).AllPages()
	if err != nil {
		fmt.Printf("roles: list not permitted by this credential (%v) — run with a privileged identity to enumerate\n", err)
		return
	}
	all, err := roles.ExtractRoles(pages)
	if err != nil {
		fmt.Printf("roles: extract error: %v\n", err)
		return
	}
	fmt.Println("--- IAM roles mentioning ELB ---")
	for _, r := range all {
		dn, _ := r.Extra["display_name"].(string)
		desc, _ := r.Extra["description"].(string)
		hay := strings.ToLower(r.Name + " " + dn + " " + desc)
		if strings.Contains(hay, "elb") || strings.Contains(hay, "load balanc") {
			fmt.Printf("  name=%s display_name=%q desc=%q\n", r.Name, dn, desc)
		}
	}
}
