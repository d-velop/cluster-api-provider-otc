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

// One-off: list ECS instances in the project via Nova v2 (capi_user creds).
// Credentials via env (see hack/internal/otcenv). Usage:
//
//	OTC_ACCESS_KEY=.. OTC_SECRET_KEY=.. OTC_DOMAIN_NAME=.. \
//	  OTC_PROJECT_NAME=eu-de_capi-dev OTC_REGION=eu-de go run ./hack/ecs-list
package main

import (
	"fmt"
	"os"

	"github.com/d-velop/cluster-api-provider-otc/hack/internal/otcenv"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/compute/v2/servers"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/ecs/v1/cloudservers"
)

func main() {
	c, err := otcenv.Client()
	if err != nil {
		fmt.Printf("FATAL: %v\n", err)
		os.Exit(1)
	}
	pages, err := servers.List(c.Compute, servers.ListOpts{}).AllPages()
	if err != nil {
		fmt.Printf("FATAL list: %v\n", err)
		os.Exit(1)
	}
	list, err := servers.ExtractServers(pages)
	if err != nil {
		fmt.Printf("FATAL extract: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("=== %d ECS instances in project %s ===\n", len(list), c.Credentials.ProjectName)
	fmt.Printf("  %-32s %-10s %-10s %-16s %s\n", "NAME", "STATUS", "AZ", "HOSTID", "ID")
	for _, s := range list {
		az, hostID := "?", "?"
		if d, err := cloudservers.Get(c.ComputeV1, s.ID).Extract(); err == nil {
			az, hostID = d.AvailabilityZone, d.HostID
		}
		fmt.Printf("  %-32s %-10s %-10s %-16s %s\n", s.Name, s.Status, az, hostID, s.ID)
	}
}
