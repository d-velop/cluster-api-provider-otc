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

// OTCCluster status condition Types. Each per-resource condition mirrors one
// reconcile stage; ConditionReady is the summary aggregate.
const (
	ConditionVPCReady                      = "VPCReady"
	ConditionSubnetsReady                  = "SubnetsReady"
	ConditionSecurityGroupsReady           = "SecurityGroupsReady"
	ConditionNATGatewayReady               = "NATGatewayReady"
	ConditionControlPlaneLoadBalancerReady = "ControlPlaneLoadBalancerReady"
	ConditionReady                         = "Ready"

	// ConditionCCMConfigReady reports whether the CCM cloud.conf Secret has
	// been written into the workload cluster (ccm: otc clusters only).
	ConditionCCMConfigReady = "CCMConfigReady"

	// ConditionCSIConfigReady reports whether the CSI driver's cloud.conf
	// Secret has been written into the workload cluster (csi: otc clusters
	// only).
	ConditionCSIConfigReady = "CSIConfigReady"
)

// OTCCluster status condition Reasons.
const (
	// ReasonReconciled marks a stage that completed successfully.
	ReasonReconciled = "Reconciled"
	// ReasonReconcileFailed marks a stage whose OTC API call returned an error.
	ReasonReconcileFailed = "ReconcileFailed"
	// ReasonProvisioning marks a resource accepted by OTC but not yet ACTIVE
	// (the reconcile requeued).
	ReasonProvisioning = "Provisioning"
	// ReasonProvisioningTimeout marks a terminal stuck state (e.g. NAT gateway
	// ERROR or PENDING_CREATE past the provisioning timeout). The NAT reconcile
	// short-circuit guard matches on this exact string — do not change it.
	ReasonProvisioningTimeout = "ProvisioningTimeout"
)

// OTCClusterSpec defines the desired state of OTCCluster
type OTCClusterSpec struct {
	// Region is the OTC region (e.g., "eu-de")
	// +kubebuilder:validation:Required
	Region string `json:"region"`

	// ControlPlaneEndpoint represents the endpoint used to communicate with the control plane.
	// +optional
	ControlPlaneEndpoint APIEndpoint `json:"controlPlaneEndpoint,omitempty"`

	// Network contains network configuration
	// +optional
	Network NetworkSpec `json:"network,omitempty"`

	// ControlPlaneLoadBalancer optionally fronts the control plane with a
	// load balancer (shared or dedicated ELB, per Type) instead of an EIP
	// bound to a single CP node.
	// +optional
	ControlPlaneLoadBalancer *ControlPlaneLoadBalancerSpec `json:"controlPlaneLoadBalancer,omitempty"`

	// IdentityRef is a reference to an OTC identity (credentials) to use for this cluster
	// +optional
	IdentityRef *OTCIdentityReference `json:"identityRef,omitempty"`

	// FailureDomains is the list of OTC availability zones (e.g.
	// "eu-de-01","eu-de-02") to expose as CAPI failure domains. KCP and
	// MachineDeployment spread machines across them. When empty, a single
	// failure domain "<region>-01" is published (no spreading).
	// +optional
	// +kubebuilder:validation:items:MinLength=1
	FailureDomains []string `json:"failureDomains,omitempty"`

	// SSHKeyName references a pre-existing OTC keypair (by name, in the
	// cluster's project) to inject into all machines. When set, the provider
	// neither generates a keypair nor writes the <cluster>-ssh-private-key
	// Secret, and teardown leaves the keypair alone (it is user-owned; the
	// user also holds the private key). When empty (the default), a keypair
	// is generated per cluster and its private key stored in the Secret.
	// The referenced keypair must exist or machine creation fails.
	// +optional
	// +kubebuilder:validation:MinLength=1
	SSHKeyName *string `json:"sshKeyName,omitempty"`

	// ControlPlaneAllowedCIDRs restricts which source CIDRs may reach the
	// Kubernetes API server (TCP 6443) through the default control-plane
	// security group. Empty (the default) allows 0.0.0.0/0. Applied when the
	// default security groups are created — changing it on a provisioned
	// cluster has no effect — and ignored entirely when
	// spec.network.securityGroups brings custom groups (those rules are the
	// operator's). The OTC ELB health-probe rule (100.125.0.0/16) is kept
	// independently in LB mode. Caveat: behind a shared ELB the filter is
	// only effective when the listener preserves the client source IP;
	// SNAT'd traffic arrives from the ELB range instead. CIDR syntax is
	// validated at admission.
	// +optional
	// +kubebuilder:validation:MaxItems=20
	// +kubebuilder:validation:items:MinLength=1
	ControlPlaneAllowedCIDRs []string `json:"controlPlaneAllowedCIDRs,omitempty"`
}

