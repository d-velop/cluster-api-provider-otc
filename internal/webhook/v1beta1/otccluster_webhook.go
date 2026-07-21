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
	"net"

	ctrl "sigs.k8s.io/controller-runtime"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	infrastructurev1beta1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

// log is for logging in this package.
var otcclusterlog = logf.Log.WithName("otccluster-resource")

// SetupOTCClusterWebhookWithManager registers the webhook for OTCCluster in the manager.
func SetupOTCClusterWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &infrastructurev1beta1.OTCCluster{}).
		WithValidator(&OTCClusterCustomValidator{}).
		Complete()
}

// +kubebuilder:webhook:path=/validate-infrastructure-cluster-x-k8s-io-v1beta1-otccluster,mutating=false,failurePolicy=fail,sideEffects=None,groups=infrastructure.cluster.x-k8s.io,resources=otcclusters,verbs=create;update,versions=v1beta1,name=votccluster-v1beta1.kb.io,admissionReviewVersions=v1

// OTCClusterCustomValidator struct is responsible for validating the OTCCluster resource
// when it is created, updated, or deleted.
//
// The referenced credentials Secret is deliberately NOT validated for
// existence at admission: doing so breaks declarative apply ordering (the
// Secret may sort after the OTCCluster) and aborts `clusterctl move` (the
// Secret is created outside the ownership graph). Missing/incomplete
// credentials surface at reconcile time as a CredentialsUnavailable event and
// a scope error. No peer provider validates secret existence at admission.
type OTCClusterCustomValidator struct{}

// ValidateCreate implements webhook.CustomValidator so a webhook will be registered for the type OTCCluster.
func (v *OTCClusterCustomValidator) ValidateCreate(_ context.Context, obj *infrastructurev1beta1.OTCCluster) (admission.Warnings, error) {
	otcclusterlog.Info("Validation for OTCCluster upon creation", "name", obj.GetName())
	return nil, validateAllowedCIDRs(obj)
}

// ValidateUpdate implements webhook.CustomValidator so a webhook will be registered for the type OTCCluster.
func (v *OTCClusterCustomValidator) ValidateUpdate(_ context.Context, oldObj, newObj *infrastructurev1beta1.OTCCluster) (admission.Warnings, error) {
	otcclusterlog.Info("Validation for OTCCluster upon update", "name", newObj.GetName())
	if err := validateAllowedCIDRs(newObj); err != nil {
		return nil, err
	}
	return nil, validateOTCClusterImmutable(oldObj, newObj)
}

// validateAllowedCIDRs rejects malformed spec.controlPlaneAllowedCIDRs
// entries at admission — a bad CIDR would otherwise surface only as an OTC
// SG-rule create error mid-reconcile. CEL has no CIDR parser, hence Go.
func validateAllowedCIDRs(c *infrastructurev1beta1.OTCCluster) error {
	for _, cidr := range c.Spec.ControlPlaneAllowedCIDRs {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			return fmt.Errorf("spec.controlPlaneAllowedCIDRs: %q is not a valid CIDR", cidr)
		}
	}
	return nil
}

// validateOTCClusterImmutable blocks changes to fields that cannot be honored
// once the cluster's infrastructure exists (Status.Ready). CEL cannot express
// this because a spec XValidation rule cannot read status.
func validateOTCClusterImmutable(oldC, newC *infrastructurev1beta1.OTCCluster) error {
	// controlPlaneLoadBalancer.type is immutable from creation, not just once
	// Ready: the LB backend (shared v2 vs dedicated v3) is pinned as soon as
	// the LB is built, which happens before Ready flips. Formerly a
	// field-level CEL rule, moved here because ControlPlaneLoadBalancerSpec
	// is also embedded in OTCClusterTemplate's template spec, where CEL
	// cannot see the topology dry-run annotation (see the template webhooks).
	// Matching the old CEL transition-rule semantics, only a change between
	// two set values is blocked (nil→set / set→nil pass).
	if oldC.Spec.ControlPlaneLoadBalancer != nil && newC.Spec.ControlPlaneLoadBalancer != nil &&
		oldC.Spec.ControlPlaneLoadBalancer.Type != newC.Spec.ControlPlaneLoadBalancer.Type {
		return fmt.Errorf("spec.controlPlaneLoadBalancer.type is immutable")
	}
	if !oldC.Status.Ready {
		return nil
	}
	var changed []string
	if oldC.Spec.Region != newC.Spec.Region {
		changed = append(changed, "spec.region")
	}
	if oldC.Spec.Network.VPC != newC.Spec.Network.VPC {
		changed = append(changed, "spec.network.vpc")
	}
	if !ptrEqual(oldC.Spec.IdentityRef, newC.Spec.IdentityRef) {
		changed = append(changed, "spec.identityRef")
	}
	if len(changed) > 0 {
		return fmt.Errorf("field(s) immutable after the cluster is Ready: %v", changed)
	}
	return nil
}

// ValidateDelete implements webhook.CustomValidator so a webhook will be registered for the type OTCCluster.
func (v *OTCClusterCustomValidator) ValidateDelete(_ context.Context, obj *infrastructurev1beta1.OTCCluster) (admission.Warnings, error) {
	otcclusterlog.Info("Validation for OTCCluster upon deletion", "name", obj.GetName())
	return nil, nil
}
