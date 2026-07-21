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

// One-off: probe whether the OTC credential can create a server group with the
// anti-affinity policy (the feature's open risk). Creates then deletes a
// throwaway group. Usage:
//
//	OTC_ACCESS_KEY=.. OTC_SECRET_KEY=.. OTC_DOMAIN_NAME=.. \
//	  OTC_PROJECT_NAME=eu-de_capi-dev OTC_REGION=eu-de go run ./hack/sg-probe
//
// Credentials via env (see hack/internal/otcenv).
package main

import (
	"fmt"
	"os"

	"github.com/d-velop/cluster-api-provider-otc/hack/internal/otcenv"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/compute/v2/extensions/servergroups"
)

func main() {
	c, err := otcenv.Client()
	if err != nil {
		fmt.Printf("FATAL client: %v\n", err)
		os.Exit(1)
	}

	// 1) list (was 403 before the permission grant)
	pages, err := servergroups.List(c.Compute).AllPages()
	if err != nil {
		fmt.Printf("LIST FAILED (permission still missing?): %v\n", err)
		os.Exit(1)
	}
	existing, _ := servergroups.ExtractServerGroups(pages)
	fmt.Printf("LIST ok: %d existing server groups\n", len(existing))

	// 2) create with anti-affinity (the open-risk policy)
	sg, err := servergroups.Create(c.Compute, servergroups.CreateOpts{
		Name:     "capi-probe-anti-affinity",
		Policies: []string{"anti-affinity"},
	}).Extract()
	if err != nil {
		fmt.Printf("CREATE anti-affinity REJECTED: %v\n", err)
		os.Exit(2)
	}
	fmt.Printf("CREATE ok: anti-affinity ACCEPTED, id=%s policies=%v\n", sg.ID, sg.Policies)

	// 3) clean up
	if err := servergroups.Delete(c.Compute, sg.ID).ExtractErr(); err != nil {
		fmt.Printf("WARN: cleanup delete failed for %s: %v\n", sg.ID, err)
		os.Exit(3)
	}
	fmt.Printf("DELETE ok: probe group %s removed\n", sg.ID)
	fmt.Println("RESULT: anti-affinity is supported on this project/region.")
}
