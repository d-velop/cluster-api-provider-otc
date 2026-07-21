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

package compute

import (
	"fmt"
	"slices"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/compute/v2/servers"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/ecs/v1/cloudservers"
	"k8s.io/klog/v2"
)

// ECS instance states consumed by the machine controller's status switch.
// OTC uses the same ACTIVE/ERROR vocabulary as its networking resources, but
// the instance states belong here, next to GetInstanceDetails.
const (
	InstanceStatusActive  = "ACTIVE"
	InstanceStatusBuild   = "BUILD"
	InstanceStatusRebuild = "REBUILD"
	InstanceStatusError   = "ERROR"
)

// InstanceDetails holds current state of an OTC ECS instance.
type InstanceDetails struct {
	ID          string
	Status      string
	InternalIPs []string
	// PortID is the OTC Neutron port ID for the primary NIC, used to
	// associate an EIP to this instance.
	PortID string
}

// ReconcileInstanceInput holds parameters for instance reconciliation
type ReconcileInstanceInput struct {
	VPCID          string
	SubnetID       string
	SecurityGroups []string // OTC ECS V1 requires security group IDs
	KeyPairName    string
	UserData       string
	// ServerGroupID, when non-empty, places the instance into an OTC ECS
	// (Nova) server group for anti-affinity via os:scheduler_hints.
	ServerGroupID string
}

// ownershipTagKey is the ECS server-tag key marking instances this provider
// created; the value is "<namespace>.<cluster>" (mirrors the VPC ownership
// tag). Machine names are only cluster-qualified, so orphan recovery by name
// must verify this marker to avoid adopting a same-named machine of another
// cluster.
const ownershipTagKey = "capotc-cluster"

// ownershipTagValue is the marker value for the owning cluster.
func ownershipTagValue(machineScope *scope.MachineScope) string {
	return machineScope.OTCCluster.Namespace + "." + machineScope.OTCCluster.Name
}

// SubmitInstanceCreate submits an async ECS create job and returns its job ID,
// WITHOUT waiting for completion. If the machine already has an InstanceID, or
// an instance with this name already exists (orphan recovery after lost
// status), it returns that instanceID instead and no job is submitted.
// Exactly one of jobID / instanceID is non-empty on success.
func SubmitInstanceCreate(
	machineScope *scope.MachineScope, input ReconcileInstanceInput,
) (jobID string, instanceID string, err error) {
	if machineScope.OTCClient == nil {
		return "", "", fmt.Errorf("OTC client not initialized")
	}

	spec := machineScope.OTCMachine.Spec

	if machineScope.OTCMachine.Status.InstanceID != nil {
		return "", *machineScope.OTCMachine.Status.InstanceID, nil
	}

	existingID, err := findInstanceByName(machineScope.OTCClient, machineScope.Machine.Name,
		ownershipTagKey+"="+ownershipTagValue(machineScope))
	if err != nil {
		return "", "", fmt.Errorf("failed to look up instance by name: %w", err)
	}
	if existingID != "" {
		return "", existingID, nil
	}

	if input.VPCID == "" {
		return "", "", fmt.Errorf("VPC ID is required to create an ECS instance")
	}
	if input.SubnetID == "" {
		return "", "", fmt.Errorf("subnet ID is required to create an ECS instance")
	}

	sgs := make([]cloudservers.SecurityGroup, 0, len(input.SecurityGroups))
	for _, id := range input.SecurityGroups {
		sgs = append(sgs, cloudservers.SecurityGroup{ID: id})
	}

	// Resolve Spec.Image (ID or name) to an image UUID — the ECS create
	// requires a UUID; IDs pass through without an IMS call.
	imageID, err := ResolveImageRef(machineScope.OTCClient, spec.Image)
	if err != nil {
		return "", "", fmt.Errorf("failed to resolve image %+v: %w", spec.Image, err)
	}

	rootVolume := cloudservers.RootVolume{VolumeType: "SSD", Size: 40}
	if spec.RootVolume != nil {
		if spec.RootVolume.Type != "" {
			rootVolume.VolumeType = spec.RootVolume.Type
		}
		if spec.RootVolume.Size > 0 {
			rootVolume.Size = int(spec.RootVolume.Size)
		}
		rootVolume.Metadata = volumeMetadata(*spec.RootVolume)
	}

	createOpts := cloudservers.CreateOpts{
		Name:           machineScope.Machine.Name,
		FlavorRef:      spec.Flavor,
		ImageRef:       imageID,
		VpcId:          input.VPCID,
		Nics:           []cloudservers.Nic{{SubnetId: input.SubnetID}},
		RootVolume:     rootVolume,
		DataVolumes:    toDataVolumes(spec.DataVolumes),
		SecurityGroups: sgs,
		KeyName:        input.KeyPairName,
		UserData:       []byte(input.UserData),
		ServerTags:     []cloudservers.ServerTags{{Key: ownershipTagKey, Value: ownershipTagValue(machineScope)}},
	}
	// AZ precedence: the failure domain CAPI assigned to the owner Machine
	// (KCP/MachineDeployment spreading) wins; otherwise OTCMachine.Spec.
	if az := ResolveAvailabilityZone(machineScope.Machine.Spec.FailureDomain, spec.AvailabilityZone); az != "" {
		createOpts.AvailabilityZone = &az
	}
	createOpts.SchedulerHints = schedulerHintFor(input.ServerGroupID)

	job, err := cloudservers.Create(machineScope.OTCClient.ComputeV1, createOpts).ExtractJobResponse()
	if err != nil {
		return "", "", fmt.Errorf("failed to submit instance create job: %w", err)
	}
	return job.JobID, "", nil
}

