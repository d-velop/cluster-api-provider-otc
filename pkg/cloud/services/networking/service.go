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

	"k8s.io/client-go/tools/record"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
)

// Service orchestrates cluster-scoped networking resources that need
// multiple OTC API calls plus durable status persistence between them
// (control-plane FIP, NAT gateway egress). Extracted from the OTCCluster
// controller so this orchestration is unit-testable against a fake OTC
// server without a live envtest reconcile loop.
type Service struct {
	scope *scope.ClusterScope
	// Recorder emits Kubernetes Events for user-visible state transitions
	// (e.g. provisioning timeouts). May be nil; callers must nil-guard.
	Recorder record.EventRecorder
}

// NewService builds a Service bound to the given cluster scope. recorder may
// be nil — every use site nil-guards before emitting an Event.
func NewService(clusterScope *scope.ClusterScope, recorder record.EventRecorder) *Service {
	return &Service{scope: clusterScope, Recorder: recorder}
}

// ReconcileControlPlaneFIP allocates (or recovers) the cluster-scoped EIP and
// persists it to OTCCluster.Status.Network.ControlPlaneFIP via an immediate
// PatchObject. The immediate persist is what prevents a watch-triggered
// re-reconcile from allocating a second EIP before the main reconcile's
// status patch lands at the end.
func (s *Service) ReconcileControlPlaneFIP(ctx context.Context) error {
	otcCluster := s.scope.OTCCluster

	// Already known and committed — no work.
	if otcCluster.Status.Network.ControlPlaneFIP != nil &&
		otcCluster.Status.Network.ControlPlaneFIP.ID != "" {
		return nil
	}

	// Every recovery lookup below PROPAGATES its error instead of falling
	// through: proceeding to AllocateEIP on a transient list failure is
	// exactly the duplicate allocation these recoveries exist to prevent.
	// The reconcile retries and the lookup runs again.

	// Recovery 1: status.FIP carries an address but no ID (legacy / partial).
	if otcCluster.Status.Network.ControlPlaneFIP != nil &&
		otcCluster.Status.Network.ControlPlaneFIP.Address != "" {
		address := otcCluster.Status.Network.ControlPlaneFIP.Address
		fip, err := FindEIPByAddress(s.scope.OTCClient, address)
		if err != nil {
			return fmt.Errorf("look up control plane EIP by address: %w", err)
		}
		if fip.ID != "" {
			return s.persistFIPStatus(ctx, fip)
		}
	}

	// Recovery 2: spec.controlPlaneEndpoint already points at an EIP we own
	// (from a prior reconcile that lost status). Adopt instead of allocating.
	if host := otcCluster.Spec.ControlPlaneEndpoint.Host; host != "" {
		fip, err := FindEIPByAddress(s.scope.OTCClient, host)
		if err != nil {
			return fmt.Errorf("look up control plane EIP by endpoint host: %w", err)
		}
		if fip.ID != "" {
			return s.persistFIPStatus(ctx, fip)
		}
	}

	// Recovery 3 (last-line defense): an EIP with the deterministic name already
	// exists in OTC. Catches the case where status, spec, AND the cache are all
	// out of sync — without this, retries can allocate duplicates every reconcile.
	name := ownedResourceName(s.scope, "cp")
	fipByName, err := FindEIPByName(s.scope.OTCClient, name)
	if err != nil {
		return fmt.Errorf("look up control plane EIP by name: %w", err)
	}
	if fipByName.ID != "" {
		return s.persistFIPStatus(ctx, fipByName)
	}

	// Allocate a new EIP and persist status before doing anything else.
	// Guards against a STALE INFORMER CACHE between sequential reconciles of
	// this object (controller-runtime never runs the same key concurrently):
	// without an immediate persist, a later reconcile that hasn't yet
	// observed this write would allocate again.
	fip, err := AllocateEIP(s.scope.OTCClient, name)
	if err != nil {
		return err
	}
	return s.persistFIPStatus(ctx, fip)
}

// persistFIPStatus writes status.network.controlPlaneFIP and persists it
// immediately so the value is durable before any further reconcile work.
func (s *Service) persistFIPStatus(ctx context.Context, fip FloatingIP) error {
	s.scope.OTCCluster.Status.Network.ControlPlaneFIP = &infrav1.FloatingIPStatus{
		ID:      fip.ID,
		Address: fip.Address,
	}
	if err := s.scope.PatchObject(ctx); err != nil {
		return fmt.Errorf("failed to persist control plane FIP to status: %w", err)
	}
	return nil
}
