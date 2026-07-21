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

// One-off: delete a single ECS instance by ID (capi_user creds). Waits for the
// delete job to finish. Guard: refuses unless OTC_DELETE_ID is set.
// Credentials via env (see hack/internal/otcenv). Usage:
//
//	OTC_ACCESS_KEY=.. OTC_SECRET_KEY=.. OTC_DOMAIN_NAME=.. \
//	  OTC_PROJECT_NAME=eu-de_capi-dev OTC_DELETE_ID=<id> go run ./hack/ecs-del
package main

import (
	"fmt"
	"os"

	"github.com/d-velop/cluster-api-provider-otc/hack/internal/otcenv"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/ecs/v1/cloudservers"
)

func main() {
	id := os.Getenv("OTC_DELETE_ID")
	if id == "" {
		fmt.Println("refusing: OTC_DELETE_ID not set")
		os.Exit(2)
	}
	c, err := otcenv.Client()
	if err != nil {
		fmt.Printf("FATAL: %v\n", err)
		os.Exit(1)
	}
	job, err := cloudservers.Delete(c.ComputeV1, cloudservers.DeleteOpts{
		Servers: []cloudservers.Server{{Id: id}},
	}).ExtractJobResponse()
	if err != nil {
		fmt.Printf("FATAL submit delete: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("delete job %s submitted for %s; waiting...\n", job.JobID, id)
	if err := cloudservers.WaitForJobSuccess(c.ComputeV1, 600, job.JobID); err != nil {
		fmt.Printf("FATAL wait: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("DELETED %s\n", id)
}