// schedulerHintFor returns the ECS scheduler hint placing the instance into the
// given server group, or nil when no group applies (standalone machine).
func schedulerHintFor(serverGroupID string) *cloudservers.SchedulerHints {
	if serverGroupID == "" {
		return nil
	}
	return &cloudservers.SchedulerHints{Group: serverGroupID}
}

// volumeMetadata returns the OTC EVS create metadata for a volume, or nil when
// encryption is off. OTC encrypts an EVS disk at create time via the metadata
// keys __system__encrypted ("1") and, optionally, __system__cmkid (the CMK ID);
// when no CMK is given the EVS default master key (evs/default) is used.
func volumeMetadata(v infrav1.VolumeSpec) map[string]any {
	if !v.Encrypted {
		return nil
	}
	md := map[string]any{"__system__encrypted": "1"}
	if v.KMSKeyID != "" {
		md["__system__cmkid"] = v.KMSKeyID
	}
	return md
}

// toDataVolumes maps the machine spec's additional volumes to the ECS create
// API's data-disk list, preserving order and applying encryption metadata.
// Returns nil for an empty/nil input.
func toDataVolumes(specs []infrav1.VolumeSpec) []cloudservers.DataVolume {
	if len(specs) == 0 {
		return nil
	}
	out := make([]cloudservers.DataVolume, 0, len(specs))
	for _, v := range specs {
		out = append(out, cloudservers.DataVolume{
			VolumeType: v.Type,
			Size:       int(v.Size),
			Metadata:   volumeMetadata(v),
		})
	}
	return out
}

// SubmitInstanceDelete submits an async ECS delete job and returns its job ID
// WITHOUT waiting for completion — a synchronous wait (up to 5 min per
// instance) stalls a reconcile worker, and with MaxConcurrentReconciles=5 a
// KCP rollout or MachineDeployment scale-down would starve all workers for
// minutes. The caller persists the job ID and polls via GetDeleteJob.
//
// Returns jobID == "" when the instance is already gone (deleted out-of-band
// via console or quota cleanup): treated as successfully deleted rather than
// wedging the Machine finalizer on a delete that can never succeed.
func SubmitInstanceDelete(client *cloud.Client, instanceID string) (string, error) {
	if client == nil {
		return "", fmt.Errorf("OTC client not initialized")
	}

	if instanceID == "" {
		return "", nil
	}

	if _, err := cloudservers.Get(client.ComputeV1, instanceID).Extract(); err != nil {
		if IsNotFoundError(err) {
			return "", nil
		}
		return "", fmt.Errorf("failed to get instance %s before delete: %w", instanceID, err)
	}

	deleteOpts := cloudservers.DeleteOpts{
		Servers: []cloudservers.Server{{Id: instanceID}},
	}

	job, err := cloudservers.Delete(client.ComputeV1, deleteOpts).ExtractJobResponse()
	if err != nil {
		return "", fmt.Errorf("failed to submit instance delete job: %w", err)
	}
	return job.JobID, nil
}

