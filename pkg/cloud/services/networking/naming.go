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
	"fmt"

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
)

// Cross-resource ownership naming/tagging. Adopt-by-name recovery uses two
// mechanisms, by design:
//   - project-global resources (EIPs, LBs) get namespace-qualified names via
//     ownedResourceName, so recovery-by-name cannot adopt another cluster's
//     resources;
//   - VPCs keep the short "<cluster>-vpc" name for operator ergonomics and are
//     guarded by the ownedTagKey tag instead (see vpcOwnedByCluster).
//
// Subnets and security groups are only ever looked up WITHIN the cluster's
// own VPC, so the VPC's tag guard transitively scopes them — they need
// neither mechanism.

// ownedTagKey marks OTC resources created by this provider. The value is
// "<namespace>.<name>" of the owning OTCCluster.
const ownedTagKey = "capotc-cluster"

func clusterOwnedTagValue(clusterScope *scope.ClusterScope) string {
	return clusterScope.OTCCluster.Namespace + "." + clusterScope.OTCCluster.Name
}

// ownedResourceName derives a namespace-qualified name for project-global
// resources this provider finds by name (EIPs, load balancers). Cluster-only
// names collide across namespaces: recovery-by-name would adopt — and
// teardown delete — a same-named cluster's resources. Mirrors KeyPairName's
// "<namespace>-<cluster>-<suffix>" shape.
func ownedResourceName(clusterScope *scope.ClusterScope, suffix string) string {
	return fmt.Sprintf("%s-%s-%s", clusterScope.Namespace(), clusterScope.Cluster.Name, suffix)
}
