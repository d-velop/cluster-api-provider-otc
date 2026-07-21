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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

// ReconcileNATGateway ensures a cluster-scoped NAT egress path exists:
// dedicated EIP → NAT gateway → SNAT rule covering the worker subnet CIDR.
// Each step below persists status immediately, guarding against a STALE
// INFORMER CACHE between sequential reconciles of this object
// (controller-runtime never runs the same key concurrently): without an
// immediate persist, a later reconcile that hasn't yet observed the prior
// write could double-allocate one of the three resources.
func (s *Service) ReconcileNATGateway(ctx context.Context) error {
	otcCluster := s.scope.OTCCluster

	if otcCluster.Status.Network.VPCID == "" {
		return fmt.Errorf("VPC not yet reconciled")
	}
	if len(otcCluster.Status.Network.Subnets) == 0 || otcCluster.Status.Network.Subnets[0].ID == "" {
		return fmt.Errorf("subnet not yet reconciled")
	}

	// Short-circuit: once the provisioning-timeout Condition is set, every
	// subsequent reconcile would immediately re-trigger the same stuck check,
	// patch the Condition again, and cause a watch-event storm. Return the
	// sentinel without touching status so the reconciler exits cleanly.
	for _, c := range otcCluster.Status.Conditions {
		if c.Type == infrav1.ConditionNATGatewayReady && c.Reason == infrav1.ReasonProvisioningTimeout {
			return ErrNATGatewayTimedOut
		}
	}

	if otcCluster.Status.Network.NATGateway == nil {
		otcCluster.Status.Network.NATGateway = &infrav1.NATGatewayStatus{}
	}

	if err := s.reconcileNATEIP(ctx); err != nil {
		return err
	}
	if err := s.reconcileNATGatewaySubnetStep(ctx); err != nil {
		return err
	}
	if err := s.reconcileNATGatewayResource(ctx); err != nil {
		return err
	}
	return s.reconcileSNATRuleStep(ctx)
}

// reconcileNATEIP is step 1 of ReconcileNATGateway: allocate (or adopt) the
// dedicated NAT EIP. Reuses the FIP service.
func (s *Service) reconcileNATEIP(ctx context.Context) error {
	otcCluster := s.scope.OTCCluster
	natStatus := otcCluster.Status.Network.NATGateway
	if natStatus.EIP != nil && natStatus.EIP.ID != "" {
		return nil
	}

	name := ownedResourceName(s.scope, "nat")
	// CRITICAL: pre-flight recovery before allocate. Without this, a
	// stale read-cache between persist and the next reconcile causes
	// a fresh allocation each iteration — quickly burning through the
	// project's EIP quota.
	fip, err := FindEIPByName(s.scope.OTCClient, name)
	if err != nil {
		return fmt.Errorf("look up NAT EIP: %w", err)
	}
	if fip.ID == "" {
		fip, err = AllocateEIP(s.scope.OTCClient, name)
		if err != nil {
			return fmt.Errorf("allocate NAT EIP: %w", err)
		}
	}
	return s.persistNATEIPStatus(ctx, fip)
}

// reconcileNATGatewaySubnetStep is step 2 of ReconcileNATGateway: ensure the
// dedicated NAT gateway subnet exists. OTC enforces one NAT gateway per
// subnet (InternalNetworkID) and retains ghost state even after a
// PENDING_CREATE gateway is never cleaned up. Using a separate /28 subnet
// for the gateway avoids this ghost state on the worker subnet.
func (s *Service) reconcileNATGatewaySubnetStep(ctx context.Context) error {
	otcCluster := s.scope.OTCCluster
	natStatus := otcCluster.Status.Network.NATGateway
	if natStatus.GatewaySubnetID != "" {
		return nil
	}

	gwSubnet, err := ReconcileNATGatewaySubnet(s.scope, otcCluster.Status.Network.VPCID)
	if err != nil {
		return fmt.Errorf("reconcile NAT gateway subnet: %w", err)
	}
	return s.persistNATGatewaySubnetStatus(ctx, gwSubnet.ID)
}

