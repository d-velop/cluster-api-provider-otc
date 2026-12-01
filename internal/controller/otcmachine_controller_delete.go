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
	"time"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/services/compute"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/services/networking"
)

// patchMachineStatus applies mutate to the OTCMachine's status and persists it
// immediately via a merge patch against the pre-mutation state. The delete
// path persists after every step so a crash mid-teardown always leaves a
// recoverable trail (job IDs, instance IDs) — this helper is that invariant's
// single home.
func (r *OTCMachineReconciler) patchMachineStatus(ctx context.Context, otcMachine *infrav1.OTCMachine, mutate func()) error {
	base := otcMachine.DeepCopy()
	mutate()
	return r.Status().Patch(ctx, otcMachine, client.MergeFrom(base))
}

// reconcileDelete tears down the machine's cloud resources in order: resolve
// any in-flight create job to its instance, drain the control-plane LB pool
// member, delete the instance (async, non-blocking), release the per-machine
// FIP, then drop the finalizer.
func (r *OTCMachineReconciler) reconcileDelete(ctx context.Context, machineScope *scope.MachineScope) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)
	otcMachine := machineScope.OTCMachine
	computeSvc := compute.NewService(machineScope, r.Recorder)

	log.Info("Deleting OTCMachine", "machine", machineScope.Name())

	// An in-flight create job means an ECS instance may still materialize after
	// this delete. Resolve the job to its instance BEFORE tearing down —
	// removing the finalizer while the job runs would orphan a billed instance
	// that nothing tracks.
	if otcMachine.Status.InstanceID == nil && otcMachine.Status.JobID != nil {
		jobRes, err := compute.GetCreateJob(machineScope.OTCClient, *otcMachine.Status.JobID)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to poll create job before delete: %w", err)
		}
		switch jobRes.Phase {
		case compute.JobSuccess:
			if err := r.patchMachineStatus(ctx, otcMachine, func() {
				otcMachine.Status.InstanceID = &jobRes.ServerID
				otcMachine.Status.JobID = nil
			}); err != nil {
				return ctrl.Result{}, fmt.Errorf("failed to persist instance ID before delete: %w", err)
			}
		case compute.JobFailed:
			// The job produced no instance; nothing to clean up.
			log.Info("Create job failed; no instance to delete", "machine", machineScope.Name(), "reason", jobRes.FailReason)
		default:
			log.Info("Create job still running; waiting before delete", "machine", machineScope.Name(), "jobID", *otcMachine.Status.JobID)
			return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
		}
	}

	// Drain first: deregister the control-plane pool member BEFORE deleting
	// the instance, so the ELB never routes to a dead backend during the
	// teardown (CAPA drains first, too). PoolMemberID is cleared in status so
	// the delete-job polling passes below don't repeat the call.
	if err := computeSvc.RemoveControlPlaneLBMember(ctx); err != nil {
		return ctrl.Result{}, err
	}

	// Async instance delete: submit once, persist the job ID, poll on later
	// passes — mirrors the non-blocking create path. A synchronous wait (up
	// to 5 min per instance) would stall a reconcile worker; with
	// MaxConcurrentReconciles=5 a KCP rollout or MachineDeployment
	// scale-down would starve them all. InstanceID+JobID set together always
	// means a delete job (a pending create job never coexists with an
	// InstanceID — the block above resolves it first).
	if otcMachine.Status.InstanceID != nil {
		if otcMachine.Status.JobID == nil {
			res, err := r.submitInstanceDelete(ctx, machineScope)
			if err != nil || !res.IsZero() {
				return res, err
			}
		} else {
			res, err := r.pollInstanceDelete(ctx, machineScope)
			if err != nil || !res.IsZero() {
				return res, err
			}
		}
	}

	// Release per-machine FIP if any. OTC auto-disassociates from a deleted
	// instance, so the EIP is unbound by the time we get here.
	if otcMachine.Status.FloatingIP != nil && otcMachine.Status.FloatingIP.ID != "" {
		if err := networking.ReleaseEIP(machineScope.OTCClient, otcMachine.Status.FloatingIP.ID); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to release machine FIP %s: %w", otcMachine.Status.FloatingIP.ID, err)
		}
	}

	// Remove finalizer
	controllerutil.RemoveFinalizer(otcMachine, otcMachineFinalizer)
	if err := r.Update(ctx, otcMachine); err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to remove finalizer: %w", err)
	}

	return ctrl.Result{}, nil
}

// submitInstanceDelete submits the async ECS delete and persists the job ID
// (or clears the instance ID when the instance is already gone). A non-zero
// Result means "return to the caller now" (requeue while the job runs); a
// zero Result with nil error means the teardown can continue this pass.
func (r *OTCMachineReconciler) submitInstanceDelete(ctx context.Context, machineScope *scope.MachineScope) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)
	otcMachine := machineScope.OTCMachine
	jobID, err := compute.SubmitInstanceDelete(machineScope.OTCClient, *otcMachine.Status.InstanceID)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to submit instance delete: %w", err)
	}
	if jobID != "" {
		if err := r.patchMachineStatus(ctx, otcMachine, func() { otcMachine.Status.JobID = &jobID }); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to persist delete job ID: %w", err)
		}
		log.Info("Instance delete submitted, polling for completion", "machine", machineScope.Name(), "jobID", jobID)
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}
	// Instance already gone (deleted out-of-band) — proceed with the
	// remaining teardown.
	if err := r.patchMachineStatus(ctx, otcMachine, func() { otcMachine.Status.InstanceID = nil }); err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to clear instance ID: %w", err)
	}
	return ctrl.Result{}, nil
}

// pollInstanceDelete polls the in-flight ECS delete job. Same Result contract
// as submitInstanceDelete.
func (r *OTCMachineReconciler) pollInstanceDelete(ctx context.Context, machineScope *scope.MachineScope) (ctrl.Result, error) {
	otcMachine := machineScope.OTCMachine
	jobRes, err := compute.GetDeleteJob(machineScope.OTCClient, *otcMachine.Status.JobID)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to poll delete job: %w", err)
	}
	switch jobRes.Phase {
	case compute.JobSuccess:
		if err := r.patchMachineStatus(ctx, otcMachine, func() {
			otcMachine.Status.InstanceID = nil
			otcMachine.Status.JobID = nil
		}); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to clear delete job state: %w", err)
		}
		return ctrl.Result{}, nil
	case compute.JobFailed:
		// Clear the job so the next pass resubmits the delete.
		if err := r.patchMachineStatus(ctx, otcMachine, func() { otcMachine.Status.JobID = nil }); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to clear failed delete job: %w", err)
		}
		return ctrl.Result{}, fmt.Errorf("instance delete job failed: %s", jobRes.FailReason)
	default:
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}
}
