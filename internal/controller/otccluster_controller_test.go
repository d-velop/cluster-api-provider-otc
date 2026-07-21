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
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	infrastructurev1beta1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"k8s.io/client-go/tools/record"
)

var _ = Describe("OTCCluster Controller", func() {
	Context("When reconciling without owner Cluster", func() {
		const resourceName = "test-cluster-no-owner"

		ctx := context.Background()
		typeNamespacedName := types.NamespacedName{Name: resourceName, Namespace: "default"}

		BeforeEach(func() {
			err := k8sClient.Get(ctx, typeNamespacedName, &infrastructurev1beta1.OTCCluster{})
			if err != nil && errors.IsNotFound(err) {
				Expect(k8sClient.Create(ctx, &infrastructurev1beta1.OTCCluster{
					ObjectMeta: metav1.ObjectMeta{Name: resourceName, Namespace: "default"},
					Spec: infrastructurev1beta1.OTCClusterSpec{
						Region: "eu-de",
					},
				})).To(Succeed())
			}
		})

		AfterEach(func() {
			resource := &infrastructurev1beta1.OTCCluster{}
			err := k8sClient.Get(ctx, typeNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Delete(ctx, resource)).To(Succeed())
		})

		It("should return nil when no owner Cluster is set", func() {
			_, err := (&OTCClusterReconciler{
				Recorder: record.NewFakeRecorder(24),
				Client:   k8sClient,
				Scheme:   k8sClient.Scheme(),
			}).Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
		})
	})
})

// controlPlaneLBAvailabilityZones coverage lives in
// pkg/cloud/services/networking/loadbalancer_service_test.go
// (TestControlPlaneLBAvailabilityZones) alongside the function itself.

var _ = Describe("buildFailureDomains", func() {
	It("uses the spec AZ list, all control-plane suitable", func() {
		fds := buildFailureDomains([]string{"eu-de-01", "eu-de-02", "eu-de-03"}, "eu-de")
		Expect(fds).To(HaveLen(3))
		for _, az := range []string{"eu-de-01", "eu-de-02", "eu-de-03"} {
			Expect(fds).To(HaveKey(az))
			Expect(fds[az].ControlPlane).NotTo(BeNil())
			Expect(*fds[az].ControlPlane).To(BeTrue())
		}
	})

	It("defaults to <region>-01 when the spec list is empty", func() {
		fds := buildFailureDomains(nil, "eu-nl")
		Expect(fds).To(HaveLen(1))
		Expect(fds).To(HaveKey("eu-nl-01"))
	})

	It("falls back to eu-de-01 when region is also empty", func() {
		fds := buildFailureDomains(nil, "")
		Expect(fds).To(HaveKey("eu-de-01"))
	})

	It("skips empty AZ entries", func() {
		fds := buildFailureDomains([]string{"eu-de-01", ""}, "eu-de")
		Expect(fds).To(HaveLen(1))
		Expect(fds).To(HaveKey("eu-de-01"))
	})
})