// reconcileNATGatewayResource is step 3 of ReconcileNATGateway: ensure the
// NAT gateway itself exists, adopting an existing one before creating.
func (s *Service) reconcileNATGatewayResource(ctx context.Context) error {
	otcCluster := s.scope.OTCCluster
	natStatus := otcCluster.Status.Network.NATGateway
	if natStatus.ID != "" {
		return nil
	}

	name := fmt.Sprintf("%s-nat", s.scope.Cluster.Name)
	// Recovery: check for an existing gateway before creating.
	// - Anything found → adopt (ACTIVE, PENDING_CREATE, or ERROR — step 4
	//   classifies and either waits, times out, or fails-loud).
	// - Not found → create new, but only if we haven't already attempted
	//   creation for this cluster (CreationAttemptedAt set ⇒ the marker is
	//   in place: a previous reconcile already called CreateNATGateway, so
	//   any subsequent absence from the list is a transient OTC API issue.
	//   We requeue and let the find succeed once OTC's list catches up).
	gw, err := FindNATGatewayByName(s.scope.OTCClient, name, otcCluster.Status.Network.VPCID)
	if err != nil {
		return fmt.Errorf("look up NAT gateway: %w", err)
	}
	if gw.ID != "" {
		klog.InfoS("Found existing NAT gateway", "cluster", s.scope.Name(),
			"gatewayID", gw.ID, "status", gw.Status, "internalNetworkID", gw.InternalNetworkID)
	}
	if gw.ID == "" {
		if natStatus.CreationAttemptedAt != nil {
			return &RetryLaterError{After: 15 * time.Second, Msg: fmt.Sprintf(
				"NAT gateway %q not yet visible in list API after prior create attempt at %s",
				name, natStatus.CreationAttemptedAt.Format(time.RFC3339))}
		}
		// Pre-flight: OTC sometimes accepts a NAT-create request against
		// a subnet that hasn't fully provisioned yet. Confirm the dedicated
		// gateway subnet is ACTIVE before creating.
		subnetStatus, err := GetSubnetStatus(s.scope.OTCClient, otcCluster.Status.Network.VPCID, natStatus.GatewaySubnetID)
		if err != nil {
			return fmt.Errorf("look up NAT gateway subnet status: %w", err)
		}
		if subnetStatus != StatusActive {
			return &RetryLaterError{After: 15 * time.Second, Msg: fmt.Sprintf(
				"waiting for NAT gateway subnet %s (status=%q) before creating NAT gateway",
				natStatus.GatewaySubnetID, subnetStatus)}
		}
		// Mark *before* the create call so even if the call fails (or
		// succeeds and we crash before persisting the ID) we never call
		// CreateNATGateway again for this cluster. Mirrors Terraform's
		// "one Create per apply" property in the async reconciler model.
		if err := s.persistNATCreationAttemptStatus(ctx); err != nil {
			return err
		}
		klog.InfoS("Creating NAT gateway", "cluster", s.scope.Name(),
			"name", name, "vpcID", otcCluster.Status.Network.VPCID,
			"gatewaySubnetID", natStatus.GatewaySubnetID)
		gw, err = CreateNATGateway(s.scope.OTCClient, name, otcCluster.Status.Network.VPCID, natStatus.GatewaySubnetID)
		if err != nil {
			return fmt.Errorf("create NAT gateway: %w", err)
		}
		klog.InfoS("NAT gateway created", "cluster", s.scope.Name(),
			"gatewayID", gw.ID, "status", gw.Status, "internalNetworkID", gw.InternalNetworkID)
	}
	return s.persistNATGatewayIDStatus(ctx, gw.ID)
}

// reconcileSNATRuleStep is step 4 of ReconcileNATGateway: ensure the SNAT
// rule covering the worker subnet CIDR exists.
func (s *Service) reconcileSNATRuleStep(ctx context.Context) error {
	otcCluster := s.scope.OTCCluster
	natStatus := otcCluster.Status.Network.NATGateway
	if natStatus.SNATRuleID != "" {
		return nil
	}
	subnet := otcCluster.Status.Network.Subnets[0]

	// Ensure the provisioning timer is always running once we have a gateway
	// ID. Guards against a STALE INFORMER CACHE between sequential
	// reconciles of this object (controller-runtime never runs the same key
	// concurrently): a reconcile that adopted the gateway via
	// FindNATGatewayByName (rather than the one that called
	// CreateNATGateway) may have persisted the ID without setting
	// CreationAttemptedAt. Kick off the timer here so the 10-min timeout
	// can still fire.
	if natStatus.CreationAttemptedAt == nil {
		if err := s.persistNATCreationAttemptStatus(ctx); err != nil {
			return err
		}
	}

	// Recovery first.
	ruleID, err := FindSNATRule(s.scope.OTCClient, natStatus.ID, natStatus.EIP.ID)
	if err != nil {
		return fmt.Errorf("look up SNAT rule: %w", err)
	}
	if ruleID == "" {
		// Pre-flight: only attempt SNAT create when the gateway is ACTIVE.
		// Use Get (by ID) for status polling — matches terraform-provider-
		// opentelekomcloud's waitForNatGatewayActive which also polls via Get.
		gw, err := GetNATGateway(s.scope.OTCClient, natStatus.ID)
		if err != nil {
			return fmt.Errorf("look up NAT gateway state: %w", err)
		}
		if gw.Status != StatusActive {
			// ERROR is terminal. PENDING_CREATE older than the provisioning
			// timeout is also terminal. Either way: fail-loud Condition,
			// no requeue, no auto-recreate. Operator deletes the OTCCluster
			// to retry (mirrors Terraform's "destroy and re-apply" model).
			stuck := gw.Status == StatusError ||
				(natStatus.CreationAttemptedAt != nil &&
					time.Since(natStatus.CreationAttemptedAt.Time) > NATProvisioningTimeout)
			if stuck {
				return s.setNATGatewayTimeoutCondition(ctx, gw.Status)
			}
			klog.InfoS("NAT gateway not yet ACTIVE", "cluster", s.scope.Name(), "gatewayID", natStatus.ID, "status", gw.Status)
			return &RetryLaterError{After: 15 * time.Second, Msg: fmt.Sprintf(
				"NAT gateway %s is %s; waiting for ACTIVE", natStatus.ID, gw.Status)}
		}
		ruleID, err = CreateSNATRule(s.scope.OTCClient, natStatus.ID, natStatus.EIP.ID, subnet.CIDR)
		if err != nil {
			// OTC raced us: the gateway left ACTIVE between the pre-flight
			// check above and the create call, and the API rejected the rule
			// with NatGatewayIsNotActive in the response body.
			if isNATGatewayNotActiveAPIError(err) {
				return &RetryLaterError{After: 15 * time.Second, Msg: fmt.Sprintf(
					"NAT gateway %s not ACTIVE while creating SNAT rule; retrying", natStatus.ID)}
			}
			return fmt.Errorf("create SNAT rule: %w", err)
		}
	}
	return s.persistSNATRuleIDStatus(ctx, ruleID)
}

