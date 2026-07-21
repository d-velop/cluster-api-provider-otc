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
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
)

// lbCreateParams carries the union of fields either LB backend's create needs.
// A given backend reads only the subset it cares about (see
// dedicatedV3Backend.create / sharedV2Backend.create) — passing the full set
// unconditionally keeps the machine below backend-agnostic.
type lbCreateParams struct {
	Name              string
	VPCID             string
	NeutronSubnetID   string
	NeutronNetworkID  string
	EIPID             string
	AvailabilityZones []string
}

// lbBackend abstracts the two control-plane LB products (shared Neutron
// LBaaS v2 vs. dedicated ELB v3) behind one shape so ReconcileControlPlaneLB
// can drive a single state machine. Implementations
// (sharedV2Backend/dedicatedV3Backend) are thin adapters onto the existing
// per-backend primitives in loadbalancer.go / loadbalancer_shared.go — no
// primitive changes.
type lbBackend interface {
	// lbType identifies the backend for LoadBalancerStatus.Type persistence.
	// Returns one of the infrav1.LoadBalancerType{Shared,Dedicated} constants.
	lbType() infrav1.LoadBalancerType
	find(name string) (LoadBalancer, error)
	create(p lbCreateParams) (LoadBalancer, error)
	get(id string) (LoadBalancer, error)
	// bindEIP returns bound=false when the EIP is not yet free (caller retries).
	// mutated reports whether this call actually changed the EIP's binding —
	// the caller skips the post-mutation settle-poll when it didn't (already
	// correctly bound). Dedicated: no-op true/false — the EIP is bound at
	// create via lbCreateParams.EIPID, so there is never anything to mutate
	// here.
	bindEIP(eipID, vipPortID string) (bound, mutated bool, err error)
	// settleAfterMutation reports whether the backend serializes every child
	// mutation through a transient PENDING_UPDATE state, so the machine must
	// re-poll ACTIVE after each one (shared v2); dedicated v3 does not.
	settleAfterMutation() bool
	findListener(lbID string) (string, error)
	createListener(lbID, name string) (string, error)
	findPool(lbID string) (string, error)
	createPool(listenerID, name string) (string, error)
	findMonitor(poolID string) (string, error)
	createMonitor(poolID string) (string, error)
	// Pool-member and delete primitives: consumed by the exported
	// per-type dispatchers (loadbalancer_member.go) and lbTeardown, so the
	// shared-vs-dedicated dispatch happens exactly once (backendForType).
	findMember(poolID, address string) (string, error)
	registerMember(poolID, address, neutronSubnetID string) (string, error)
	deregisterMember(poolID, memberID string) error
	deleteMonitor(id string) error
	deletePool(id string) error
	deleteListener(id string) error
	deleteLoadBalancer(id string) error
}

// backendForType returns the lbBackend matching an
// infrav1.LoadBalancerType{Shared,Dedicated} value. Empty (legacy status)
// defaults to shared, matching ReconcileControlPlaneLB's spec default. This is
// the single place the type string is dispatched on.
func backendForType(client *cloud.Client, lbType infrav1.LoadBalancerType) lbBackend {
	if lbType == infrav1.LoadBalancerTypeDedicated {
		return dedicatedV3Backend{client: client}
	}
	return sharedV2Backend{client: client}
}

// ReconcileControlPlaneLB drives the single control-plane LB state machine,
// backed by the shared (Neutron LBaaS v2) or dedicated (ELB v3) backend
// chosen by Spec.ControlPlaneLoadBalancer.Type. Empty type defaults to shared
// (the decided control-plane LB kind on eu-de). No-op unless
// Spec.ControlPlaneLoadBalancer.Enabled.
func (s *Service) ReconcileControlPlaneLB(ctx context.Context) error {
	otcCluster := s.scope.OTCCluster
	if otcCluster.Spec.ControlPlaneLoadBalancer == nil || !otcCluster.Spec.ControlPlaneLoadBalancer.Enabled {
		return nil
	}

	// Short-circuit: once the provisioning-timeout Condition is set, every
	// subsequent reconcile would otherwise re-poll OTC through the full LB
	// state machine, re-detect the same stuck state, and re-emit the Warning
	// event — on every externally-triggered reconcile, not just periodic
	// ones. Mirrors ReconcileNATGateway's short-circuit.
	for _, c := range otcCluster.Status.Conditions {
		if c.Type == infrav1.ConditionControlPlaneLoadBalancerReady && c.Reason == infrav1.ReasonProvisioningTimeout {
			return ErrLoadBalancerTimedOut
		}
	}

	return s.reconcileControlPlaneLB(ctx,
		backendForType(s.scope.OTCClient, otcCluster.Spec.ControlPlaneLoadBalancer.Type))
}

