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
)

// MachineStatusError is a terminal machine failure reason. The values mirror
// the (deprecated) sigs.k8s.io/cluster-api/errors machine errors so CAPI core
// keeps reading them unchanged; defining the type locally avoids coupling this
// API module to the deprecated package.
type MachineStatusError string

const (
	// CreateMachineError marks an unrecoverable failure while creating the
	// instance (create job failed, instance entered ERROR during provisioning).
	CreateMachineError MachineStatusError = "CreateError"
	// UpdateMachineError marks an unrecoverable failure of a running instance
	// (deleted out-of-band, entered ERROR).
	UpdateMachineError MachineStatusError = "UpdateError"
)

// OTCMachine status condition Type. The ECS instance is the machine's single
// real resource, so InstanceReady is the per-resource condition; Status.Ready
// stays the CAPI-contract summary field.
const (
	ConditionInstanceReady = "InstanceReady"
)

// OTCMachine status condition Reasons (in addition to the shared ReasonReconciled).
const (
	// ReasonWaitingForBootstrapData marks a machine blocked on the kubeadm
	// bootstrap Secret that has not been rendered yet.
	ReasonWaitingForBootstrapData = "WaitingForBootstrapData"
	// ReasonWaitingForClusterInfrastructure marks a machine waiting for the
	// owning cluster's infrastructure (VPC/subnets/SGs) to become ready.
	ReasonWaitingForClusterInfrastructure = "WaitingForClusterInfrastructure"
	// ReasonCreating marks an in-flight ECS create job (submitted / polling).
	ReasonCreating = "Creating"
	// ReasonBuilding marks an instance in the OTC BUILD/REBUILD state.
	ReasonBuilding = "Building"
	// ReasonInvalidNetworkRef marks a machine whose Spec.Subnet or
	// Spec.SecurityGroups reference IDs not present in the owning cluster's
	// reconciled network. Create is withheld until the spec is corrected.
	ReasonInvalidNetworkRef = "InvalidNetworkRef"
	// ReasonInvalidBootstrapFormat marks a machine whose bootstrap data
	// Secret declares a format other than cloud-config or ignition — the
	// only formats OTC ECS user_data can boot. Create is withheld: passing
	// it through would boot a node that never joins.
	ReasonInvalidBootstrapFormat = "InvalidBootstrapFormat"
)

// OTCMachineSpec defines the desired state of OTCMachine
type OTCMachineSpec struct {
	// ProviderID is the unique identifier as specified by the cloud provider
	// +optional
	ProviderID *string `json:"providerID,omitempty"`

	// Flavor is the ECS flavor (e.g., "s2.large.2")
	// +kubebuilder:validation:Required
	Flavor string `json:"flavor"`

	// Image selects the ECS boot image, by ID or by name (exactly one).
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="(has(self.id) ? 1 : 0) + (has(self.name) ? 1 : 0) == 1",message="exactly one of image.id or image.name must be set"
	Image ImageRef `json:"image"`

	// RootVolume defines the root volume configuration
	// +optional
	RootVolume *VolumeSpec `json:"rootVolume,omitempty"`

	// DataVolumes are additional EVS data disks attached to the instance at
	// creation, in order. Formatting and mounting is the node's responsibility
	// (cloud-init / Ignition). Immutable once the instance is provisioned.
	// +optional
	DataVolumes []VolumeSpec `json:"dataVolumes,omitempty"`

	// Subnet pins the instance's NIC to a specific subnet of the owning
	// cluster (by ID). When unset, the subnet is AZ-correlated from the
	// cluster's subnets.
	// +optional
	Subnet *SubnetRef `json:"subnet,omitempty"`

	// SecurityGroups overrides the security groups attached to the instance
	// (by ID; must belong to the owning cluster's reconciled network). When
	// empty, a role-aware default applies: control-plane machines join all of
	// the cluster's security groups, workers join all except the control-plane
	// one (least privilege — nothing on a worker needs the CP SG's etcd or
	// kubelet rules). When the cluster uses a custom
	// Spec.Network.SecurityGroups list, all of them are attached regardless
	// of role.
	// +optional
	SecurityGroups []SecurityGroupRef `json:"securityGroups,omitempty"`

	// FloatingIP indicates if a floating IP should be assigned
	// +optional
	FloatingIP bool `json:"floatingIP,omitempty"`

	// AvailabilityZone is the OTC availability zone the instance is created in
	// (e.g., "eu-de-01"). OTC flavors are AZ-specific; set this when the default
	// AZ does not expose the requested flavor.
	// +optional
	AvailabilityZone string `json:"availabilityZone,omitempty"`

	// ServerGroupPolicy selects the OTC ECS server-group placement policy for
	// this machine's pool (all machines from one OTCMachineTemplate share a
	// group: <cluster>-control-plane for the control plane, <cluster>-md-<name>
	// for a MachineDeployment). Empty (the default) means no server group —
	// placement is left to OTC. "anti-affinity" forces same-pool members onto
	// distinct physical hosts; it is OTC's only supported group policy and
	// mirrors the CCE node-level default. Note it is a HARD constraint: an ECS
	// create fails if no distinct host is available, so avoid it for very large
	// single-AZ pools. Resolving the group is best-effort — if the group API
	// call fails (e.g. missing ecs:serverGroups:manage), the instance is still
	// created without the placement hint.
	// +kubebuilder:validation:Enum=anti-affinity
	// +optional
	ServerGroupPolicy string `json:"serverGroupPolicy,omitempty"`
}