// ControlPlaneLBEnabled reports whether the control plane is fronted by an
// OTC ELB (Spec.ControlPlaneLoadBalancer set and Enabled). The one spelling
// of the LB-vs-EIP-on-node discriminator, shared by the controllers, the
// networking service, and the security-group defaults.
func (s *OTCClusterSpec) ControlPlaneLBEnabled() bool {
	return s.ControlPlaneLoadBalancer != nil && s.ControlPlaneLoadBalancer.Enabled
}

// APIEndpoint represents a reachable Kubernetes API endpoint.
type APIEndpoint struct {
	// Host is the hostname on which the API server is serving.
	Host string `json:"host"`

	// Port is the port on which the API server is serving.
	Port int32 `json:"port"`
}

// NetworkSpec defines the network configuration
type NetworkSpec struct {
	// VPC defines VPC configuration. If empty, a new VPC will be created.
	// +optional
	VPC VPCSpec `json:"vpc,omitempty"`

	// Subnets defines the subnets to use. If empty, new subnets will be created.
	// +optional
	Subnets []SubnetSpec `json:"subnets,omitempty"`

	// SecurityGroups defines security groups to use
	// +optional
	SecurityGroups []SecurityGroupSpec `json:"securityGroups,omitempty"`

	// SkipNATGateway disables the cluster-scoped NAT gateway for outbound
	// worker egress. Dev/test only — production workloads should rely on
	// the gateway for shared egress. Useful when every worker has its own
	// per-machine EIP via OTCMachine.Spec.FloatingIP=true, or when the
	// OTC NAT service is unavailable.
	// +optional
	SkipNATGateway bool `json:"skipNATGateway,omitempty"`
}

// VPCSpec defines VPC configuration
type VPCSpec struct {
	// ID is the ID of an existing VPC to use
	// +optional
	ID string `json:"id,omitempty"`

	// Name is the name of the VPC. Used for creation or lookup.
	// +optional
	Name string `json:"name,omitempty"`

	// CIDR is the CIDR block for the VPC
	// +kubebuilder:default="192.168.0.0/16"
	// +optional
	CIDR string `json:"cidr,omitempty"`
}

// SubnetSpec defines subnet configuration
type SubnetSpec struct {
	// ID is the ID of an existing subnet
	// +optional
	ID string `json:"id,omitempty"`

	// Name is the subnet name
	// +optional
	Name string `json:"name,omitempty"`

	// CIDR is the subnet CIDR
	// +optional
	CIDR string `json:"cidr,omitempty"`

	// AvailabilityZone is the AZ for this subnet
	// +optional
	AvailabilityZone string `json:"availabilityZone,omitempty"`

	// DNS overrides the subnet's DNS resolvers (primary, secondary). Defaults
	// to the OTC-internal resolvers (100.125.4.25 / 100.125.129.199), which
	// per OTC docs are the same in all regions. Set this for custom-DNS or
	// air-gapped setups.
	// +optional
	// +kubebuilder:validation:MaxItems=2
	DNS []string `json:"dns,omitempty"`
}

// SecurityGroupSpec defines security group configuration
type SecurityGroupSpec struct {
	// ID is the ID of an existing security group
	// +optional
	ID string `json:"id,omitempty"`

	// Name is the security group name
	// +optional
	Name string `json:"name,omitempty"`

	// Rules defines security group rules
	// +optional
	Rules []SecurityGroupRule `json:"rules,omitempty"`
}

// Security group rule directions — the values behind Direction's Enum
// marker. Untyped so they also assign directly to the OTC SDK's rule opts.
const (
	RuleDirectionIngress = "ingress"
	RuleDirectionEgress  = "egress"
)