// reconcileControlPlaneLB is the one state machine for both LB backends:
// LB ensure -> wait ACTIVE -> bind EIP (+ settle if the backend requires it)
// -> listener -> pool -> monitor (each found-or-created, persisted, and
// settled if the backend requires it). Caller (ReconcileControlPlaneLB)
// already checked Spec.ControlPlaneLoadBalancer.Enabled.
func (s *Service) reconcileControlPlaneLB(ctx context.Context, backend lbBackend) error {
	otcCluster := s.scope.OTCCluster
	if otcCluster.Status.Network.ControlPlaneFIP == nil || otcCluster.Status.Network.ControlPlaneFIP.ID == "" {
		return &RetryLaterError{After: 10 * time.Second, Msg: "control-plane EIP not yet reconciled"}
	}
	if len(otcCluster.Status.Network.Subnets) == 0 {
		return &RetryLaterError{After: 10 * time.Second, Msg: "control-plane subnet not yet reconciled"}
	}
	if otcCluster.Status.Network.ControlPlaneLoadBalancer == nil {
		otcCluster.Status.Network.ControlPlaneLoadBalancer = &infrav1.LoadBalancerStatus{}
	}
	lbStatus := otcCluster.Status.Network.ControlPlaneLoadBalancer
	name := ownedResourceName(s.scope, "cp")

	// 1. Load balancer (single-shot: persist ID before children).
	if lbStatus.ID == "" {
		// Recovery: adopt an existing LB created in a prior reconcile.
		existing, err := backend.find(name)
		if err != nil {
			return fmt.Errorf("find control-plane LB: %w", err)
		}
		if existing.ID == "" {
			// Resolve the subnet's neutron ids (NOT the VPC subnet id) — mirrors
			// terraform-provider-opentelekomcloud and the NAT gateway's
			// neutron-id handling. Dedicated additionally needs the network id
			// and AZs; sharedV2Backend.create ignores those fields.
			neutronNetworkID, neutronSubnetID, err := GetSubnetNeutronIDs(
				s.scope.OTCClient, otcCluster.Status.Network.VPCID, otcCluster.Status.Network.Subnets[0].ID)
			if err != nil {
				return fmt.Errorf("resolve neutron ids for control-plane subnet: %w", err)
			}
			created, err := backend.create(lbCreateParams{
				Name:              name,
				VPCID:             otcCluster.Status.Network.VPCID,
				NeutronSubnetID:   neutronSubnetID,
				NeutronNetworkID:  neutronNetworkID,
				EIPID:             otcCluster.Status.Network.ControlPlaneFIP.ID,
				AvailabilityZones: controlPlaneLBAvailabilityZones(otcCluster),
			})
			if err != nil {
				return fmt.Errorf("create control-plane LB: %w", err)
			}
			existing = created
		}
		// scope.PatchObject uses patch.Helper, which decodes the server response
		// back into the SAME Status.Network.ControlPlaneLoadBalancer pointer,
		// so no re-read of lbStatus is needed after this or any later persist
		// below.
		if err := s.persistLoadBalancerCreated(ctx, backend.lbType(), existing); err != nil {
			return err
		}
	}

	// 2. Wait for the LB to become ACTIVE before mutating it further.
	lb, err := backend.get(lbStatus.ID)
	if err != nil {
		return fmt.Errorf("get control-plane LB: %w", err)
	}
	if lb.ProvisioningStatus != StatusActive {
		klog.InfoS("Control-plane LB still provisioning", "cluster", s.scope.Name(), "status", lb.ProvisioningStatus)
		return s.lbProvisioningError(ctx, lb.ProvisioningStatus)
	}
	// Shared quirk: v2's create response can lag the VIP port; backfill once
	// the LB is ACTIVE if a prior attempt didn't already capture it.
	if lbStatus.VIPPortID == "" {
		lbStatus.VIPPortID = lb.VIPPortID
	}

	// 3. Bind the control-plane EIP to the LB VIP. Dedicated already bound it
	// at create time (bindEIP is a no-op returning true); shared binds it here
	// because v2 has no inline publicip field. Runs unconditionally on every
	// reconcile (idempotent), mirroring the pre-collapse per-backend methods.
	// Settle only when this call actually mutated the binding — on a steady-
	// state Ready cluster the EIP is already correctly bound, and settling
	// anyway would cost an extra LB status GET every single reconcile, forever.
	bound, mutated, err := backend.bindEIP(otcCluster.Status.Network.ControlPlaneFIP.ID, lbStatus.VIPPortID)
	if err != nil {
		return fmt.Errorf("bind control-plane EIP to LB VIP: %w", err)
	}
	if !bound {
		klog.InfoS("Control-plane EIP not yet free to bind to LB VIP; requeuing", "cluster", s.scope.Name())
		return &RetryLaterError{After: 15 * time.Second, Msg: "control-plane EIP not yet free to bind to LB VIP"}
	}
	if mutated && backend.settleAfterMutation() {
		if err := s.settleLB(ctx, backend, lbStatus.ID); err != nil {
			return err
		}
	}

	// 4. Listener (adopt existing on retry).
	if err := s.ensureChild(ctx, backend, lbStatus.ID, &lbStatus.ListenerID, backend.settleAfterMutation(), "listener",
		func() (string, error) { return backend.findListener(lbStatus.ID) },
		func() (string, error) { return backend.createListener(lbStatus.ID, name) },
	); err != nil {
		return err
	}

	// 5. Pool (adopt existing on retry).
	if err := s.ensureChild(ctx, backend, lbStatus.ID, &lbStatus.PoolID, backend.settleAfterMutation(), "pool",
		func() (string, error) { return backend.findPool(lbStatus.ID) },
		func() (string, error) { return backend.createPool(lbStatus.ListenerID, name) },
	); err != nil {
		return err
	}

	// 6. Health monitor (adopt existing on retry). Last child: no settle-wait
	// regardless of backend — nothing further mutates the LB this reconcile.
	if err := s.ensureChild(ctx, backend, lbStatus.ID, &lbStatus.MonitorID, false, "monitor",
		func() (string, error) { return backend.findMonitor(lbStatus.PoolID) },
		func() (string, error) { return backend.createMonitor(lbStatus.PoolID) },
	); err != nil {
		return err
	}
	return nil
}

