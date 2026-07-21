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

// One-shot tool to list and force-delete orphaned OTC resources from failed cluster-api test runs.
//
// WARNING — BLAST RADIUS: this tool operates on the whole target project, not
// on a single cluster's resources.
//
//   - --force-delete deletes ALL NAT gateways it finds in the target project
//     (plus their SNAT rules), not just ones created by this provider.
//   - --delete-vpcs matches VPCs by broad name patterns ('-vpc', '-subnet',
//     cluster-style names) and deletes them together with their subnets —
//     a hand-made VPC with a matching name is deleted too.
//   - Without --project-name it targets the region's DEFAULT project (e.g.
//     eu-de), which may contain resources entirely unrelated to CAPI testing.
//
// Only run it against dedicated test projects, and prefer an explicit
// --project-name. Without the delete flags it only lists.
//
// Because of that blast radius, --force-delete and --delete-vpcs prompt for
// confirmation (type the target project name) after printing what they found;
// --yes skips the prompt for scripted use. Targeted --gw-id deletions are not
// guarded.
//
// Usage:
//
//	OTC_ACCESS_KEY=... OTC_SECRET_KEY=... OTC_DOMAIN_NAME=... \
//	  go run ./hack/otc-cleanup --region eu-de [--gw-id id1,id2,...] [--force-delete] [--delete-vpcs] [--yes]
//
// With --force-delete, deletes all NAT gateways found by known names.
// With --delete-vpcs, also attempts to delete all cluster-api-provider-otc VPCs and their subnets.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/d-velop/cluster-api-provider-otc/hack/internal/otcenv"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v1/subnets"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v1/vpcs"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v2/extensions/natgateways"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v2/extensions/snatrules"
)

// confirmProjectSweep makes the operator type the target project name before
// a project-wide destructive sweep runs. Anything else (including EOF on a
// non-interactive stdin without --yes) aborts.
func confirmProjectSweep(projectName string, destructive []string) bool {
	fmt.Printf("\nWARNING: %s sweep the ENTIRE project %q — every matching resource listed above, not one cluster's.\n",
		strings.Join(destructive, " and "), projectName)
	fmt.Printf("Type the project name %q to continue: ", projectName)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return false
	}
	return strings.TrimSpace(line) == projectName
}