// SecurityGroupRule defines a security group rule
type SecurityGroupRule struct {
	// Direction is the rule direction (ingress/egress)
	// +kubebuilder:validation:Enum=ingress;egress
	Direction string `json:"direction"`

	// Protocol is the IP protocol
	// +optional
	Protocol string `json:"protocol,omitempty"`

	// PortRangeMin is the minimum port
	// +optional
	PortRangeMin *int32 `json:"portRangeMin,omitempty"`

	// PortRangeMax is the maximum port
	// +optional
	PortRangeMax *int32 `json:"portRangeMax,omitempty"`

	// RemoteIPPrefix is the remote IP prefix (CIDR). Mutually exclusive with
	// RemoteGroupID; if both are set, RemoteGroupID wins.
	// +optional
	RemoteIPPrefix string `json:"remoteIPPrefix,omitempty"`

	// RemoteGroupID scopes the rule to traffic from another security group
	// instead of a CIDR. The literal value "self" is resolved to the security
	// group the rule belongs to, which is how node-to-node rules (etcd, kubelet)
	// are confined to the control-plane nodes.
	// +optional
	RemoteGroupID string `json:"remoteGroupID,omitempty"`
}

// LoadBalancerType discriminates the two control-plane LB backends. OTC
// exposes shared and dedicated ELBs as two distinct products with separate
// APIs (terraform models them as separate resources:
// opentelekomcloud_lb_loadbalancer_v2 for shared, _v3 for dedicated — there
// is no in-resource "type" field to mirror). Typing the discriminator makes
// "compare against the constants, never string literals" compiler-enforced.
// +kubebuilder:validation:Enum=dedicated;shared
type LoadBalancerType string

const (
	// LoadBalancerTypeShared selects the shared/classic Neutron LBaaS v2 ELB.
	LoadBalancerTypeShared LoadBalancerType = "shared"
	// LoadBalancerTypeDedicated selects the single-tenant ELB v3 (guaranteed=true).
	LoadBalancerTypeDedicated LoadBalancerType = "dedicated"
)

// ControlPlaneLoadBalancerSpec configures an OTC ELB as the control-plane
// endpoint instead of an EIP bound to a single CP node.
type ControlPlaneLoadBalancerSpec struct {
	// Enabled fronts the control plane with an ELB. When false (the default),
	// the control-plane endpoint is an EIP associated directly to the
	// control-plane node.
	// +optional
	Enabled bool `json:"enabled,omitempty"`

	// Type selects the OTC ELB billing model.
	// "shared" provisions a shared ELB (OTC guaranteed=false, default).
	// "dedicated" provisions a single-tenant ELB (OTC guaranteed=true).
	// Type is immutable: the LB backend (shared v2 vs dedicated v3) is chosen at
	// creation and cannot change afterward — the built LB's ID and the client
	// used to manage/tear it down are backend-specific, so flipping Type on a
	// live cluster would wedge the reconcile. Enforced by the OTCCluster
	// webhook (and by OTCClusterTemplate's whole-spec immutability), NOT by a
	// field-level CEL rule: this struct is embedded in the template's spec,
	// where CEL cannot see the topology dry-run annotation and would break
	// ClusterClass upgrades (the same trap e0ce4af fixed at template root).
	// +optional
	// +kubebuilder:default=shared
	Type LoadBalancerType `json:"type"`

	// AvailabilityZones lists the OTC availability zones the ELB is spread
	// across (maps to the ELB availability_zone_list). When empty, the AZ is
	// derived from Spec.Region as "<region>-01".
	// +optional
	// +kubebuilder:validation:items:MinLength=1
	AvailabilityZones []string `json:"availabilityZones,omitempty"`
}