// ensureChild finds-or-creates one LB child (listener/pool/monitor) into
// *idPtr, persists it immediately, and — when settle is true — re-polls the
// LB for ACTIVE before returning (shared v2 serializes every mutation through
// PENDING_UPDATE). Already-set children (*idPtr != "") are a no-op: adopt-on-
// retry only runs find-before-create for a child that hasn't been persisted
// yet, so a crash between create and persist does not double-create (and, for
// v2, does not trip "already has a listener with protocol_port 6443").
func (s *Service) ensureChild(
	ctx context.Context, backend lbBackend, lbID string, idPtr *string, settle bool, what string,
	find func() (string, error), create func() (string, error),
) error {
	if *idPtr != "" {
		return nil
	}
	id, err := find()
	if err != nil {
		return fmt.Errorf("find %s: %w", what, err)
	}
	if id == "" {
		id, err = create()
		if err != nil {
			return fmt.Errorf("create %s: %w", what, err)
		}
	}
	*idPtr = id
	if err := s.scope.PatchObject(ctx); err != nil {
		return fmt.Errorf("persist control-plane LB %s ID to status: %w", what, err)
	}
	if settle {
		return s.settleLB(ctx, backend, lbID)
	}
	return nil
}

// settleLB polls the LB. Returns nil once ACTIVE (caller proceeds). Otherwise
// returns either a 15s RetryLaterError while still provisioning, or the
// fail-loud ErrLoadBalancerTimedOut sentinel once LBProvisioningTimeout has
// elapsed (Condition already set by lbProvisioningError). Only backends with
// settleAfterMutation()==true (shared v2) call this after a mutation.
func (s *Service) settleLB(ctx context.Context, backend lbBackend, lbID string) error {
	lb, err := backend.get(lbID)
	if err != nil {
		return fmt.Errorf("poll control-plane LB provisioning: %w", err)
	}
	if lb.ProvisioningStatus == StatusActive {
		return nil
	}
	return s.lbProvisioningError(ctx, lb.ProvisioningStatus)
}

