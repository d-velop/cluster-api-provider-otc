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

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	infrastructurev1beta1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	"k8s.io/client-go/tools/record"
)

var _ = Describe("OTCMachine Controller", func() {
	Context("When reconciling without owner Machine", func() {
		const resourceName = "test-machine-no-owner"

		ctx := context.Background()
		typeNamespacedName := types.NamespacedName{Name: resourceName, Namespace: "default"}

		BeforeEach(func() {
			err := k8sClient.Get(ctx, typeNamespacedName, &infrastructurev1beta1.OTCMachine{})
			if err != nil && errors.IsNotFound(err) {
				Expect(k8sClient.Create(ctx, &infrastructurev1beta1.OTCMachine{
					ObjectMeta: metav1.ObjectMeta{Name: resourceName, Namespace: "default"},
					Spec: infrastructurev1beta1.OTCMachineSpec{
						Flavor: "s2.large.2",
						Image:  infrastructurev1beta1.ImageRef{ID: "test-image-id"},
					},
				})).To(Succeed())
			}
		})

		AfterEach(func() {
			resource := &infrastructurev1beta1.OTCMachine{}
			err := k8sClient.Get(ctx, typeNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Delete(ctx, resource)).To(Succeed())
		})

		It("should return nil when no owner Machine is set", func() {
			_, err := (&OTCMachineReconciler{
				Recorder: record.NewFakeRecorder(24),
				Client:   k8sClient,
				Scheme:   k8sClient.Scheme(),
			}).Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())
		})
	})

	Context("fetchBootstrapData", func() {
		ctx := context.Background()
		const secretName = "bootstrap-secret"

		BeforeEach(func() {
			Expect(k8sClient.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: "default"},
				Data:       map[string][]byte{"value": []byte("#!/bin/bash\necho hello")},
			})).To(Succeed())
		})

		AfterEach(func() {
			secret := &corev1.Secret{}
			err := k8sClient.Get(ctx, types.NamespacedName{Name: secretName, Namespace: "default"}, secret)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Delete(ctx, secret)).To(Succeed())
		})

		It("should fetch bootstrap data from a Secret", func() {
			r := &OTCMachineReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: record.NewFakeRecorder(24)}
			data, err := r.fetchBootstrapData(ctx, secretName, "default")
			Expect(err).NotTo(HaveOccurred())
			Expect(data).To(Equal("#!/bin/bash\necho hello"))
		})

		It("should return error when secret does not exist", func() {
			r := &OTCMachineReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: record.NewFakeRecorder(24)}
			_, err := r.fetchBootstrapData(ctx, "nonexistent", "default")
			Expect(err).To(HaveOccurred())
		})
	})

	Context("markFailed", func() {
		ctx := context.Background()
		const resourceName = "test-machine-failed"
		key := types.NamespacedName{Name: resourceName, Namespace: "default"}

		BeforeEach(func() {
			Expect(k8sClient.Create(ctx, &infrastructurev1beta1.OTCMachine{
				ObjectMeta: metav1.ObjectMeta{Name: resourceName, Namespace: "default"},
				Spec:       infrastructurev1beta1.OTCMachineSpec{Flavor: "s2.large.2", Image: infrastructurev1beta1.ImageRef{ID: "test-image-id"}},
			})).To(Succeed())
		})

		AfterEach(func() {
			resource := &infrastructurev1beta1.OTCMachine{}
			Expect(k8sClient.Get(ctx, key, resource)).To(Succeed())
			Expect(k8sClient.Delete(ctx, resource)).To(Succeed())
		})

		It("persists FailureReason and FailureMessage to status", func() {
			r := &OTCMachineReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: record.NewFakeRecorder(8)}
			m := &infrastructurev1beta1.OTCMachine{}
			Expect(k8sClient.Get(ctx, key, m)).To(Succeed())

			machineScope, err := scope.NewMachineScope(ctx, scope.MachineScopeParams{
				Client:     k8sClient,
				Cluster:    &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
				Machine:    &clusterv1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "m1", Namespace: "default"}},
				OTCCluster: &infrastructurev1beta1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
				OTCMachine: m,
				OTCClient:  &cloud.Client{},
			})
			Expect(err).NotTo(HaveOccurred())
			err = r.markFailed(ctx, machineScope, infrastructurev1beta1.CreateMachineError, "instance create job xyz failed: boom")
			Expect(err).NotTo(HaveOccurred())

			got := &infrastructurev1beta1.OTCMachine{}
			Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
			Expect(got.Status.FailureReason).NotTo(BeNil())
			Expect(*got.Status.FailureReason).To(Equal(infrastructurev1beta1.CreateMachineError))
			Expect(got.Status.FailureMessage).NotTo(BeNil())
			Expect(*got.Status.FailureMessage).To(Equal("instance create job xyz failed: boom"))

			// markFailed also drives InstanceReady=False with the failure reason.
			cond := apimeta.FindStatusCondition(got.Status.Conditions, infrastructurev1beta1.ConditionInstanceReady)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).To(Equal(string(infrastructurev1beta1.CreateMachineError)))
		})
	})

	Context("setInstanceReadyCondition", func() {
		It("records the observed generation and is idempotent", func() {
			m := &infrastructurev1beta1.OTCMachine{}
			m.Generation = 4
			setInstanceReadyCondition(m, metav1.ConditionFalse, infrastructurev1beta1.ReasonBuilding, "building")
			got := apimeta.FindStatusCondition(m.Status.Conditions, infrastructurev1beta1.ConditionInstanceReady)
			Expect(got).NotTo(BeNil())
			Expect(got.ObservedGeneration).To(Equal(int64(4)))

			setInstanceReadyCondition(m, metav1.ConditionTrue, infrastructurev1beta1.ReasonReconciled, "")
			Expect(m.Status.Conditions).To(HaveLen(1))
			Expect(apimeta.FindStatusCondition(m.Status.Conditions, infrastructurev1beta1.ConditionInstanceReady).Status).To(Equal(metav1.ConditionTrue))
		})
	})

	Context("pendingCreate", func() {
		ctx := context.Background()
		const resourceName = "test-machine-pending-create"
		key := types.NamespacedName{Name: resourceName, Namespace: "default"}

		It("returns the uncached JobID when a prior reconcile already submitted a create", func() {
			jobID := "job-123"
			obj := &infrastructurev1beta1.OTCMachine{
				ObjectMeta: metav1.ObjectMeta{Name: resourceName, Namespace: "default"},
				Spec:       infrastructurev1beta1.OTCMachineSpec{Flavor: "s2.large.2", Image: infrastructurev1beta1.ImageRef{ID: "test-image-id"}},
			}
			fakeClient := fake.NewClientBuilder().
				WithScheme(k8sClient.Scheme()).
				WithStatusSubresource(obj).
				WithObjects(obj).
				Build()

			patch := client.MergeFrom(obj.DeepCopy())
			obj.Status.JobID = &jobID
			Expect(fakeClient.Status().Patch(ctx, obj, patch)).To(Succeed())

			r := &OTCMachineReconciler{Client: fakeClient, Scheme: k8sClient.Scheme(), APIReader: fakeClient}
			instanceID, gotJobID, err := r.pendingCreate(ctx, key)
			Expect(err).NotTo(HaveOccurred())
			Expect(instanceID).To(BeNil())
			Expect(gotJobID).NotTo(BeNil())
			Expect(*gotJobID).To(Equal(jobID))
		})

		It("returns nil, nil when neither InstanceID nor JobID is set", func() {
			obj := &infrastructurev1beta1.OTCMachine{
				ObjectMeta: metav1.ObjectMeta{Name: resourceName, Namespace: "default"},
				Spec:       infrastructurev1beta1.OTCMachineSpec{Flavor: "s2.large.2", Image: infrastructurev1beta1.ImageRef{ID: "test-image-id"}},
			}
			fakeClient := fake.NewClientBuilder().
				WithScheme(k8sClient.Scheme()).
				WithStatusSubresource(obj).
				WithObjects(obj).
				Build()

			r := &OTCMachineReconciler{Client: fakeClient, Scheme: k8sClient.Scheme(), APIReader: fakeClient}
			instanceID, gotJobID, err := r.pendingCreate(ctx, key)
			Expect(err).NotTo(HaveOccurred())
			Expect(instanceID).To(BeNil())
			Expect(gotJobID).To(BeNil())
		})
	})

	Context("toMachineAddresses", func() {
		It("should convert IP strings to MachineAddress slice", func() {
			addrs := toMachineAddresses([]string{"10.0.0.1", "10.0.0.2"})
			Expect(addrs).To(HaveLen(2))
			Expect(addrs[0].Type).To(Equal("InternalIP"))
			Expect(addrs[0].Address).To(Equal("10.0.0.1"))
			Expect(addrs[1].Address).To(Equal("10.0.0.2"))
		})

		It("should return empty slice for no IPs", func() {
			addrs := toMachineAddresses([]string{})
			Expect(addrs).To(BeEmpty())
		})
	})
})
