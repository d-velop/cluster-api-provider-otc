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

package networking

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/klog/v2"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/metrics"
)

// recordOrphan makes a deliberate teardown leak operable: bumps the
// otc_orphaned_resources_total counter and emits a Warning event on the
// owning CAPI Cluster (falling back to the OTCCluster if the scope has none)
// so the leak outlives the log line of an object deleted moments later.
// Callers keep their site-specific klog.ErrorS line. resource is the stable
// metric label; id goes into the event only.
func (s *Service) recordOrphan(resource, id string) {
	metrics.RecordOrphanedResource(resource)
	if s.Recorder == nil {
		return
	}
	if s.scope.Cluster != nil {
		s.Recorder.Eventf(s.scope.Cluster, corev1.EventTypeWarning, "OrphanedResource",
			"cluster teardown leaked OTC %s %s — delete it manually in OTC", resource, id)
		return
	}
	s.Recorder.Eventf(s.scope.OTCCluster, corev1.EventTypeWarning, "OrphanedResource",
		"cluster teardown leaked OTC %s %s — delete it manually in OTC", resource, id)
}

// DeleteNetwork tears down every cloud-networking resource owned by this
// cluster, in the dependency order OTC enforces: security groups -> NAT
// egress (SNAT rule, gateway, dedicated EIP, gateway subnet) -> control-plane
// LB (children, then the LB itself) -> subnets -> control-plane EIP -> VPC.
// Most steps are best-effort (leak an orphan with a log line, a Warning event
// on the owning Cluster, and an otc_orphaned_resources_total increment — see
// recordOrphan) rather than blocking the caller's finalizer forever, to
// survive OTC platform bugs like NAT gateways stuck in PENDING_CREATE; the LB
// delete and non-NAT subnet deletes are the fatal exceptions. Extracted from
// the OTCCluster controller's reconcileDelete so this orchestration is
// unit-testable against a fake OTC server without a live envtest reconcile
// loop.
func (s *Service) DeleteNetwork(ctx context.Context) error {
	otcCluster := s.scope.OTCCluster

	// Resources the operator brought by ID in the spec are user-managed:
	// never delete them, whatever ended up in status.
	userProvidedIDs := map[string]bool{}
	for _, sg := range otcCluster.Spec.Network.SecurityGroups {
		if sg.ID != "" {
			userProvidedIDs[sg.ID] = true
		}
	}
	for _, sn := range otcCluster.Spec.Network.Subnets {
		if sn.ID != "" {
			userProvidedIDs[sn.ID] = true
		}
	}

	if err := s.deleteSecurityGroups(otcCluster, userProvidedIDs); err != nil {
		return err
	}

	if err := s.natTeardown(otcCluster); err != nil {
		return err
	}

	if err := s.lbTeardown(otcCluster); err != nil {
		return err
	}

	if err := s.deleteSubnets(otcCluster, userProvidedIDs); err != nil {
		return err
	}

	// Release control plane EIP. Machines are gone by now (CAPI core deletes
	// Machines before InfraCluster), so the EIP is unbound and Release succeeds.
	if cpFIP := otcCluster.Status.Network.ControlPlaneFIP; cpFIP != nil && cpFIP.ID != "" {
		if err := ReleaseEIP(s.scope.OTCClient, cpFIP.ID); err != nil {
			klog.ErrorS(err, "Failed to release control plane EIP, continuing", "eip", cpFIP.ID)
			s.recordOrphan("eip", cpFIP.ID)
		}
	}

	// Delete VPC (guarded: DeleteVPC only removes VPCs tagged as owned by this
	// cluster; user-provided or untagged VPCs are left in place). Best-effort:
	// if subnets/SGs are leaked above, VPC delete will fail too. Log and
	// continue so the cluster CR can be removed — the orphan VPC is the
	// operator's problem at that point.
	if otcCluster.Status.Network.VPCID != "" && otcCluster.Spec.Network.VPC.ID == "" {
		if err := DeleteVPC(s.scope, otcCluster.Status.Network.VPCID); err != nil {
			klog.ErrorS(err, "Failed to delete VPC, continuing — orphan in OTC", "vpc", otcCluster.Status.Network.VPCID)
			s.recordOrphan("vpc", otcCluster.Status.Network.VPCID)
		}
	}

	return nil
}

