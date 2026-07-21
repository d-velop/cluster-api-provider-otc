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

package controller

import (
	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/services/networking"
)

// defaultSecurityGroupIDs computes which of the cluster's security group IDs
// a machine should join when OTCMachineSpec.SecurityGroups is unset (the
// override branch is handled by the caller and never reaches this
// function).
//
// Least-privilege: a worker machine on the cluster's built-in default
// security groups excludes the control-plane one — nothing on a worker
// needs the CP SG's etcd (2379-2380) or KCP-health-kubelet (10250) rules,
// which are scoped to "self" on that group and would implicitly include
// every worker too if workers were members. Control-plane machines keep
// every cluster SG: they still need worker-SG membership for CNI-agnostic
// pod-overlay traffic.
//
// When the cluster uses a custom Spec.Network.SecurityGroups list instead of
// the built-in defaults, there is no naming convention to identify "the CP
// one" from an arbitrary operator-supplied list, so every SG is returned
// unfiltered regardless of role.
func defaultSecurityGroupIDs(otcCluster *infrav1.OTCCluster, clusterName string, isControlPlane bool) []string {
	usingCustomSGs := len(otcCluster.Spec.Network.SecurityGroups) > 0
	cpSGName := networking.DefaultControlPlaneSGName(clusterName)

	var ids []string
	for _, sg := range otcCluster.Status.Network.SecurityGroups {
		if !usingCustomSGs && !isControlPlane && sg.Name == cpSGName {
			continue
		}
		ids = append(ids, sg.ID)
	}
	return ids
}