// GetInstanceDetails returns current status and IP addresses for an existing instance.
func GetInstanceDetails(client *cloud.Client, instanceID string) (*InstanceDetails, error) {
	if client == nil {
		return nil, fmt.Errorf("OTC client not initialized")
	}

	server, err := cloudservers.Get(client.ComputeV1, instanceID).Extract()
	if err != nil {
		return nil, fmt.Errorf("failed to get instance %s: %w", instanceID, err)
	}

	internalIPs, primaryPortID := extractInternalAddrs(server.Addresses)
	return &InstanceDetails{
		ID:          server.ID,
		Status:      server.Status,
		InternalIPs: internalIPs,
		PortID:      primaryPortID,
	}, nil
}

// findInstanceByName returns the ID of an existing ECS instance matching the
// given name AND carrying this cluster's ownership server tag, or "" if none
// exists or the caller lacks permission to list. Machine names are only
// cluster-qualified, so the tag check keeps recovery from adopting a
// same-named machine of another cluster (same cluster name, different
// namespace) — instance creates always stamp the tag.
// Uses the Nova V2 server list endpoint since the OTC ECS V1 cloudservers
// package does not expose List. The Nova list requires a broader IAM action
// than our least-privilege policy grants; when denied we fall back to "no
// existing instance" rather than blocking creates — the trade-off is that
// orphan-instance recovery only works when the controller principal has
// Nova list permission.
func findInstanceByName(client *cloud.Client, name, ownedTag string) (string, error) {
	pages, err := servers.List(client.Compute, servers.ListOpts{Name: name}).AllPages()
	if err != nil {
		if _, forbidden := err.(golangsdk.ErrDefault403); forbidden {
			// Loud, not silent: with this permission missing, every
			// status-loss recovery degrades to a duplicate (billed) create.
			klog.ErrorS(err, "Nova server list forbidden; orphan-instance recovery is DISABLED"+
				" — a lost status can cause a duplicate ECS create. Grant ecs:servers:list to fix",
				"machine", name)
			return "", nil
		}
		return "", err
	}
	list, err := servers.ExtractServers(pages)
	if err != nil {
		return "", err
	}
	for _, s := range list {
		if s.Name != name {
			continue
		}
		owned, err := instanceOwnedByCluster(client, s.ID, ownedTag)
		if err != nil {
			return "", err
		}
		if owned {
			return s.ID, nil
		}
	}
	return "", nil
}

// instanceOwnedByCluster reports whether the ECS instance carries the given
// ownership server tag ("key=value" — OTC renders server tags as strings on
// the ECS v1 detail). A 404 (instance gone) reports (false, nil).
func instanceOwnedByCluster(client *cloud.Client, instanceID, ownedTag string) (bool, error) {
	srv, err := cloudservers.Get(client.ComputeV1, instanceID).Extract()
	if err != nil {
		if _, gone := err.(golangsdk.ErrDefault404); gone {
			return false, nil
		}
		return false, fmt.Errorf("failed to read instance %s tags: %w", instanceID, err)
	}
	return slices.Contains(srv.Tags, ownedTag), nil
}

// extractInternalAddrs returns all IPv4 addresses and the port ID of the first
// one (used as the primary NIC for EIP association).
func extractInternalAddrs(addresses map[string][]cloudservers.Address) ([]string, string) {
	var ips []string
	var primaryPortID string
	for _, list := range addresses {
		for _, a := range list {
			if a.Version != "" && a.Version != "4" {
				continue
			}
			if a.Addr == "" {
				continue
			}
			ips = append(ips, a.Addr)
			if primaryPortID == "" {
				primaryPortID = a.PortID
			}
		}
	}
	return ips, primaryPortID
}