// deleteSecurityGroups deletes security groups first (before subnets and
// VPC). Fatal on error: unlike NAT/LB/subnet teardown, a stuck security group
// is not a known OTC platform bug, so we don't special-case a leak here.
func (s *Service) deleteSecurityGroups(otcCluster *infrav1.OTCCluster, userProvidedIDs map[string]bool) error {
	for _, sg := range otcCluster.Status.Network.SecurityGroups {
		if sg.ID == "" {
			continue
		}
		if userProvidedIDs[sg.ID] {
			klog.InfoS("Skipping user-provided security group", "securityGroup", sg.ID)
			continue
		}
		if err := DeleteSecurityGroup(s.scope, sg.ID); err != nil {
			return fmt.Errorf("failed to delete security group %s: %w", sg.ID, err)
		}
	}
	return nil
}

// natTeardown tears down NAT egress BEFORE subnets — the NAT gateway holds a
// reference to the subnet (internal_network_id), so subnet delete fails
// with VPC.0217 ("subnet still used by Natgateway") if we go subnet-first.
//
// Failures here are logged-and-continued rather than fatal, because OTC
// occasionally leaves NAT gateways stuck in PENDING_CREATE that won't
// accept delete requests (platform bug). Letting the finalizer block
// forever in that case would also leak the VPC/subnets/SGs/EIPs we *can*
// free. The orphan gateway (and its bound EIP) is then the operator's
// problem via OTC support, but the rest of the cluster is reclaimed.
func (s *Service) natTeardown(otcCluster *infrav1.OTCCluster) error {
	natStatus := otcCluster.Status.Network.NATGateway
	if natStatus == nil {
		return nil
	}

	if natStatus.SNATRuleID != "" {
		if err := DeleteSNATRule(s.scope.OTCClient, natStatus.SNATRuleID); err != nil {
			klog.ErrorS(err, "Failed to delete SNAT rule, continuing", "snatRule", natStatus.SNATRuleID)
			s.recordOrphan("snat-rule", natStatus.SNATRuleID)
		}
	}
	if natStatus.ID != "" {
		if err := DeleteNATGateway(s.scope.OTCClient, natStatus.ID); err != nil {
			// RuleHasNotBeenDeleted means OTC is still (asynchronously)
			// removing the SNAT rule deleted above — retry via requeue
			// rather than leaking a BILLABLE gateway plus, in cascade, its
			// subnet and the VPC (observed live 2026-07-06). All preceding
			// steps are 404-tolerant, so re-running is safe.
			if IsNATGatewayRuleNotDeletedError(err) {
				klog.InfoS("NAT gateway delete pending SNAT rule cleanup; retrying", "natGateway", natStatus.ID)
				return &RetryLaterError{After: 10 * time.Second, Msg: "NAT gateway delete pending SNAT rule cleanup; retrying"}
			}
			klog.ErrorS(err, "Failed to delete NAT gateway, continuing — orphan in OTC", "natGateway", natStatus.ID)
			s.recordOrphan("nat-gateway", natStatus.ID)
		}
	}
	if natStatus.EIP != nil && natStatus.EIP.ID != "" {
		if err := ReleaseEIP(s.scope.OTCClient, natStatus.EIP.ID); err != nil {
			klog.ErrorS(err, "Failed to release NAT EIP, continuing — likely pinned by stuck gateway", "eip", natStatus.EIP.ID)
			s.recordOrphan("eip", natStatus.EIP.ID)
		}
	}
	// Delete the dedicated NAT gateway subnet after the gateway itself.
	if natStatus.GatewaySubnetID != "" {
		if err := DeleteNATGatewaySubnet(s.scope, otcCluster.Status.Network.VPCID, natStatus.GatewaySubnetID); err != nil {
			// VPC.0210: the deleted gateway's routes are still being
			// cleaned up — transient, retry (leaking here also cascades
			// into leaking the VPC).
			if IsSubnetUsedByRoutesError(err) {
				klog.InfoS("NAT gateway subnet delete pending route cleanup; retrying", "subnet", natStatus.GatewaySubnetID)
				return &RetryLaterError{After: 10 * time.Second, Msg: "NAT gateway subnet delete pending route cleanup; retrying"}
			}
			klog.ErrorS(err, "Failed to delete NAT gateway subnet, continuing — orphan in OTC",
				"subnet", natStatus.GatewaySubnetID)
			s.recordOrphan("subnet", natStatus.GatewaySubnetID)
		}
	}
	return nil
}

