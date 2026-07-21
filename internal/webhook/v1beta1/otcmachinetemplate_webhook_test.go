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
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	infrastructurev1beta1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

var _ = Describe("OTCMachineTemplate Webhook", func() {
	Context("spec.template.spec immutability (round-trip through the API server)", func() {
		const name = "wh-tmpl-immutable"
		const changedFlavor = "c3.large.2"
		key := types.NamespacedName{Name: name, Namespace: "default"}

		BeforeEach(func() {
			Expect(k8sClient.Create(ctx, &infrastructurev1beta1.OTCMachineTemplate{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
				Spec: infrastructurev1beta1.OTCMachineTemplateSpec{
					Template: infrastructurev1beta1.OTCMachineTemplateResource{
						Spec: infrastructurev1beta1.OTCMachineSpec{Flavor: "s2.large.2", Image: infrastructurev1beta1.ImageRef{ID: "img-id"}},
					},
				},
			})).To(Succeed())
		})

		AfterEach(func() {
			tmpl := &infrastructurev1beta1.OTCMachineTemplate{}
			Expect(k8sClient.Get(ctx, key, tmpl)).To(Succeed())
			Expect(k8sClient.Delete(ctx, tmpl)).To(Succeed())
		})

		It("rejects a change to spec.template.spec", func() {
			tmpl := &infrastructurev1beta1.OTCMachineTemplate{}
			Expect(k8sClient.Get(ctx, key, tmpl)).To(Succeed())
			tmpl.Spec.Template.Spec.Flavor = changedFlavor
			err := k8sClient.Update(ctx, tmpl)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("immutable"))
		})

		It("allows a spec.template.metadata change (contract: only template.spec is immutable)", func() {
			tmpl := &infrastructurev1beta1.OTCMachineTemplate{}
			Expect(k8sClient.Get(ctx, key, tmpl)).To(Succeed())
			tmpl.Spec.Template.ObjectMeta.Labels = map[string]string{"example.com/pool": "workers"}
			Expect(k8sClient.Update(ctx, tmpl)).To(Succeed())
		})

		It("allows a no-op update (annotation change, template unchanged)", func() {
			tmpl := &infrastructurev1beta1.OTCMachineTemplate{}
			Expect(k8sClient.Get(ctx, key, tmpl)).To(Succeed())
			tmpl.Annotations = map[string]string{"example.com/touched": "true"}
			Expect(k8sClient.Update(ctx, tmpl)).To(Succeed())
		})

		It("allows a dry-run spec.template.spec change carrying the topology dry-run annotation", func() {
			// Mirrors what CAPI's topology controller does when probing whether
			// a referenced template needs rotating: it sets this annotation on
			// the server-side-apply DRY-RUN request specifically so immutability
			// checks let the never-persisted probe through.
			tmpl := &infrastructurev1beta1.OTCMachineTemplate{}
			Expect(k8sClient.Get(ctx, key, tmpl)).To(Succeed())
			tmpl.Annotations = map[string]string{clusterv1.TopologyDryRunAnnotation: ""}
			tmpl.Spec.Template.Spec.Flavor = changedFlavor
			Expect(k8sClient.Update(ctx, tmpl, client.DryRunAll)).To(Succeed())
		})

		It("rejects a persisted spec.template.spec change even when carrying the topology dry-run annotation", func() {
			// The annotation alone must not open a bypass: only an actual
			// admission dry-run (never persisted) is exempt from immutability.
			tmpl := &infrastructurev1beta1.OTCMachineTemplate{}
			Expect(k8sClient.Get(ctx, key, tmpl)).To(Succeed())
			tmpl.Annotations = map[string]string{clusterv1.TopologyDryRunAnnotation: ""}
			tmpl.Spec.Template.Spec.Flavor = changedFlavor
			err := k8sClient.Update(ctx, tmpl)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("immutable"))
		})

		It("rejects a dry-run spec.template.spec change without the topology dry-run annotation", func() {
			tmpl := &infrastructurev1beta1.OTCMachineTemplate{}
			Expect(k8sClient.Get(ctx, key, tmpl)).To(Succeed())
			tmpl.Spec.Template.Spec.Flavor = changedFlavor
			err := k8sClient.Update(ctx, tmpl, client.DryRunAll)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("immutable"))
		})
	})
})
