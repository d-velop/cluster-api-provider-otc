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

package controller

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/services/networking"
)

// TestLBErrorMapping covers applyProvisioningOutcome's reconcile-contract
// mapping for the networking service's typed control-plane LB errors: nil
// passes through (continue), *networking.RetryLaterError becomes a requeue,
// and any other error is propagated as-is. (The timed-out sentinel is covered
// by TestApplyControlPlaneLBOutcome.)
func TestLBErrorMapping(t *testing.T) {
	t.Run("nil error", func(t *testing.T) {
		res, stop, err := applyProvisioningOutcome(context.Background(), lbEnabledCluster(), infrav1.ConditionControlPlaneLoadBalancerReady, nil)
		if err != nil {
			t.Fatalf("expected nil error, got %v", err)
		}
		if stop {
			t.Fatal("expected stop=false for nil error")
		}
		if !res.IsZero() {
			t.Fatalf("expected zero Result, got %+v", res)
		}
	})

	t.Run("RetryLaterError requeues", func(t *testing.T) {
		res, stop, err := applyProvisioningOutcome(context.Background(), lbEnabledCluster(), infrav1.ConditionControlPlaneLoadBalancerReady,
			&networking.RetryLaterError{After: 15 * time.Second, Msg: "still provisioning"})
		if err != nil {
			t.Fatalf("expected nil error, got %v", err)
		}
		if !stop {
			t.Fatal("expected stop=true for a requeue")
		}
		want := ctrl.Result{RequeueAfter: 15 * time.Second}
		if res != want {
			t.Fatalf("expected %+v, got %+v", want, res)
		}
	})

	t.Run("other errors propagate", func(t *testing.T) {
		wantErr := fmt.Errorf("boom")
		res, stop, err := applyProvisioningOutcome(context.Background(), lbEnabledCluster(), infrav1.ConditionControlPlaneLoadBalancerReady, wantErr)
		if err != wantErr {
			t.Fatalf("expected the error to be returned as-is, got %v", err)
		}
		if !stop {
			t.Fatal("expected stop=true for a hard error")
		}
		if !res.IsZero() {
			t.Fatalf("expected zero Result, got %+v", res)
		}
	})
}

// lbEnabledCluster returns an OTCCluster with the control-plane LB enabled
// (reconcileNormal only runs the LB stage, and hence applyProvisioningOutcome
// for its condition, on such a cluster).
func lbEnabledCluster() *infrav1.OTCCluster {
	return &infrav1.OTCCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"},
		Spec: infrav1.OTCClusterSpec{
			ControlPlaneLoadBalancer: &infrav1.ControlPlaneLoadBalancerSpec{Enabled: true},
		},
	}
}

// TestApplyProvisioningOutcomeTimedOut: the timed-out sentinel must return
// early BEFORE the condition switch runs (regression: the switch's default
// branch was overwriting the ProvisioningTimeout condition the service just
// set) AND record the terminal failure in the CAPI failure fields.
func TestApplyProvisioningOutcomeTimedOut(t *testing.T) {
	otc := lbEnabledCluster()
	// The service sets this condition before returning the sentinel.
	setClusterCondition(otc, infrav1.ConditionControlPlaneLoadBalancerReady,
		metav1.ConditionFalse, infrav1.ReasonProvisioningTimeout, "control-plane LB stuck")

	res, stop, err := applyProvisioningOutcome(context.Background(), otc, infrav1.ConditionControlPlaneLoadBalancerReady, networking.ErrLoadBalancerTimedOut)
	if err != nil {
		t.Fatalf("expected nil error (stop-clean), got %v", err)
	}
	if !res.IsZero() {
		t.Fatalf("expected zero Result, got %+v", res)
	}
	if !stop {
		t.Fatal("expected stop=true: reconcile must not continue past a timed-out LB")
	}
	cond := apimeta.FindStatusCondition(otc.Status.Conditions, infrav1.ConditionControlPlaneLoadBalancerReady)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != infrav1.ReasonProvisioningTimeout {
		t.Fatalf("expected ControlPlaneLoadBalancerReady=False(ProvisioningTimeout) to survive, got %+v", cond)
	}
	// CAPI contract: a terminal provisioning failure must surface via the
	// failure fields — without them the Cluster shows Provisioning forever
	// and core CAPI never learns the infrastructure is dead.
	if otc.Status.FailureReason == nil || *otc.Status.FailureReason != infrav1.CreateClusterError {
		t.Fatalf("expected FailureReason=CreateError on LB timeout, got %v", otc.Status.FailureReason)
	}
	if otc.Status.FailureMessage == nil || *otc.Status.FailureMessage == "" {
		t.Fatalf("expected a non-empty FailureMessage on LB timeout, got %v", otc.Status.FailureMessage)
	}
}