// lbTeardown tears down the control-plane load balancer (shared or dedicated
// backend, selected once via backendForType on status Type) — its VIP holds
// ports in the control-plane subnet, so the subnet delete below 409s ("subnet
// still used by LB") until the LB is gone. Children are 404-tolerant and
// best-effort like natTeardown.
func (s *Service) lbTeardown(otcCluster *infrav1.OTCCluster) error {
	lb := otcCluster.Status.Network.ControlPlaneLoadBalancer
	if lb == nil || lb.ID == "" {
		return nil
	}
	backend := backendForType(s.scope.OTCClient, lb.Type)
	for _, child := range []struct {
		what string
		id   string
		del  func(id string) error
	}{
		{"lb-health-monitor", lb.MonitorID, backend.deleteMonitor},
		{"lb-pool", lb.PoolID, backend.deletePool},
		{"lb-listener", lb.ListenerID, backend.deleteListener},
	} {
		if err := child.del(child.id); err != nil {
			klog.ErrorS(err, "Failed to delete LB child, continuing — orphan in OTC",
				"kind", child.what, "id", child.id, "lbType", lb.Type)
			s.recordOrphan(child.what, child.id)
		}
	}
	// Unlike the children above (and the NAT block, which tolerates OTC's
	// PENDING_CREATE platform bug), the LB delete is NOT best-effort: a
	// leaked LB also pins the control-plane EIP released below, leaking
	// both. Return the error so the finalizer retries the whole teardown —
	// the children are 404-tolerant, so re-running is safe — until the LB
	// is actually gone. Mirrors the fatal subnet-delete semantics below.
	if err := backend.deleteLoadBalancer(lb.ID); err != nil {
		return fmt.Errorf("failed to delete control-plane load balancer %s: %w", lb.ID, err)
	}
	return nil
}

// deleteSubnets deletes subnets after NAT and LB teardown.
func (s *Service) deleteSubnets(otcCluster *infrav1.OTCCluster, userProvidedIDs map[string]bool) error {
	for _, subnet := range otcCluster.Status.Network.Subnets {
		if subnet.ID == "" {
			continue
		}
		if userProvidedIDs[subnet.ID] {
			klog.InfoS("Skipping user-provided subnet", "subnet", subnet.ID)
			continue
		}
		err := DeleteSubnet(s.scope, otcCluster.Status.Network.VPCID, subnet.ID)
		if err == nil {
			continue
		}
		// Tolerate VPC.0217: an untracked NAT gateway (e.g. orphan from a
		// previous controller revision before SkipNATGateway existed) still
		// references this subnet. Better to log+leak the subnet than to
		// permanently block the cluster finalizer.
		if IsSubnetInUseByNATError(err) {
			klog.ErrorS(err, "Subnet still used by NAT gateway, continuing — orphan in OTC", "subnet", subnet.ID)
			s.recordOrphan("subnet", subnet.ID)
			continue
		}
		return fmt.Errorf("failed to delete subnet %s: %w", subnet.ID, err)
	}
	return nil
}
