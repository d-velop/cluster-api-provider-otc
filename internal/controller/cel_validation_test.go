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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	infrastructurev1beta1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

// These exercise the CEL (x-kubernetes-validations) rules enforced by the
// apiserver in envtest — no controller involved. OTCMachineTemplate/
// OTCClusterTemplate spec.template.spec immutability moved to a Go webhook
// (internal/webhook/v1beta1/otcmachinetemplate_webhook_test.go,
// otcclustertemplate_webhook_test.go) — CEL can't read metadata.annotations
// at root scope, which the CAPI topology dry-run exemption needs.
var _ = Describe("CRD CEL validation", func() {
	ctx := context.Background()

	Context("OTCMachine image reference validation", func() {
		machine := func(name string, image infrastructurev1beta1.ImageRef) *infrastructurev1beta1.OTCMachine {
			return &infrastructurev1beta1.OTCMachine{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
				Spec:       infrastructurev1beta1.OTCMachineSpec{Flavor: "s2.large.2", Image: image},
			}
		}

		It("rejects an image with neither id nor name", func() {
			err := k8sClient.Create(ctx, machine("test-img-none", infrastructurev1beta1.ImageRef{}))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("exactly one of image.id or image.name"))
		})

		It("rejects an image with both id and name", func() {
			err := k8sClient.Create(ctx, machine("test-img-both", infrastructurev1beta1.ImageRef{ID: "img-1", Name: "ubuntu"}))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("exactly one of image.id or image.name"))
		})

		It("accepts an image by id", func() {
			m := machine("test-img-id", infrastructurev1beta1.ImageRef{ID: "img-1"})
			Expect(k8sClient.Create(ctx, m)).To(Succeed())
			Expect(k8sClient.Delete(ctx, m)).To(Succeed())
		})

		It("accepts an image by name", func() {
			m := machine("test-img-name", infrastructurev1beta1.ImageRef{Name: "ubuntu"})
			Expect(k8sClient.Create(ctx, m)).To(Succeed())
			Expect(k8sClient.Delete(ctx, m)).To(Succeed())
		})
	})

	Context("OTCCluster failureDomains item validation", func() {
		It("rejects an empty-string failure domain entry", func() {
			err := k8sClient.Create(ctx, &infrastructurev1beta1.OTCCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "test-cluster-bad-fd", Namespace: "default"},
				Spec: infrastructurev1beta1.OTCClusterSpec{
					Region:         "eu-de",
					FailureDomains: []string{""},
				},
			})
			Expect(err).To(HaveOccurred())
		})

		It("accepts non-empty failure domain entries", func() {
			cluster := &infrastructurev1beta1.OTCCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "test-cluster-good-fd", Namespace: "default"},
				Spec: infrastructurev1beta1.OTCClusterSpec{
					Region:         "eu-de",
					FailureDomains: []string{"eu-de-01", "eu-de-02"},
				},
			}
			Expect(k8sClient.Create(ctx, cluster)).To(Succeed())
			Expect(k8sClient.Delete(ctx, cluster)).To(Succeed())
		})
	})
})
