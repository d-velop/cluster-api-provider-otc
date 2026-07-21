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
	"context"
	"fmt"

	"k8s.io/client-go/tools/record"
	"k8s.io/klog/v2"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/services/networking"
)

// Service orchestrates machine-scoped compute resources that need multiple
// OTC API calls plus durable status persistence between them (control-plane
// ELB pool membership, per-machine FIPs, cluster EIP association). Extracted
// from the OTCMachine controller so this orchestration is unit-testable
// against a fake OTC server without a live envtest reconcile loop.
type Service struct {
	scope *scope.MachineScope
	// Recorder emits Kubernetes Events for user-visible state transitions.
	// May be nil; callers must nil-guard.
	Recorder record.EventRecorder
}

// NewService builds a Service bound to the given machine scope. recorder may
// be nil — every use site nil-guards before emitting an Event.
func NewService(machineScope *scope.MachineScope, recorder record.EventRecorder) *Service {
	return &Service{scope: machineScope, Recorder: recorder}
}

// EnsureControlPlaneLBMember registers the control-plane node as a member of
// the cluster's ELB backend pool (idempotent via Status.PoolMemberID).
func (s *Service) EnsureControlPlaneLBMember(ctx context.Context, details *InstanceDetails) error {
	otcMachine := s.scope.OTCMachine
	if otcMachine.Status.PoolMemberID != nil && *otcMachine.Status.PoolMemberID != "" {
		return nil
	}
	lb := s.scope.OTCCluster.Status.Network.ControlPlaneLoadBalancer
	if lb == nil || lb.PoolID == "" {
		// LB pool not ready yet; the cluster controller is still building it.
		return nil
	}
	if len(details.InternalIPs) == 0 || len(s.scope.OTCCluster.Status.Network.Subnets) == 0 {
		return nil
	}
	// Member subnet_cidr_id must be the neutron_subnet_id, not the VPC subnet id
	// (terraform-provider-opentelekomcloud lb_member_v3). AZ-correlate to the
	// subnet the node's NIC actually lives on (matches the create-path choice).
	memberAZ := ResolveAvailabilityZone(s.scope.Machine.Spec.FailureDomain, s.scope.OTCMachine.Spec.AvailabilityZone)
	memberSubnet := SelectSubnetForAZ(s.scope.OTCCluster.Status.Network.Subnets, memberAZ)
	_, neutronSubnetID, err := networking.GetSubnetNeutronIDs(
		s.scope.OTCClient, s.scope.OTCCluster.Status.Network.VPCID,
		memberSubnet.ID)
	if err != nil {
		return fmt.Errorf("resolve neutron subnet id for pool member: %w", err)
	}
	addr := details.InternalIPs[0]
	memberID, err := networking.FindLBPoolMember(s.scope.OTCClient, lb.Type, lb.PoolID, addr)
	if err != nil {
		return fmt.Errorf("look up existing pool member: %w", err)
	}
	if memberID == "" {
		memberID, err = networking.RegisterLBPoolMember(s.scope.OTCClient, lb.Type, lb.PoolID, addr, neutronSubnetID)
		if err != nil {
			return fmt.Errorf("register control-plane pool member: %w", err)
		}
	}
	otcMachine.Status.PoolMemberID = &memberID
	if err := s.scope.PatchObject(ctx); err != nil {
		return fmt.Errorf("persist pool member ID: %w", err)
	}
	klog.InfoS("Registered control-plane node as ELB pool member", "machine", s.scope.Name(), "member", memberID)
	return nil
}

// RemoveControlPlaneLBMember deregisters this machine's control-plane pool
// member and clears Status.PoolMemberID (persisted immediately, so the
// delete-job polling passes that follow don't repeat the call). No-op when no
// member is recorded. Drain-before-delete: the machine controller calls this
// BEFORE deleting the instance so the ELB never routes to a dead backend.
// Mirrors EnsureControlPlaneLBMember — registration and deregistration own
// the type dispatch in the same place (the networking member dispatchers).
func (s *Service) RemoveControlPlaneLBMember(ctx context.Context) error {
	otcMachine := s.scope.OTCMachine
	if otcMachine.Status.PoolMemberID == nil || *otcMachine.Status.PoolMemberID == "" {
		return nil
	}
	lb := s.scope.OTCCluster.Status.Network.ControlPlaneLoadBalancer
	if lb == nil || lb.PoolID == "" {
		// LB already torn down (or never fully built) — nothing to deregister;
		// still clear the stale member reference below.
		klog.InfoS("Skipping ELB pool member deregister: LB pool status unavailable",
			"machine", s.scope.Name(), "member", *otcMachine.Status.PoolMemberID)
	} else if err := networking.DeregisterLBPoolMember(
		s.scope.OTCClient, lb.Type, lb.PoolID, *otcMachine.Status.PoolMemberID); err != nil {
		return fmt.Errorf("failed to deregister pool member: %w", err)
	}
	otcMachine.Status.PoolMemberID = nil
	if err := s.scope.PatchObject(ctx); err != nil {
		return fmt.Errorf("failed to persist pool member deregistration: %w", err)
	}
	return nil
}