// lbProvisioningError decides what to do when the control-plane LB is not yet
// ACTIVE: a 15s RetryLaterError while still within LBProvisioningTimeout, or a
// fail-loud Condition + ErrLoadBalancerTimedOut once stuck. Shared by both LB
// backends.
func (s *Service) lbProvisioningError(ctx context.Context, provStatus string) error {
	otcCluster := s.scope.OTCCluster
	var attemptedAt *metav1.Time
	if lb := otcCluster.Status.Network.ControlPlaneLoadBalancer; lb != nil {
		attemptedAt = lb.CreationAttemptedAt
	}
	if LoadBalancerProvisioningStuck(provStatus, attemptedAt, LBProvisioningTimeout, time.Now()) {
		return s.setLoadBalancerTimeoutCondition(ctx, provStatus)
	}
	return &RetryLaterError{
		After: 15 * time.Second,
		Msg:   fmt.Sprintf("control-plane load balancer provisioning (status=%s)", provStatus),
	}
}

// setLoadBalancerTimeoutCondition records that LB provisioning has
// definitively failed. Returns ErrLoadBalancerTimedOut (or the patch error).
// Recovery is operator-driven via `kubectl delete cluster`. Mirrors
// setNATGatewayTimeoutCondition.
func (s *Service) setLoadBalancerTimeoutCondition(ctx context.Context, provStatus string) error {
	otcCluster := s.scope.OTCCluster
	infrav1.SetCondition(&otcCluster.Status.Conditions, otcCluster.Generation,
		infrav1.ConditionControlPlaneLoadBalancerReady, metav1.ConditionFalse, infrav1.ReasonProvisioningTimeout,
		fmt.Sprintf("control-plane LB stuck in %q for >%s; delete OTCCluster to retry", provStatus, LBProvisioningTimeout))
	if err := s.scope.PatchObject(ctx); err != nil {
		return fmt.Errorf("set ControlPlaneLoadBalancerReady=False condition: %w", err)
	}
	klog.InfoS("Control-plane LB provisioning timed out — operator action required",
		"cluster", otcCluster.Name, "status", provStatus, "timeout", LBProvisioningTimeout)
	if s.Recorder != nil {
		s.Recorder.Eventf(otcCluster, corev1.EventTypeWarning, "ProvisioningTimeout",
			"control-plane LB stuck in %q for >%s; delete OTCCluster to retry", provStatus, LBProvisioningTimeout)
	}
	return ErrLoadBalancerTimedOut
}

// persistLoadBalancerCreated writes the freshly created/adopted LB's identity
// to status and persists immediately, before any child (listener/pool/monitor)
// step — mirrors the NAT gateway service's single-shot persist-before-children
// pattern. Starts the LBProvisioningTimeout clock via CreationAttemptedAt.
func (s *Service) persistLoadBalancerCreated(
	ctx context.Context, lbType infrav1.LoadBalancerType, lb LoadBalancer,
) error {
	lbStatus := s.scope.OTCCluster.Status.Network.ControlPlaneLoadBalancer
	lbStatus.ID = lb.ID
	lbStatus.Type = lbType
	lbStatus.VIPAddress = lb.VIPAddress
	lbStatus.VIPPortID = lb.VIPPortID
	now := metav1.Now()
	lbStatus.CreationAttemptedAt = &now
	if err := s.scope.PatchObject(ctx); err != nil {
		return fmt.Errorf("persist control-plane LB identity to status: %w", err)
	}
	return nil
}

// LoadBalancerProvisioningStuck reports whether a not-yet-ACTIVE LB should be
// treated as a definitive failure: OTC reports ERROR, or it has sat in a
// non-ACTIVE state longer than timeout since create was first attempted. Pure
// (now injected) so it is unit-testable without a live LB.
func LoadBalancerProvisioningStuck(
	provStatus string, attemptedAt *metav1.Time, timeout time.Duration, now time.Time,
) bool {
	if provStatus == StatusError {
		return true
	}
	return attemptedAt != nil && now.Sub(attemptedAt.Time) > timeout
}

// controlPlaneLBAvailabilityZones picks the AZ list for the control-plane LB.
// Spec.ControlPlaneLoadBalancer.AvailabilityZones wins when set; otherwise the
// AZ is derived from Spec.Region as "<region>-01" (e.g. "eu-de" -> "eu-de-01"),
// falling back to "eu-de-01" when no region is configured.
func controlPlaneLBAvailabilityZones(otcCluster *infrav1.OTCCluster) []string {
	if lb := otcCluster.Spec.ControlPlaneLoadBalancer; lb != nil && len(lb.AvailabilityZones) > 0 {
		return lb.AvailabilityZones
	}
	region := otcCluster.Spec.Region
	if region == "" {
		region = "eu-de"
	}
	return []string{region + "-01"}
}
