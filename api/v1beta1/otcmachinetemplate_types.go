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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// OTCMachineTemplateSpec defines the desired state of OTCMachineTemplate
type OTCMachineTemplateSpec struct {
	// Template is the OTCMachine template.
	Template OTCMachineTemplateResource `json:"template"`
}

// OTCMachineTemplateResource describes the data needed to create an OTCMachine from a template
type OTCMachineTemplateResource struct {
	// Standard object's metadata (labels/annotations) applied to OTCMachines
	// created from this template — required by the infra-machine-template
	// contract for label/annotation propagation (ClusterClass topology,
	// autoscaler annotations).
	// +optional
	ObjectMeta clusterv1.ObjectMeta `json:"metadata,omitempty,omitzero"`

	// Spec is the OTCMachineSpec. It is immutable per the CAPI contract:
	// change a machine template by creating a new OTCMachineTemplate, not by
	// editing this one in place (MachineDeployments reference a specific
	// template). Metadata above stays mutable. Enforced by
	// OTCMachineTemplateCustomValidator (internal/webhook/v1beta1), not CEL:
	// the exemption for CAPI's topology dry-run needs to read
	// metadata.annotations, which root-scoped CRD XValidation rules cannot
	// see (Kubernetes only exposes name/generateName/namespace/labels via
	// self.metadata at that scope — confirmed live 2026-07-12, "undefined
	// field 'annotations'").
	Spec OTCMachineSpec `json:"spec"`
}

// OTCMachineTemplateStatus defines the observed state of OTCMachineTemplate.
type OTCMachineTemplateStatus struct {
	// Capacity is the resource capacity of one machine created from this
	// template (cpu, memory), resolved from the ECS flavor. Consumed by the
	// cluster-autoscaler's clusterapi provider for scale-from-zero: with no
	// live node to inspect, the autoscaler reads node capacity from here
	// (CAPI's opt-in infra-machine-template status contract; the
	// capacity.cluster-autoscaler.kubernetes.io/* annotations override it).
	// +optional
	Capacity corev1.ResourceList `json:"capacity,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=otcmachinetemplates,scope=Namespaced,categories=cluster-api
// +kubebuilder:metadata:labels=clusterctl.cluster.x-k8s.io/move=

// OTCMachineTemplate is the Schema for the otcmachinetemplates API
type OTCMachineTemplate struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`

	Spec OTCMachineTemplateSpec `json:"spec"`
	// +optional
	Status OTCMachineTemplateStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// OTCMachineTemplateList contains a list of OTCMachineTemplate
type OTCMachineTemplateList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []OTCMachineTemplate `json:"items"`
}

func init() {
	objectTypes = append(objectTypes, &OTCMachineTemplate{}, &OTCMachineTemplateList{})
}
