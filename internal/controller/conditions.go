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
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

// setClusterCondition sets a status condition on the OTCCluster.
func setClusterCondition(otcCluster *infrav1.OTCCluster, condType string, status metav1.ConditionStatus, reason, message string) {
	infrav1.SetCondition(&otcCluster.Status.Conditions, otcCluster.Generation, condType, status, reason, message)
}

// setInstanceReadyCondition sets the InstanceReady condition on the OTCMachine
// (its single per-resource condition, tracking the ECS instance lifecycle).
func setInstanceReadyCondition(otcMachine *infrav1.OTCMachine, status metav1.ConditionStatus, reason, message string) {
	infrav1.SetCondition(&otcMachine.Status.Conditions, otcMachine.Generation, infrav1.ConditionInstanceReady, status, reason, message)
}

// perResourceConditionTypes lists the per-resource conditions, in reconcile
// order, that the summary Ready condition aggregates. Only the ones actually
// present on the object are considered — disabled/skipped stages (NAT when
// SkipNATGateway, LB when not enabled) never get a condition, so they are
// transparently ignored by the aggregation.
var perResourceConditionTypes = []string{
	infrav1.ConditionVPCReady,
	infrav1.ConditionSubnetsReady,
	infrav1.ConditionSecurityGroupsReady,
	infrav1.ConditionNATGatewayReady,
	infrav1.ConditionControlPlaneLoadBalancerReady,
}

// setReadyCondition computes the summary Ready condition from the per-resource
// conditions present on the object. Ready=True iff every present per-resource
// condition is True; otherwise False with Reason set to the Type of the first
// non-True condition (in reconcile order), so the failing stage is named
// without parsing messages.
func setReadyCondition(otcCluster *infrav1.OTCCluster) {
	for _, t := range perResourceConditionTypes {
		c := apimeta.FindStatusCondition(otcCluster.Status.Conditions, t)
		if c == nil {
			continue // stage inactive this reconcile
		}
		if c.Status != metav1.ConditionTrue {
			setClusterCondition(otcCluster, infrav1.ConditionReady, metav1.ConditionFalse, t, "waiting for "+t)
			return
		}
	}
	// All present per-resource stages are healthy. The cluster is only truly
	// Ready once the full reconcile completed (control-plane endpoint set,
	// Status.Ready flipped). Without this gate a mid-reconcile pass — before
	// NAT/LB conditions exist, or while the keypair/endpoint steps are still
	// pending — would falsely report Ready=True off the always-on
	// VPC/Subnet/SecurityGroups conditions alone.
	if otcCluster.Status.Ready {
		setClusterCondition(otcCluster, infrav1.ConditionReady, metav1.ConditionTrue, infrav1.ReasonReconciled, "all infrastructure reconciled")
		return
	}
	setClusterCondition(otcCluster, infrav1.ConditionReady, metav1.ConditionFalse, infrav1.ReasonProvisioning, "infrastructure reconcile in progress")
}