//nolint:gocyclo // one-off operator cleanup tool; linear flag-driven flow.
func main() {
	region := flag.String("region", "eu-de", "OTC region (used for IAM endpoint and service clients)")
	projectName := flag.String("project-name", "", "OTC project name (e.g. eu-de_capi-dev); defaults to region if empty")
	gwIDsFlag := flag.String("gw-id", "", "Comma-separated NAT gateway IDs to delete")
	forceDelete := flag.Bool("force-delete", false, "Try to delete all found NAT gateways")
	deleteVPCs := flag.Bool("delete-vpcs", false,
		"Delete all cluster-api VPCs (names containing '-subnet', '-vpc', or cluster patterns)")
	yes := flag.Bool("yes", false,
		"Skip the interactive confirmation --force-delete/--delete-vpcs otherwise require")
	flag.Parse()
	if *projectName == "" {
		*projectName = *region
	}

	client, err := otcenv.ClientFor(*region, *projectName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: failed to create OTC client: %v\n", err)
		os.Exit(1)
	}

	// ── NAT gateways ────────────────────────────────────────────────────────
	pages, err := natgateways.List(client.NAT, natgateways.ListOpts{}).AllPages()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error listing NAT gateways: %v\n", err)
	}
	allGWs, _ := natgateways.ExtractNatGateways(pages)
	fmt.Printf("NAT gateways (%d total):\n", len(allGWs))
	for _, g := range allGWs {
		fmt.Printf("  id=%-40s  name=%-35s  status=%-15s  routerID=%s\n",
			g.ID, g.Name, g.Status, g.RouterID)
	}

	// ── SNAT rules ──────────────────────────────────────────────────────────
	allRules, err := snatrules.List(client.NAT, snatrules.ListOpts{})
	if err == nil && len(allRules) > 0 {
		fmt.Printf("\nSNAT rules (%d):\n", len(allRules))
		for _, r := range allRules {
			fmt.Printf("  id=%-40s  natGW=%-40s  status=%s\n", r.ID, r.NatGatewayID, r.Status)
		}
	}

	// ── VPCs ────────────────────────────────────────────────────────────────
	vpcList, _ := vpcs.List(client.NetworkV1, vpcs.ListOpts{})
	fmt.Printf("\nVPCs (%d):\n", len(vpcList))
	for _, v := range vpcList {
		fmt.Printf("  id=%-40s  name=%s\n", v.ID, v.Name)
	}

	// ── Deletions ────────────────────────────────────────────────────────────
	// The project-wide sweep flags are guarded: everything they would touch is
	// listed above, so the operator confirms against the actual inventory.
	// Targeted --gw-id deletions (explicit IDs) run unguarded.
	if (*forceDelete || *deleteVPCs) && !*yes {
		var destructive []string
		if *forceDelete {
			destructive = append(destructive, "--force-delete")
		}
		if *deleteVPCs {
			destructive = append(destructive, "--delete-vpcs")
		}
		if !confirmProjectSweep(*projectName, destructive) {
			fmt.Fprintln(os.Stderr, "aborted: confirmation did not match the project name (use --yes to skip the prompt)")
			os.Exit(1)
		}
	}

	toDeleteGW := []string{}
	if *gwIDsFlag != "" {
		for id := range strings.SplitSeq(*gwIDsFlag, ",") {
			id = strings.TrimSpace(id)
			if id != "" {
				toDeleteGW = append(toDeleteGW, id)
			}
		}
	}
	if *forceDelete {
		for _, g := range allGWs {
			toDeleteGW = append(toDeleteGW, g.ID)
		}
	}

	for _, id := range toDeleteGW {
		fmt.Printf("\nDeleting SNAT rules for gateway %s ...\n", id)
		for _, r := range allRules {
			if r.NatGatewayID == id {
				if err := snatrules.Delete(client.NAT, r.ID); err != nil {
					fmt.Fprintf(os.Stderr, "  SNAT delete error: %v\n", err)
				} else {
					fmt.Printf("  deleted SNAT rule %s\n", r.ID)
				}
			}
		}
		fmt.Printf("Deleting NAT gateway %s ...\n", id)
		if err := natgateways.Delete(client.NAT, id).ExtractErr(); err != nil {
			fmt.Fprintf(os.Stderr, "  error: %v\n", err)
		} else {
			fmt.Println("  deleted.")
		}
		time.Sleep(2 * time.Second)
	}

	if *deleteVPCs {
		fmt.Println("\n── Deleting cluster-api VPCs and their subnets ──")
		for _, v := range vpcList {
			// Only touch VPCs that look like cluster-api managed ones
			if !strings.Contains(v.Name, "-vpc") &&
				!strings.HasSuffix(v.Name, "-cp") &&
				!strings.Contains(v.Name, "test") &&
				!strings.Contains(v.Name, "capi") &&
				!strings.Contains(v.Name, "nat") &&
				!strings.Contains(v.Name, "diag") &&
				!strings.Contains(v.Name, "fix") &&
				!strings.Contains(v.Name, "ep-") {
				fmt.Printf("  skipping VPC %s (%s) — doesn't look like a test VPC\n", v.ID, v.Name)
				continue
			}
			fmt.Printf("\nVPC %s (%s):\n", v.ID, v.Name)

			// Delete all subnets (retry until none remain or nothing changes)
			for range 5 {
				subList, _ := subnets.List(client.NetworkV1, subnets.ListOpts{VpcID: v.ID})
				if len(subList) == 0 {
					break
				}
				deleted := 0
				for _, s := range subList {
					fmt.Printf("  deleting subnet %s (%s) ...", s.ID, s.Name)
					if err := subnets.Delete(client.NetworkV1, v.ID, s.ID).ExtractErr(); err != nil {
						fmt.Fprintf(os.Stderr, " error: %v\n", err)
					} else {
						fmt.Println(" ok")
						deleted++
					}
					time.Sleep(1 * time.Second)
				}
				if deleted == 0 {
					break // nothing we can delete (all blocked by stuck resources)
				}
				time.Sleep(3 * time.Second)
			}

			// Delete VPC (retry a few times to let subnet deletes settle)
			for attempt := range 3 {
				fmt.Printf("  deleting VPC %s (attempt %d) ...", v.ID, attempt+1)
				if err := vpcs.Delete(client.NetworkV1, v.ID).ExtractErr(); err != nil {
					fmt.Fprintf(os.Stderr, " error: %v\n", err)
					time.Sleep(5 * time.Second)
				} else {
					fmt.Println(" ok")
					break
				}
			}
		}
	}
}
