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
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

// provisioningStage is what the NAT gateway and control-plane LB stages have
// in common: each drives an asynchronously provisioned OTC resource that may
// sit in a PENDING_* state for a while, and each fails loud — once — with a
// ProvisioningTimeout condition when the resource reports ERROR or has sat
// there past its timeout. The stage-specific state machines live in
// natgateway_service.go and loadbalancer_service.go; the shared timeout
// choreography lives here, spelled exactly once.
type provisioningStage struct {
	// condType is the stage's per-resource OTCCluster condition.
	condType string
	// timedOut is the sentinel returned once the stage is definitively stuck;
	// it also carries the resource name and timeout for messages.
	timedOut *ProvisioningTimeoutError
}

var (
	natStage = provisioningStage{
		condType: infrav1.ConditionNATGatewayReady,
		timedOut: ErrNATGatewayTimedOut,
	}
	lbStage = provisioningStage{
		condType: infrav1.ConditionControlPlaneLoadBalancerReady,
		timedOut: ErrLoadBalancerTimedOut,
	}
)

// alreadyTimedOut reports whether the stage's ProvisioningTimeout condition
// is already set. Callers short-circuit on it: otherwise every subsequent
// reconcile would re-poll OTC through the full state machine, re-detect the
// same stuck state, re-patch the condition, and re-emit the Warning event —
// on every externally-triggered reconcile, not just periodic ones.
func (s *Service) alreadyTimedOut(st provisioningStage) bool {
	c := apimeta.FindStatusCondition(s.scope.OTCCluster.Status.Conditions, st.condType)
	return c != nil && c.Reason == infrav1.ReasonProvisioningTimeout
}

// ProvisioningStuck reports whether a not-yet-ACTIVE resource should be
// treated as a definitive failure: OTC reports ERROR, or it has sat in a
// non-ACTIVE state longer than timeout since provisioning was first
// attempted. Pure (now injected) so it is unit-testable without a live
// resource.
func ProvisioningStuck(status string, attemptedAt *metav1.Time, timeout time.Duration, now time.Time) bool {
	if status == StatusError {
		return true
	}
	return attemptedAt != nil && now.Sub(attemptedAt.Time) > timeout
}

// failProvisioningTimeout records that the stage's resource has definitively
// failed to provision: sets condType=False(ProvisioningTimeout), persists it,
// logs, emits a Warning event, and returns the stage's sentinel (or the patch
// error). No requeue: the reconciler returns cleanly so it doesn't keep
// banging on the API. Recovery is operator-driven via `kubectl delete
// cluster`.
func (s *Service) failProvisioningTimeout(ctx context.Context, st provisioningStage, status string) error {
	otcCluster := s.scope.OTCCluster
	msg := fmt.Sprintf("%s stuck in %q for >%s; delete OTCCluster to retry",
		st.timedOut.Resource, status, st.timedOut.Timeout)
	infrav1.SetCondition(&otcCluster.Status.Conditions, otcCluster.Generation,
		st.condType, metav1.ConditionFalse, infrav1.ReasonProvisioningTimeout, msg)
	if err := s.scope.PatchObject(ctx); err != nil {
		return fmt.Errorf("set %s=False condition: %w", st.condType, err)
	}
	klog.InfoS("Provisioning timed out — operator action required", "cluster", otcCluster.Name,
		"resource", st.timedOut.Resource, "status", status, "timeout", st.timedOut.Timeout)
	if s.Recorder != nil {
		s.Recorder.Eventf(otcCluster, corev1.EventTypeWarning, "ProvisioningTimeout", "%s", msg)
	}
	return st.timedOut
}