// ServerGroupPolicyAntiAffinity is the only server-group placement policy OTC
// accepts (soft-anti-affinity/affinity/soft-affinity are rejected by the ECS
// API) — the single value behind ServerGroupPolicy's Enum marker.
const ServerGroupPolicyAntiAffinity = "anti-affinity"

// ImageRef selects an ECS boot image by ID or by name (exactly one — enforced
// by CEL on the field).
type ImageRef struct {
	// ID is the image UUID (IMS image ID).
	// +optional
	ID string `json:"id,omitempty"`

	// Name is the image name; resolved to the newest active image with that
	// name at instance-create time. Prefer ID for production machines so a
	// later image upload cannot change what new pool members boot.
	// +optional
	Name string `json:"name,omitempty"`
}

// SubnetRef references a subnet of the owning cluster.
type SubnetRef struct {
	// ID is the VPC subnet ID.
	// +kubebuilder:validation:MinLength=1
	ID string `json:"id"`
}

// SecurityGroupRef references a security group of the owning cluster.
type SecurityGroupRef struct {
	// ID is the security group ID.
	// +kubebuilder:validation:MinLength=1
	ID string `json:"id"`
}

// VolumeSpec defines volume configuration
type VolumeSpec struct {
	// Type is the EVS volume type.
	// +kubebuilder:validation:Enum=SSD;SAS;SATA;GPSSD;ESSD
	// +kubebuilder:default=SSD
	Type string `json:"type,omitempty"`

	// Size is the volume size in GB.
	// +kubebuilder:validation:Minimum=10
	// +kubebuilder:validation:Maximum=32768
	// +kubebuilder:default=40
	Size int64 `json:"size,omitempty"`

	// Encrypted enables OTC EVS encryption (KMS) for this volume. Encryption is
	// applied at create time and is immutable afterwards. Requires the EVS→KMS
	// access grant (agency) to exist in the project, or the ECS create fails.
	// +optional
	Encrypted bool `json:"encrypted,omitempty"`

	// KMSKeyID is the Customer Master Key (CMK) ID used to encrypt this volume.
	// Only honored when Encrypted is true; when empty, the EVS default master
	// key (evs/default) is used.
	// +optional
	KMSKeyID string `json:"kmsKeyID,omitempty"`
}

