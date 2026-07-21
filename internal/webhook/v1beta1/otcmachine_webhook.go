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
	"context"
	"fmt"
	"slices"

	ctrl "sigs.k8s.io/controller-runtime"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	infrastructurev1beta1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

// log is for logging in this package.
var otcmachinelog = logf.Log.WithName("otcmachine-resource")

// SetupOTCMachineWebhookWithManager registers the webhook for OTCMachine in the manager.
func SetupOTCMachineWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &infrastructurev1beta1.OTCMachine{}).
		WithValidator(&OTCMachineCustomValidator{}).
		Complete()
}

// +kubebuilder:webhook:path=/validate-infrastructure-cluster-x-k8s-io-v1beta1-otcmachine,mutating=false,failurePolicy=fail,sideEffects=None,groups=infrastructure.cluster.x-k8s.io,resources=otcmachines,verbs=create;update,versions=v1beta1,name=votcmachine-v1beta1.kb.io,admissionReviewVersions=v1

// OTCMachineCustomValidator struct is responsible for validating the OTCMachine resource
// when it is created, updated, or deleted.
type OTCMachineCustomValidator struct{}

// ValidateCreate implements webhook.CustomValidator so a webhook will be registered for the type OTCMachine.
func (v *OTCMachineCustomValidator) ValidateCreate(_ context.Context, obj *infrastructurev1beta1.OTCMachine) (admission.Warnings, error) {
	otcmachinelog.Info("Validation for OTCMachine upon creation", "name", obj.GetName())
	return nil, nil
}

// ValidateUpdate implements webhook.CustomValidator so a webhook will be registered for the type OTCMachine.
func (v *OTCMachineCustomValidator) ValidateUpdate(_ context.Context, oldObj, newObj *infrastructurev1beta1.OTCMachine) (admission.Warnings, error) {
	otcmachinelog.Info("Validation for OTCMachine upon update", "name", newObj.GetName())
	return nil, validateOTCMachineImmutable(oldObj, newObj)
}

// validateOTCMachineImmutable blocks changes to fields that a live ECS instance
// cannot honor once it is built (Status.InstanceID set). CEL cannot express this
// (a spec XValidation rule cannot read status). providerID is intentionally NOT
// guarded — the controller sets it after create.
func validateOTCMachineImmutable(oldM, newM *infrastructurev1beta1.OTCMachine) error {
	if oldM.Status.InstanceID == nil {
		return nil
	}
	var changed []string
	if oldM.Spec.Flavor != newM.Spec.Flavor {
		changed = append(changed, "spec.flavor")
	}
	if oldM.Spec.Image != newM.Spec.Image {
		changed = append(changed, "spec.image")
	}
	if !ptrEqual(oldM.Spec.Subnet, newM.Spec.Subnet) {
		changed = append(changed, "spec.subnet")
	}
	if !ptrEqual(oldM.Spec.RootVolume, newM.Spec.RootVolume) {
		changed = append(changed, "spec.rootVolume")
	}
	if !slices.Equal(oldM.Spec.DataVolumes, newM.Spec.DataVolumes) { // VolumeSpec is all scalar fields -> comparable
		changed = append(changed, "spec.dataVolumes")
	}
	if len(changed) > 0 {
		return fmt.Errorf("field(s) immutable after the instance is provisioned: %v", changed)
	}
	return nil
}

// ValidateDelete implements webhook.CustomValidator so a webhook will be registered for the type OTCMachine.
func (v *OTCMachineCustomValidator) ValidateDelete(_ context.Context, obj *infrastructurev1beta1.OTCMachine) (admission.Warnings, error) {
	otcmachinelog.Info("Validation for OTCMachine upon deletion", "name", obj.GetName())
	return nil, nil
}