// TestApplyProvisioningOutcome covers the remaining outcome mapping:
// RetryLater becomes a requeue with a Provisioning condition, success sets
// True/Reconciled, and other errors propagate with a ReconcileFailed
// condition.
func TestApplyProvisioningOutcome(t *testing.T) {
	t.Run("RetryLater requeues with Provisioning condition", func(t *testing.T) {
		otc := lbEnabledCluster()
		res, stop, err := applyProvisioningOutcome(context.Background(), otc, infrav1.ConditionControlPlaneLoadBalancerReady,
			&networking.RetryLaterError{After: 15 * time.Second, Msg: "still provisioning"})
		if err != nil {
			t.Fatalf("expected nil error, got %v", err)
		}
		want := ctrl.Result{RequeueAfter: 15 * time.Second}
		if res != want {
			t.Fatalf("expected %+v, got %+v", want, res)
		}
		if !stop {
			t.Fatal("expected stop=true on requeue")
		}
		cond := apimeta.FindStatusCondition(otc.Status.Conditions, infrav1.ConditionControlPlaneLoadBalancerReady)
		if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != infrav1.ReasonProvisioning {
			t.Fatalf("expected ControlPlaneLoadBalancerReady=False(Provisioning), got %+v", cond)
		}
	})

	t.Run("success sets True and continues", func(t *testing.T) {
		otc := lbEnabledCluster()
		res, stop, err := applyProvisioningOutcome(context.Background(), otc, infrav1.ConditionControlPlaneLoadBalancerReady, nil)
		if err != nil || !res.IsZero() {
			t.Fatalf("expected clean continue, got res=%+v err=%v", res, err)
		}
		if stop {
			t.Fatal("expected stop=false on success")
		}
		cond := apimeta.FindStatusCondition(otc.Status.Conditions, infrav1.ConditionControlPlaneLoadBalancerReady)
		if cond == nil || cond.Status != metav1.ConditionTrue || cond.Reason != infrav1.ReasonReconciled {
			t.Fatalf("expected ControlPlaneLoadBalancerReady=True(Reconciled), got %+v", cond)
		}
	})

	t.Run("other errors propagate with ReconcileFailed condition", func(t *testing.T) {
		otc := lbEnabledCluster()
		wantErr := fmt.Errorf("boom")
		res, stop, err := applyProvisioningOutcome(context.Background(), otc, infrav1.ConditionControlPlaneLoadBalancerReady, wantErr)
		if err != wantErr {
			t.Fatalf("expected the error to propagate, got %v", err)
		}
		if !res.IsZero() {
			t.Fatalf("expected zero Result, got %+v", res)
		}
		if !stop {
			t.Fatal("expected stop=true on error")
		}
		cond := apimeta.FindStatusCondition(otc.Status.Conditions, infrav1.ConditionControlPlaneLoadBalancerReady)
		if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != infrav1.ReasonReconcileFailed {
			t.Fatalf("expected ControlPlaneLoadBalancerReady=False(ReconcileFailed), got %+v", cond)
		}
	})

	t.Run("NAT timeout is mapped through the same helper", func(t *testing.T) {
		otc := lbEnabledCluster()
		res, stop, err := applyProvisioningOutcome(context.Background(), otc, infrav1.ConditionNATGatewayReady, networking.ErrNATGatewayTimedOut)
		if err != nil || !res.IsZero() || !stop {
			t.Fatalf("expected stop-clean, got res=%+v stop=%v err=%v", res, stop, err)
		}
		if otc.Status.FailureMessage == nil || !strings.Contains(*otc.Status.FailureMessage, "NAT gateway") {
			t.Fatalf("expected the NAT gateway named in the failure message, got %v", otc.Status.FailureMessage)
		}
	})
}

// TestMarkClusterFailedSetOnce: the failure fields are terminal — a second
// failure (e.g. NAT times out after the LB already did) must not overwrite
// the first recorded cause.
func TestMarkClusterFailedSetOnce(t *testing.T) {
	otc := lbEnabledCluster()
	markClusterFailed(otc, "control-plane LB stuck in PENDING_CREATE")
	markClusterFailed(otc, "a later, different failure")

	if otc.Status.FailureReason == nil || *otc.Status.FailureReason != infrav1.CreateClusterError {
		t.Fatalf("expected FailureReason=CreateError, got %v", otc.Status.FailureReason)
	}
	if otc.Status.FailureMessage == nil || *otc.Status.FailureMessage != "control-plane LB stuck in PENDING_CREATE" {
		t.Fatalf("expected the first failure message to be preserved, got %v", otc.Status.FailureMessage)
	}
}
