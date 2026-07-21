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
	"strings"
	"sync"

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/compute/v2/extensions/servergroups"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// serverGroupLocks serializes FindOrCreateServerGroup by group name within this
// process. Machines of one pool are reconciled in a burst (MaxConcurrentReconciles:
// 5); without this, they would all list-miss and all create, yielding duplicate
// same-named groups whose members split across them — silently defeating
// anti-affinity. A per-name lock lets the first goroutine create the group while
// the rest block, then find it. leader-elect (single active manager) covers the
// cross-process case; two active managers (leader-elect off + >1 replica) could
// still race, so run this provider leader-elected when scaling replicas.
var (
	serverGroupLocksMu sync.Mutex
	serverGroupLocks   = map[string]*sync.Mutex{}
)

func serverGroupLock(name string) *sync.Mutex {
	serverGroupLocksMu.Lock()
	defer serverGroupLocksMu.Unlock()
	l, ok := serverGroupLocks[name]
	if !ok {
		l = &sync.Mutex{}
		serverGroupLocks[name] = l
	}
	return l
}

// ServerGroupNameForMachine returns the server-group name for the owner Machine,
// or "" when the machine belongs to no pool (standalone -> no anti-affinity).
// The name is <namespace>-<cluster>-control-plane for KCP-owned machines and
// <namespace>-<cluster>-md-<deployment> for MachineDeployment-owned machines.
// The namespace prefix keeps two same-named clusters in different namespaces of
// one OTC project from sharing (and at teardown destroying) each other's
// groups. namespace/clusterName must be the CAPI Cluster's, matching the
// teardown prefix in DeleteServerGroupsForCluster.
func ServerGroupNameForMachine(namespace, clusterName string, machine *clusterv1.Machine) string {
	if namespace == "" || clusterName == "" || machine == nil {
		return ""
	}
	base := namespace + "-" + clusterName
	if _, ok := machine.Labels[clusterv1.MachineControlPlaneLabel]; ok {
		return base + "-control-plane"
	}
	if md, ok := machine.Labels[clusterv1.MachineDeploymentNameLabel]; ok && md != "" {
		return base + "-md-" + md
	}
	return ""
}

// FindOrCreateServerGroup returns the ID of the server group named name,
// creating it with the given policy (e.g. "anti-affinity") if absent. Idempotent
// by name: an existing group is reused as-is (its policy is not reconciled).
// Concurrent same-name calls in this process are serialized (see serverGroupLock)
// so a burst of one pool's machines converges on a single group rather than
// creating duplicates that would fragment anti-affinity membership.
func FindOrCreateServerGroup(client *cloud.Client, name, policy string) (string, error) {
	if client == nil || client.Compute == nil {
		return "", fmt.Errorf("OTC compute (Nova) client not initialized")
	}
	if name == "" || policy == "" {
		return "", fmt.Errorf("server group name and policy are required")
	}
	lock := serverGroupLock(name)
	lock.Lock()
	defer lock.Unlock()
	pages, err := servergroups.List(client.Compute).AllPages()
	if err != nil {
		return "", fmt.Errorf("failed to list server groups: %w", err)
	}
	list, err := servergroups.ExtractServerGroups(pages)
	if err != nil {
		return "", fmt.Errorf("failed to extract server groups: %w", err)
	}
	for i := range list {
		if list[i].Name == name {
			return list[i].ID, nil
		}
	}
	sg, err := servergroups.Create(client.Compute, servergroups.CreateOpts{
		Name:     name,
		Policies: []string{policy},
	}).Extract()
	if err != nil {
		return "", fmt.Errorf("failed to create server group %q (policy %q): %w", name, policy, err)
	}
	return sg.ID, nil
}

// DeleteServerGroupsForCluster best-effort deletes the anti-affinity server
// groups this provider created for the named cluster's pools — exactly the
// names ServerGroupNameForMachine produces:
// "<namespace>-<cluster>-control-plane" and "<namespace>-<cluster>-md-<deployment>".
// It matches those two shapes rather than a bare prefix so that tearing down
// one cluster does not sweep another cluster's groups when one name is a
// dash-prefix of the other (e.g. "dev" vs "dev-2"), nor an unrelated user
// group like "<cluster>-backup". (A residual edge remains only if a cluster is
// literally named "<other>-md-..."; avoid that.) 404-tolerant; attempts every
// match and returns the first non-404 error.
func DeleteServerGroupsForCluster(client *cloud.Client, namespace, clusterName string) error {
	if client == nil || client.Compute == nil {
		return fmt.Errorf("OTC compute (Nova) client not initialized")
	}
	if namespace == "" || clusterName == "" {
		return nil
	}
	cpName := namespace + "-" + clusterName + "-control-plane"
	mdPrefix := namespace + "-" + clusterName + "-md-"
	pages, err := servergroups.List(client.Compute).AllPages()
	if err != nil {
		return fmt.Errorf("failed to list server groups: %w", err)
	}
	list, err := servergroups.ExtractServerGroups(pages)
	if err != nil {
		return fmt.Errorf("failed to extract server groups: %w", err)
	}
	var firstErr error
	for i := range list {
		if list[i].Name != cpName && !strings.HasPrefix(list[i].Name, mdPrefix) {
			continue
		}
		derr := servergroups.Delete(client.Compute, list[i].ID).ExtractErr()
		if IsNotFoundError(derr) {
			continue
		}
		if derr != nil && firstErr == nil {
			firstErr = fmt.Errorf("failed to delete server group %s: %w", list[i].ID, derr)
		}
	}
	return firstErr
}