// OTCMachineStatus defines the observed state of OTCMachine.
type OTCMachineStatus struct {
	// Ready indicates the machine is ready
	// +optional
	Ready bool `json:"ready"`

	// InstanceID is the OTC instance ID
	// +optional
	InstanceID *string `json:"instanceID,omitempty"`

	// JobID is the in-flight OTC ECS create job. Set when a create is
	// submitted and cleared once the job succeeds and InstanceID is recorded.
	// Lets the reconcile poll job completion without blocking the goroutine.
	// +optional
	JobID *string `json:"jobID,omitempty"`

	// Addresses contains the machine's addresses
	// +optional
	Addresses []MachineAddress `json:"addresses,omitempty"`

	// FloatingIP records the per-machine Elastic IP allocated when
	// Spec.FloatingIP=true. Dev/test only — production workers should rely
	// on the cluster-scoped NAT gateway for egress.
	// +optional
	FloatingIP *FloatingIPStatus `json:"floatingIP,omitempty"`

	// PoolMemberID is the ELB backend-pool member registered for this
	// control-plane node when the cluster uses a control-plane ELB.
	// +optional
	PoolMemberID *string `json:"poolMemberID,omitempty"`

	// ServerGroupID is the OTC ECS (Nova) server group this instance was placed
	// in for anti-affinity, when the machine belongs to a pool that opted in via
	// Spec.ServerGroupPolicy. Empty for standalone machines or when unset.
	// Set once at create time; reused across requeues so the group is resolved
	// only once per machine.
	// +optional
	ServerGroupID *string `json:"serverGroupID,omitempty"`

	// FailureReason is set to a terminal MachineStatusError when the instance
	// fails unrecoverably (create job failed, or instance entered ERROR). CAPI
	// core propagates it to Machine.status, after which MachineSet/KCP remediate
	// by deleting and replacing this machine.
	// +optional
	FailureReason *MachineStatusError `json:"failureReason,omitempty"`

	// FailureMessage is a human-readable description accompanying FailureReason.
	// +optional
	FailureMessage *string `json:"failureMessage,omitempty"`

	// Conditions represent the current state
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Machine address types — the values behind MachineAddress.Type's Enum
// marker (they mirror clusterv1.MachineAddressType's values). Only the two
// the controller actually emits get constants.
const (
	MachineAddressInternalIP = "InternalIP"
	MachineAddressExternalIP = "ExternalIP"
)

// MachineAddress contains information about a machine address.
// Deliberately a local copy of clusterv1.MachineAddress (same two fields,
// same enum) rather than a reuse: it insulates this CRD's serialized schema
// from CAPI's ongoing v1beta2 type churn.
type MachineAddress struct {
	// Type is the machine address type.
	// +kubebuilder:validation:Enum=Hostname;ExternalIP;InternalIP;ExternalDNS;InternalDNS
	Type string `json:"type"`

	// Address is the machine address
	Address string `json:"address"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=otcmachines,scope=Namespaced,categories=cluster-api,shortName=otcm
// +kubebuilder:metadata:labels=clusterctl.cluster.x-k8s.io/move=
// +kubebuilder:printcolumn:name="Cluster",type=string,JSONPath=`.metadata.labels['cluster\.x-k8s\.io/cluster-name']`,description="Owning CAPI Cluster"
// +kubebuilder:printcolumn:name="Ready",type=boolean,JSONPath=`.status.ready`
// +kubebuilder:printcolumn:name="InstanceID",type=string,JSONPath=`.status.instanceID`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// OTCMachine is the Schema for the otcmachines API
type OTCMachine struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of OTCMachine
	// +required
	Spec OTCMachineSpec `json:"spec"`

	// status defines the observed state of OTCMachine
	// +optional
	Status OTCMachineStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// OTCMachineList contains a list of OTCMachine
type OTCMachineList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []OTCMachine `json:"items"`
}

func init() {
	objectTypes = append(objectTypes, &OTCMachine{}, &OTCMachineList{})
}