// EnsureMachineFIP allocates (or recovers) a per-machine Elastic IP and
// associates it with the given port. Dev/test only — workers in production
// egress through the cluster-scoped NAT gateway, not their own EIPs.
//
// Persists status.FloatingIP immediately after allocation so a watch-triggered
// re-reconcile cannot allocate a duplicate (same pattern as ReconcileControlPlaneFIP).
func (s *Service) EnsureMachineFIP(ctx context.Context, portID string) (infrav1.FloatingIPStatus, error) {
	otcMachine := s.scope.OTCMachine

	// Already known.
	if otcMachine.Status.FloatingIP != nil && otcMachine.Status.FloatingIP.ID != "" {
		if err := networking.AssociateEIP(s.scope.OTCClient, otcMachine.Status.FloatingIP.ID, portID); err != nil {
			return infrav1.FloatingIPStatus{}, err
		}
		return *otcMachine.Status.FloatingIP, nil
	}

	name := fmt.Sprintf("%s-fip", s.scope.Name())

	// Recovery before allocation — a fresh lookup avoids the stale-read-cache
	// race where a re-reconcile allocates a duplicate EIP.
	fip, err := networking.FindEIPByName(s.scope.OTCClient, name)
	if err != nil {
		return infrav1.FloatingIPStatus{}, fmt.Errorf("look up machine FIP: %w", err)
	}
	if fip.ID == "" {
		fip, err = networking.AllocateEIP(s.scope.OTCClient, name)
		if err != nil {
			return infrav1.FloatingIPStatus{}, fmt.Errorf("allocate machine FIP: %w", err)
		}
	}

	// Persist status before associating, so a crash mid-flow leaves a recoverable trail.
	otcMachine.Status.FloatingIP = &infrav1.FloatingIPStatus{ID: fip.ID, Address: fip.Address}
	if err := s.scope.PatchObject(ctx); err != nil {
		return infrav1.FloatingIPStatus{}, fmt.Errorf("persist machine FIP to status: %w", err)
	}

	if err := networking.AssociateEIP(s.scope.OTCClient, fip.ID, portID); err != nil {
		return infrav1.FloatingIPStatus{}, fmt.Errorf("associate machine FIP: %w", err)
	}
	return *otcMachine.Status.FloatingIP, nil
}

// EnsureClusterEIPOnNode associates the cluster-scoped control-plane EIP
// (OTCCluster.Status.Network.ControlPlaneFIP) to this node's primary port and
// records it in Status.Addresses, persisting immediately. Returns (true, nil)
// once bound (already bound, or freshly associated here); returns (false,
// nil) when the EIP is currently held by another node — e.g. the outgoing
// control-plane machine during a KCP rolling update still owns it. Callers
// decide how to react to a false/nil result (retry, skip, etc.) — this is
// the associate-and-record core shared by the Status.Ready fast-path and the
// legacy EIP-on-node ACTIVE-branch; their differing skip/dedup conditions
// stay in the controller.
func (s *Service) EnsureClusterEIPOnNode(ctx context.Context, details *InstanceDetails) (bool, error) {
	otcMachine := s.scope.OTCMachine
	clusterEIP := s.scope.OTCCluster.Status.Network.ControlPlaneFIP
	bound, _, err := networking.AssociateEIPIfFree(s.scope.OTCClient, clusterEIP.ID, details.PortID)
	if err != nil {
		return false, fmt.Errorf("failed to associate control plane EIP: %w", err)
	}
	if bound {
		otcMachine.Status.Addresses = append(otcMachine.Status.Addresses, infrav1.MachineAddress{
			Type:    infrav1.MachineAddressExternalIP,
			Address: clusterEIP.Address,
		})
		if err := s.scope.PatchObject(ctx); err != nil {
			return false, fmt.Errorf("failed to patch status after EIP association: %w", err)
		}
	}
	return bound, nil
}
