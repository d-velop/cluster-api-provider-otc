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

package v1beta1

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	infrastructurev1beta1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

var _ = Describe("OTCMachine Webhook", func() {
	var (
		obj       *infrastructurev1beta1.OTCMachine
		oldObj    *infrastructurev1beta1.OTCMachine
		validator OTCMachineCustomValidator
	)

	BeforeEach(func() {
		obj = &infrastructurev1beta1.OTCMachine{}
		oldObj = &infrastructurev1beta1.OTCMachine{}
		validator = OTCMachineCustomValidator{}
		Expect(validator).NotTo(BeNil(), "Expected validator to be initialized")
		Expect(oldObj).NotTo(BeNil(), "Expected oldObj to be initialized")
		Expect(obj).NotTo(BeNil(), "Expected obj to be initialized")
	})

	Context("Immutable-after-provision (round-trip through the API server)", func() {
		It("rejects a flavor change once the instance is provisioned", func() {
			m := &infrastructurev1beta1.OTCMachine{
				ObjectMeta: metav1.ObjectMeta{Name: "wh-machine", Namespace: "default"},
				Spec:       infrastructurev1beta1.OTCMachineSpec{Flavor: "c3.large.2", Image: infrastructurev1beta1.ImageRef{Name: "ubuntu"}},
			}
			Expect(k8sClient.Create(ctx, m)).To(Succeed())

			id := "i-abc"
			m.Status.InstanceID = &id
			Expect(k8sClient.Status().Update(ctx, m)).To(Succeed())

			m.Spec.Flavor = testFlavorAlt
			err := k8sClient.Update(ctx, m)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("immutable after the instance is provisioned"))
		})

		It("allows a flavor change before the instance is provisioned", func() {
			m := &infrastructurev1beta1.OTCMachine{
				ObjectMeta: metav1.ObjectMeta{Name: "wh-machine-pre", Namespace: "default"},
				Spec:       infrastructurev1beta1.OTCMachineSpec{Flavor: "c3.large.2", Image: infrastructurev1beta1.ImageRef{Name: "ubuntu"}},
			}
			Expect(k8sClient.Create(ctx, m)).To(Succeed())
			m.Spec.Flavor = testFlavorAlt
			Expect(k8sClient.Update(ctx, m)).To(Succeed())
		})
	})

})
