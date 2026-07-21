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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	infrastructurev1beta1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

var _ = Describe("OTCCluster Webhook", func() {
	var (
		obj       *infrastructurev1beta1.OTCCluster
		oldObj    *infrastructurev1beta1.OTCCluster
		validator OTCClusterCustomValidator
	)

	BeforeEach(func() {
		obj = &infrastructurev1beta1.OTCCluster{}
		oldObj = &infrastructurev1beta1.OTCCluster{}
		validator = OTCClusterCustomValidator{}
		Expect(validator).NotTo(BeNil(), "Expected validator to be initialized")
		Expect(oldObj).NotTo(BeNil(), "Expected oldObj to be initialized")
		Expect(obj).NotTo(BeNil(), "Expected obj to be initialized")
	})

	Context("IdentityRef handling (round-trip through the API server)", func() {
		It("admits create even when the identityRef Secret does not exist yet", func() {
			// Deliberate: validating Secret existence at admission breaks
			// declarative apply ordering and clusterctl move. Missing
			// credentials surface at reconcile time instead.
			c := &infrastructurev1beta1.OTCCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "wh-missing-secret", Namespace: "default"},
				Spec: infrastructurev1beta1.OTCClusterSpec{
					Region:      "eu-de",
					IdentityRef: &infrastructurev1beta1.OTCIdentityReference{Name: "does-not-exist"},
				},
			}
			Expect(k8sClient.Create(ctx, c)).To(Succeed())
		})

		It("admits create when the Secret exists with all required keys", func() {
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "wh-creds", Namespace: "default"},
				Data:       map[string][]byte{"accessKey": []byte("a"), "secretKey": []byte("s"), "domainName": []byte("d")},
			}
			Expect(k8sClient.Create(ctx, secret)).To(Succeed())

			c := &infrastructurev1beta1.OTCCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "wh-ok", Namespace: "default"},
				Spec: infrastructurev1beta1.OTCClusterSpec{
					Region:      "eu-de",
					IdentityRef: &infrastructurev1beta1.OTCIdentityReference{Name: "wh-creds"},
				},
			}
			Expect(k8sClient.Create(ctx, c)).To(Succeed())
		})

		It("rejects a region change once the cluster is Ready", func() {
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "wh-imm-creds", Namespace: "default"},
				Data:       map[string][]byte{"accessKey": []byte("a"), "secretKey": []byte("s"), "domainName": []byte("d")},
			}
			Expect(k8sClient.Create(ctx, secret)).To(Succeed())
			c := &infrastructurev1beta1.OTCCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "wh-imm", Namespace: "default"},
				Spec: infrastructurev1beta1.OTCClusterSpec{
					Region:      "eu-de",
					IdentityRef: &infrastructurev1beta1.OTCIdentityReference{Name: "wh-imm-creds"},
				},
			}
			Expect(k8sClient.Create(ctx, c)).To(Succeed())

			c.Status.Ready = true
			Expect(k8sClient.Status().Update(ctx, c)).To(Succeed())

			c.Spec.Region = testRegionAlt
			err := k8sClient.Update(ctx, c)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("immutable after the cluster is Ready"))
		})
	})

	Context("controlPlaneAllowedCIDRs validation (round-trip through the API server)", func() {
		It("rejects a malformed CIDR at admission", func() {
			c := &infrastructurev1beta1.OTCCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "wh-cidr-bad", Namespace: "default"},
				Spec: infrastructurev1beta1.OTCClusterSpec{
					Region:                   "eu-de",
					ControlPlaneAllowedCIDRs: []string{"203.0.113.0/24", "not-a-cidr"},
				},
			}
			err := k8sClient.Create(ctx, c)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("not a valid CIDR"))
		})

		It("admits valid CIDRs", func() {
			c := &infrastructurev1beta1.OTCCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "wh-cidr-ok", Namespace: "default"},
				Spec: infrastructurev1beta1.OTCClusterSpec{
					Region:                   "eu-de",
					ControlPlaneAllowedCIDRs: []string{"203.0.113.0/24", "198.51.100.7/32"},
				},
			}
			Expect(k8sClient.Create(ctx, c)).To(Succeed())
		})
	})

	Context("controlPlaneLoadBalancer.type immutability (round-trip through the API server)", func() {
		// Formerly a field-level CEL rule on ControlPlaneLoadBalancerSpec.Type;
		// moved into this webhook so the shared struct carries no CEL into
		// OTCClusterTemplate's template spec (topology dry-run trap).
		It("rejects a type change even before the cluster is Ready", func() {
			c := &infrastructurev1beta1.OTCCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "wh-lbtype", Namespace: "default"},
				Spec: infrastructurev1beta1.OTCClusterSpec{
					Region: "eu-de",
					ControlPlaneLoadBalancer: &infrastructurev1beta1.ControlPlaneLoadBalancerSpec{
						Enabled: true,
						Type:    infrastructurev1beta1.LoadBalancerTypeShared,
					},
				},
			}
			Expect(k8sClient.Create(ctx, c)).To(Succeed())

			c.Spec.ControlPlaneLoadBalancer.Type = infrastructurev1beta1.LoadBalancerTypeDedicated
			err := k8sClient.Update(ctx, c)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("controlPlaneLoadBalancer.type is immutable"))
		})

		It("allows enabling the LB on an existing cluster (nil to set)", func() {
			c := &infrastructurev1beta1.OTCCluster{
				ObjectMeta: metav1.ObjectMeta{Name: "wh-lbtype-nil", Namespace: "default"},
				Spec:       infrastructurev1beta1.OTCClusterSpec{Region: "eu-de"},
			}
			Expect(k8sClient.Create(ctx, c)).To(Succeed())

			c.Spec.ControlPlaneLoadBalancer = &infrastructurev1beta1.ControlPlaneLoadBalancerSpec{
				Enabled: true,
				Type:    infrastructurev1beta1.LoadBalancerTypeDedicated,
			}
			Expect(k8sClient.Update(ctx, c)).To(Succeed())
		})
	})

})
