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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

var _ = Describe("setReadyCondition", func() {
	var c *infrav1.OTCCluster

	BeforeEach(func() {
		c = &infrav1.OTCCluster{}
	})

	readyCond := func() *metav1.Condition {
		return apimeta.FindStatusCondition(c.Status.Conditions, infrav1.ConditionReady)
	}

	It("is False/Provisioning when no per-resource conditions exist and not Ready", func() {
		setReadyCondition(c)
		Expect(readyCond().Status).To(Equal(metav1.ConditionFalse))
		Expect(readyCond().Reason).To(Equal(infrav1.ReasonProvisioning))
	})

	It("is True only once the always-on stages are True AND Status.Ready is set", func() {
		setClusterCondition(c, infrav1.ConditionVPCReady, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
		setClusterCondition(c, infrav1.ConditionSubnetsReady, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
		setClusterCondition(c, infrav1.ConditionSecurityGroupsReady, metav1.ConditionTrue, infrav1.ReasonReconciled, "")

		// Mid-reconcile: stages green but endpoint not yet established.
		setReadyCondition(c)
		Expect(readyCond().Status).To(Equal(metav1.ConditionFalse))
		Expect(readyCond().Reason).To(Equal(infrav1.ReasonProvisioning))

		// Reconcile complete.
		c.Status.Ready = true
		setReadyCondition(c)
		Expect(readyCond().Status).To(Equal(metav1.ConditionTrue))
		Expect(readyCond().Reason).To(Equal(infrav1.ReasonReconciled))
	})

	It("names the first non-True per-resource stage as the False reason", func() {
		c.Status.Ready = true // even if Ready bool is set, a failing stage wins
		setClusterCondition(c, infrav1.ConditionVPCReady, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
		setClusterCondition(c, infrav1.ConditionSubnetsReady, metav1.ConditionFalse, infrav1.ReasonReconcileFailed, "boom")
		setReadyCondition(c)
		Expect(readyCond().Status).To(Equal(metav1.ConditionFalse))
		Expect(readyCond().Reason).To(Equal(infrav1.ConditionSubnetsReady))
	})

	It("ignores absent (disabled/skipped) stages when aggregating", func() {
		// NAT skipped + LB disabled => those conditions never set. The present
		// always-on stages are True and the cluster is Ready.
		c.Status.Ready = true
		setClusterCondition(c, infrav1.ConditionVPCReady, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
		setClusterCondition(c, infrav1.ConditionSubnetsReady, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
		setClusterCondition(c, infrav1.ConditionSecurityGroupsReady, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
		setReadyCondition(c)
		Expect(readyCond().Status).To(Equal(metav1.ConditionTrue))
	})

	It("reports a provisioning LB stage as the blocking reason", func() {
		c.Status.Ready = true
		setClusterCondition(c, infrav1.ConditionVPCReady, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
		setClusterCondition(c, infrav1.ConditionSubnetsReady, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
		setClusterCondition(c, infrav1.ConditionSecurityGroupsReady, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
		setClusterCondition(c, infrav1.ConditionControlPlaneLoadBalancerReady, metav1.ConditionFalse, infrav1.ReasonProvisioning, "")
		setReadyCondition(c)
		Expect(readyCond().Status).To(Equal(metav1.ConditionFalse))
		Expect(readyCond().Reason).To(Equal(infrav1.ConditionControlPlaneLoadBalancerReady))
	})
})

var _ = Describe("setClusterCondition", func() {
	It("records the observed generation and is idempotent on repeated sets", func() {
		c := &infrav1.OTCCluster{}
		c.Generation = 7
		setClusterCondition(c, infrav1.ConditionVPCReady, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
		got := apimeta.FindStatusCondition(c.Status.Conditions, infrav1.ConditionVPCReady)
		Expect(got.ObservedGeneration).To(Equal(int64(7)))

		// Setting the same status again must not append a duplicate.
		setClusterCondition(c, infrav1.ConditionVPCReady, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
		count := 0
		for _, cond := range c.Status.Conditions {
			if cond.Type == infrav1.ConditionVPCReady {
				count++
			}
		}
		Expect(count).To(Equal(1))
	})
})
