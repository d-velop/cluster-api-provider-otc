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

// One-off: verify ECS server-group membership and host placement. Lists all
// server groups, and for each prints its members with each member's AZ + HostID,
// then reports whether the members landed on DISTINCT hosts (the anti-affinity
// invariant). Usage:
//
//	OTC_ACCESS_KEY=.. OTC_SECRET_KEY=.. OTC_DOMAIN_NAME=.. \
//	  OTC_PROJECT_NAME=eu-de_capi-dev OTC_REGION=eu-de go run ./hack/sg-members
//
// Credentials via env (see hack/internal/otcenv).
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/d-velop/cluster-api-provider-otc/hack/internal/otcenv"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/compute/v2/extensions/servergroups"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/ecs/v1/cloudservers"
)

func main() {
	filter := os.Getenv("SG_NAME_FILTER") // optional substring filter
	c, err := otcenv.Client()
	if err != nil {
		fmt.Printf("FATAL client: %v\n", err)
		os.Exit(1)
	}

	pages, err := servergroups.List(c.Compute).AllPages()
	if err != nil {
		fmt.Printf("FATAL list server groups: %v\n", err)
		os.Exit(1)
	}
	groups, err := servergroups.ExtractServerGroups(pages)
	if err != nil {
		fmt.Printf("FATAL extract: %v\n", err)
		os.Exit(1)
	}

	shown := 0
	for _, g := range groups {
		if filter != "" && !strings.Contains(g.Name, filter) {
			continue
		}
		shown++
		fmt.Printf("\n=== server group %q (id=%s policies=%v) — %d member(s) ===\n",
			g.Name, g.ID, g.Policies, len(g.Members))
		hosts := map[string]int{}
		for _, mid := range g.Members {
			az, host := "?", "?"
			if d, err := cloudservers.Get(c.ComputeV1, mid).Extract(); err == nil {
				az, host = d.AvailabilityZone, d.HostID
			}
			hosts[host]++
			fmt.Printf("  member %s  az=%-10s host=%s\n", mid, az, host)
		}
		if len(g.Members) < 2 {
			fmt.Printf("  (fewer than 2 members — distinct-host check N/A)\n")
			continue
		}
		if len(hosts) == len(g.Members) {
			fmt.Printf("  RESULT: PASS — all %d members on DISTINCT hosts (anti-affinity honored)\n", len(g.Members))
		} else {
			fmt.Printf("  RESULT: FAIL — %d members share only %d host(s): %v\n", len(g.Members), len(hosts), hosts)
		}
	}
	if shown == 0 {
		fmt.Printf("no server groups matched (filter=%q, total=%d)\n", filter, len(groups))
	}
}