// OTCIdentityReference is a reference to OTC credentials.
type OTCIdentityReference struct {
	// Name is the name of the Secret containing the credentials, in the same
	// namespace as the OTCCluster. Cross-namespace references are deliberately
	// not supported: they would let any OTCCluster author read any Secret the
	// controller can access (CAPO takes the same stance; CAPA gates sharing
	// behind identity CRDs with allowedNamespaces).
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// ClusterStatusError is a terminal cluster infrastructure failure reason. The
// value mirrors CAPI's deprecated capierrors.ClusterStatusError wire value so
// core CAPI tooling interprets it, without importing the deprecated package
// (the same pattern as MachineStatusError).
type ClusterStatusError string

// CreateClusterError means cluster infrastructure provisioning failed
// terminally (e.g. NAT gateway or control-plane LB stuck past its
// provisioning timeout). The operator deletes the OTCCluster to retry.
const CreateClusterError ClusterStatusError = "CreateError"

// OTCClusterStatus defines the observed state of OTCCluster.
type OTCClusterStatus struct {
	// Ready indicates the infrastructure is ready
	// +optional
	Ready bool `json:"ready"`

	// FailureReason is set to a terminal ClusterStatusError when cluster
	// infrastructure provisioning failed in a way reconciliation cannot
	// recover from (set-once; delete the OTCCluster to retry). Transient
	// OTC API errors never set it.
	// +optional
	FailureReason *ClusterStatusError `json:"failureReason,omitempty"`

	// FailureMessage is the human-readable detail for FailureReason.
	// +optional
	FailureMessage *string `json:"failureMessage,omitempty"`

	// Network contains network resource IDs
	// +optional
	Network NetworkStatus `json:"network,omitempty"`

	// FailureDomains contains the failure domains for machines
	// +optional
	FailureDomains map[string]FailureDomain `json:"failureDomains,omitempty"`

	// Conditions represent the current state of the cluster
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// CCMConfigCredentialsRevision is the resourceVersion of the credentials
	// Secret the CCM's cloud.conf was last rendered from. A credential
	// rotation changes the Secret's resourceVersion, which re-opens the
	// otherwise condition-gated CCM config write so the new AK/SK propagate
	// into the workload cluster.
	// +optional
	CCMConfigCredentialsRevision string `json:"ccmConfigCredentialsRevision,omitempty"`

	// CSIConfigCredentialsRevision is the resourceVersion of the credentials
	// Secret the CSI driver's cloud.conf was last rendered from; same
	// rotation-driven re-sync semantics as CCMConfigCredentialsRevision.
	// +optional
	CSIConfigCredentialsRevision string `json:"csiConfigCredentialsRevision,omitempty"`
}

// NetworkStatus contains the IDs of created network resources
type NetworkStatus struct {
	// VPCID is the ID of the VPC
	// +optional
	VPCID string `json:"vpcID,omitempty"`

	// Subnets contains the reconciled subnets. Reuses the spec type
	// (deliberately — the reconciled record IS the resolved spec, IDs filled
	// in); spec-only field docs like "if empty, new subnets will be created"
	// do not apply here.
	// +optional
	Subnets []SubnetSpec `json:"subnets,omitempty"`

	// SecurityGroups contains the reconciled security groups (same spec-type
	// reuse as Subnets above).
	// +optional
	SecurityGroups []SecurityGroupSpec `json:"securityGroups,omitempty"`

	// ControlPlaneFIP is the cluster-scoped Elastic IP fronting the control plane
	// API endpoint. Allocated by the controller when reconciling the OTCCluster.
	// +optional
	ControlPlaneFIP *FloatingIPStatus `json:"controlPlaneFIP,omitempty"`

	// NATGateway is the cluster-scoped OTC NAT gateway providing outbound
	// internet egress for worker subnets.
	// +optional
	NATGateway *NATGatewayStatus `json:"natGateway,omitempty"`

	// ControlPlaneLoadBalancer records the load balancer (shared or dedicated
	// ELB) fronting the control plane, when
	// Spec.ControlPlaneLoadBalancer.Enabled is set.
	// +optional
	ControlPlaneLoadBalancer *LoadBalancerStatus `json:"controlPlaneLoadBalancer,omitempty"`
}

// NATGatewayStatus describes the cluster-scoped NAT gateway plus its dedicated
// EIP and associated SNAT rule. Fields populate one at a time during reconcile
// (EIP first, then subnet ID, then gateway ID, then SNAT rule ID) so all are
// optional in the schema; the controller enforces the invariant that all are
// eventually set.
type NATGatewayStatus struct {
	// ID is the OTC NAT gateway UUID.
	// +optional
	ID string `json:"id,omitempty"`

	// EIP is the dedicated Elastic IP backing the SNAT rule. Distinct from
	// the control plane EIP (a SNAT rule pins its EIP). Nil until allocated
	// (a pointer, like its sibling NetworkStatus.ControlPlaneFIP — nil means
	// not-yet, matching the one-field-at-a-time populate order above).
	// +optional
	EIP *FloatingIPStatus `json:"eip,omitempty"`

	// SNATRuleID is the OTC SNAT rule UUID.
	// +optional
	SNATRuleID string `json:"snatRuleID,omitempty"`

	// GatewaySubnetID is the ID of the dedicated small (/28) subnet used as the
	// NAT gateway's InternalNetworkID. A separate subnet avoids OTC's
	// NetworkHasNatGateway rejection that persists after stuck PENDING_CREATE
	// gateways leave ghost state on the worker subnet.
	// +optional
	GatewaySubnetID string `json:"gatewaySubnetID,omitempty"`

	// CreationAttemptedAt records the first time the controller invoked
	// CreateNATGateway. While set, the controller only ever calls
	// FindNATGatewayByName — never CreateNATGateway — so a transient OTC
	// failure during the original create cannot produce duplicate orphans.
	// Also used as the start of the 10-minute provisioning timeout that
	// flips NATGatewayReady=False on PENDING_CREATE that never resolves.
	// +optional
	CreationAttemptedAt *metav1.Time `json:"creationAttemptedAt,omitempty"`
}

// FloatingIPStatus describes a reserved OTC Elastic IP.
type FloatingIPStatus struct {
	// ID is the OTC EIP UUID.
	// +optional
	ID string `json:"id,omitempty"`

	// Address is the public IP address (e.g. 80.158.x.y).
	// +optional
	Address string `json:"address,omitempty"`
}

// LoadBalancerStatus records the OTC load balancer (shared or dedicated ELB)
// fronting the control plane.
type LoadBalancerStatus struct {
	// +optional
	ID string `json:"id,omitempty"`
	// Type records which LB backend created this LB ("shared" = Neutron LBaaS v2,
	// "dedicated" = ELB v3), so members and teardown use the matching client.
	// +optional
	Type LoadBalancerType `json:"type,omitempty"`
	// +optional
	ListenerID string `json:"listenerID,omitempty"`
	// +optional
	PoolID string `json:"poolID,omitempty"`
	// +optional
	MonitorID string `json:"monitorID,omitempty"`
	// +optional
	VIPAddress string `json:"vipAddress,omitempty"`
	// +optional
	VIPPortID string `json:"vipPortID,omitempty"`

	// CreationAttemptedAt records when the controller first persisted this LB's
	// ID (created or adopted). It anchors the provisioning timeout: an LB that
	// never leaves PENDING_CREATE/PENDING_UPDATE within lbProvisioningTimeout is
	// treated as definitively stuck, flipping ControlPlaneLoadBalancerReady=False
	// instead of requeuing forever.
	// +optional
	CreationAttemptedAt *metav1.Time `json:"creationAttemptedAt,omitempty"`
}

// FailureDomain represents an OTC availability zone
type FailureDomain struct {
	// ControlPlane determines if this is a suitable failure domain for control plane machines
	// +optional
	ControlPlane *bool `json:"controlPlane,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=otcclusters,scope=Namespaced,categories=cluster-api,shortName=otcc
// +kubebuilder:metadata:labels=clusterctl.cluster.x-k8s.io/move=
// +kubebuilder:printcolumn:name="Cluster",type=string,JSONPath=`.metadata.labels['cluster\.x-k8s\.io/cluster-name']`,description="Owning CAPI Cluster"
// +kubebuilder:printcolumn:name="Ready",type=boolean,JSONPath=`.status.ready`
// +kubebuilder:printcolumn:name="Endpoint",type=string,JSONPath=`.spec.controlPlaneEndpoint.host`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// OTCCluster is the Schema for the otcclusters API
type OTCCluster struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of OTCCluster
	// +required
	Spec OTCClusterSpec `json:"spec"`

	// status defines the observed state of OTCCluster
	// +optional
	Status OTCClusterStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// OTCClusterList contains a list of OTCCluster
type OTCClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []OTCCluster `json:"items"`
}

func init() {
	objectTypes = append(objectTypes, &OTCCluster{}, &OTCClusterList{})
}
