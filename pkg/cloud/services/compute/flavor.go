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
	"fmt"

	"github.com/opentelekomcloud/gophertelekomcloud/openstack/compute/v2/flavors"

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
)

// FlavorCapacity is the node-sizing subset of an ECS flavor, consumed by the
// OTCMachineTemplate capacity reconciler (cluster-autoscaler scale-from-zero).
type FlavorCapacity struct {
	VCPUs int
	// RAMMiB is the flavor memory in MiB (Nova reports MB-granularity MiB).
	RAMMiB int
}

// GetFlavorCapacity resolves an ECS flavor's vCPU/memory sizing. OTC flavor
// IDs equal their names (c3.large.2 is both), so the machine spec's Flavor
// string is passed straight to the Nova flavors GET — the same value
// instance creation uses as FlavorRef.
func GetFlavorCapacity(client *cloud.Client, flavor string) (FlavorCapacity, error) {
	f, err := flavors.Get(client.Compute, flavor).Extract()
	if err != nil {
		return FlavorCapacity{}, fmt.Errorf("failed to get ECS flavor %q: %w", flavor, err)
	}
	return FlavorCapacity{VCPUs: f.VCPUs, RAMMiB: f.RAM}, nil
}
