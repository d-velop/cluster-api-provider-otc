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

	ctrl "sigs.k8s.io/controller-runtime"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	infrastructurev1beta1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

// log is for logging in this package.
var otcclustertemplatelog = logf.Log.WithName("otcclustertemplate-resource")

// SetupOTCClusterTemplateWebhookWithManager registers the webhook for OTCClusterTemplate in the manager.
func SetupOTCClusterTemplateWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &infrastructurev1beta1.OTCClusterTemplate{}).
		WithValidator(&OTCClusterTemplateCustomValidator{}).
		Complete()
}

// +kubebuilder:webhook:path=/validate-infrastructure-cluster-x-k8s-io-v1beta1-otcclustertemplate,mutating=false,failurePolicy=fail,sideEffects=None,groups=infrastructure.cluster.x-k8s.io,resources=otcclustertemplates,verbs=create;update,versions=v1beta1,name=votcclustertemplate-v1beta1.kb.io,admissionReviewVersions=v1

// OTCClusterTemplateCustomValidator enforces that spec.template.spec is
// immutable after creation. See validateTemplateSpecImmutable
// (template_validation.go) for why this is a Go webhook rather than CRD CEL,
// and for the topology dry-run exemption.
type OTCClusterTemplateCustomValidator struct{}

// ValidateCreate implements webhook.CustomValidator so a webhook will be registered for the type OTCClusterTemplate.
func (v *OTCClusterTemplateCustomValidator) ValidateCreate(_ context.Context, obj *infrastructurev1beta1.OTCClusterTemplate) (admission.Warnings, error) {
	otcclustertemplatelog.Info("Validation for OTCClusterTemplate upon creation", "name", obj.GetName())
	return nil, nil
}

// ValidateUpdate implements webhook.CustomValidator so a webhook will be registered for the type OTCClusterTemplate.
func (v *OTCClusterTemplateCustomValidator) ValidateUpdate(ctx context.Context, oldObj, newObj *infrastructurev1beta1.OTCClusterTemplate) (admission.Warnings, error) {
	otcclustertemplatelog.Info("Validation for OTCClusterTemplate upon update", "name", newObj.GetName())
	return nil, validateTemplateSpecImmutable(ctx, "OTCClusterTemplate", newObj, oldObj.Spec.Template.Spec, newObj.Spec.Template.Spec)
}

// ValidateDelete implements webhook.CustomValidator so a webhook will be registered for the type OTCClusterTemplate.
func (v *OTCClusterTemplateCustomValidator) ValidateDelete(_ context.Context, obj *infrastructurev1beta1.OTCClusterTemplate) (admission.Warnings, error) {
	otcclustertemplatelog.Info("Validation for OTCClusterTemplate upon deletion", "name", obj.GetName())
	return nil, nil
}
