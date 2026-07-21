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

// evs-probe checks whether an EVS volume exists (throwaway verification tool).
// Credentials via env (see hack/internal/otcenv). Usage:
//
//	OTC_ACCESS_KEY=.. OTC_SECRET_KEY=.. OTC_DOMAIN_NAME=.. \
//	  OTC_PROJECT_NAME=.. go run ./hack/evs-probe <volume-id>
package main

import (
	"fmt"
	"os"

	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack"

	"github.com/d-velop/cluster-api-provider-otc/hack/internal/otcenv"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: evs-probe <volume-id>")
		os.Exit(2)
	}
	c, err := otcenv.Client()
	if err != nil {
		fmt.Fprintf(os.Stderr, "FATAL: %v\n", err)
		os.Exit(1)
	}
	// Block storage is not one of the provider's service clients (cloud.Client
	// stays provider-scoped) — build it locally from the shared provider client.
	client, err := openstack.NewBlockStorageV2(c.Provider, golangsdk.EndpointOpts{Region: c.Credentials.Region})
	if err != nil {
		fmt.Fprintf(os.Stderr, "FATAL: block storage client: %v\n", err)
		os.Exit(1)
	}
	var out struct {
		Volume struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			AZ     string `json:"availability_zone"`
			Size   int    `json:"size"`
		} `json:"volume"`
	}
	_, err = client.Get(client.ServiceURL("volumes", os.Args[1]), &out, nil)
	if err != nil {
		if _, ok := err.(golangsdk.ErrDefault404); ok {
			fmt.Println("VOLUME NOT FOUND (404)")
			os.Exit(0)
		}
		panic(err)
	}
	fmt.Printf("VOLUME EXISTS: id=%s status=%s az=%s size=%dGi\n",
		out.Volume.ID, out.Volume.Status, out.Volume.AZ, out.Volume.Size)
}
