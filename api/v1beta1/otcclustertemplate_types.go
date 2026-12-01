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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// OTCClusterTemplateSpec defines the desired state of OTCClusterTemplate
type OTCClusterTemplateSpec struct {
	// Template is the OTCCluster template.
	Template OTCClusterTemplateResource `json:"template"`
}

// OTCClusterTemplateResource describes the data needed to create an OTCCluster from a template
type OTCClusterTemplateResource struct {
	// Standard object's metadata (labels/annotations) applied to OTCClusters
	// created from this template — required by the infra-cluster-template
	// contract for label/annotation propagation (ClusterClass topology).
	// +optional
	ObjectMeta clusterv1.ObjectMeta `json:"metadata,omitempty,omitzero"`

	// Spec is the OTCClusterSpec. It is immutable per the CAPI contract:
	// change a cluster template by creating a new OTCClusterTemplate, not by
	// editing this one in place (ClusterClasses reference a specific
	// template). Metadata above stays mutable. Enforced by
	// OTCClusterTemplateCustomValidator (internal/webhook/v1beta1), not CEL —
	// see OTCMachineTemplate's identical comment for why.
	Spec OTCClusterSpec `json:"spec"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:path=otcclustertemplates,scope=Namespaced,categories=cluster-api
// +kubebuilder:metadata:labels=clusterctl.cluster.x-k8s.io/move=

// OTCClusterTemplate is the Schema for the otcclustertemplates API.
// It is consumed by CAPI's topology controller (ClusterClass
// spec.infrastructure.ref) to stamp out OTCCluster objects — there is no
// reconciler for it in this provider.
type OTCClusterTemplate struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`

	Spec OTCClusterTemplateSpec `json:"spec"`
}

// +kubebuilder:object:root=true

// OTCClusterTemplateList contains a list of OTCClusterTemplate
type OTCClusterTemplateList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []OTCClusterTemplate `json:"items"`
}

func init() {
	objectTypes = append(objectTypes, &OTCClusterTemplate{}, &OTCClusterTemplateList{})
}