// setNATGatewayTimeoutCondition records that NAT provisioning has definitively
// failed (ERROR or stuck PENDING_CREATE past the timeout). No requeue, no
// error beyond the sentinel: the reconciler returns cleanly so it doesn't
// keep banging on the API. Recovery is operator-driven via `kubectl delete
// cluster`.
func (s *Service) setNATGatewayTimeoutCondition(ctx context.Context, gwStatus string) error {
	otcCluster := s.scope.OTCCluster
	infrav1.SetCondition(&otcCluster.Status.Conditions, otcCluster.Generation,
		infrav1.ConditionNATGatewayReady, metav1.ConditionFalse, infrav1.ReasonProvisioningTimeout,
		fmt.Sprintf("NAT gateway stuck in %q for >%s; delete OTCCluster to retry", gwStatus, NATProvisioningTimeout))
	if err := s.scope.PatchObject(ctx); err != nil {
		return fmt.Errorf("set NATGatewayReady=False condition: %w", err)
	}
	klog.InfoS("NAT gateway provisioning timed out — operator action required",
		"cluster", otcCluster.Name, "status", gwStatus, "timeout", NATProvisioningTimeout)
	if s.Recorder != nil {
		s.Recorder.Eventf(otcCluster, corev1.EventTypeWarning, "ProvisioningTimeout",
			"NAT gateway stuck in %q for >%s; delete OTCCluster to retry", gwStatus, NATProvisioningTimeout)
	}
	return ErrNATGatewayTimedOut
}

func (s *Service) persistNATEIPStatus(ctx context.Context, fip FloatingIP) error {
	otcCluster := s.scope.OTCCluster
	if otcCluster.Status.Network.NATGateway == nil {
		otcCluster.Status.Network.NATGateway = &infrav1.NATGatewayStatus{}
	}
	otcCluster.Status.Network.NATGateway.EIP = &infrav1.FloatingIPStatus{
		ID:      fip.ID,
		Address: fip.Address,
	}
	if err := s.scope.PatchObject(ctx); err != nil {
		return fmt.Errorf("persist NAT EIP to status: %w", err)
	}
	return nil
}

func (s *Service) persistNATGatewaySubnetStatus(ctx context.Context, subnetID string) error {
	s.scope.OTCCluster.Status.Network.NATGateway.GatewaySubnetID = subnetID
	if err := s.scope.PatchObject(ctx); err != nil {
		return fmt.Errorf("persist NAT gateway subnet ID to status: %w", err)
	}
	return nil
}

func (s *Service) persistNATGatewayIDStatus(ctx context.Context, id string) error {
	otcCluster := s.scope.OTCCluster
	otcCluster.Status.Network.NATGateway.ID = id
	// Ensure CreationAttemptedAt is always set when the ID is first persisted.
	// In the happy path it was set by persistNATCreationAttemptStatus before
	// Create was called. But a sequential reconcile may adopt the gateway via
	// FindNATGatewayByName (a stale informer cache hid the earlier attempt)
	// and reach here without the marker — backfill it so the 10-min
	// PENDING_CREATE timeout still works.
	if otcCluster.Status.Network.NATGateway.CreationAttemptedAt == nil {
		now := metav1.Now()
		otcCluster.Status.Network.NATGateway.CreationAttemptedAt = &now
	}
	if err := s.scope.PatchObject(ctx); err != nil {
		return fmt.Errorf("persist NAT gateway ID to status: %w", err)
	}
	return nil
}

func (s *Service) persistNATCreationAttemptStatus(ctx context.Context) error {
	now := metav1.Now()
	s.scope.OTCCluster.Status.Network.NATGateway.CreationAttemptedAt = &now
	if err := s.scope.PatchObject(ctx); err != nil {
		return fmt.Errorf("persist NAT creation-attempted marker: %w", err)
	}
	return nil
}

func (s *Service) persistSNATRuleIDStatus(ctx context.Context, id string) error {
	s.scope.OTCCluster.Status.Network.NATGateway.SNATRuleID = id
	if err := s.scope.PatchObject(ctx); err != nil {
		return fmt.Errorf("persist SNAT rule ID to status: %w", err)
	}
	return nil
}
