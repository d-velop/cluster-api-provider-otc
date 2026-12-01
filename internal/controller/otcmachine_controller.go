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
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/services/compute"
	"sigs.k8s.io/cluster-api/util"
	"sigs.k8s.io/cluster-api/util/annotations"
	"sigs.k8s.io/cluster-api/util/predicates"
)

const otcMachineFinalizer = "otcmachine.infrastructure.cluster.x-k8s.io"

// OTCMachineReconciler reconciles an OTCMachine object
type OTCMachineReconciler struct {
	client.Client
	// APIReader is an uncached reader (reads straight from the API server, not
	// the informer cache). Used to re-verify create state before the
	// non-idempotent ECS create, defeating informer-cache lag.
	APIReader client.Reader
	Scheme    *runtime.Scheme
	Recorder  record.EventRecorder

	// WatchFilterValue is the CAPI watch-filter label value (--watch-filter):
	// when non-empty, only resources labeled with it are reconciled.
	WatchFilterValue string
}

// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=otcmachines,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=otcmachines/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=otcmachines/finalizers,verbs=update
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=machines,verbs=get;list;watch
// Secrets: get only — fetchBootstrapData reads the machine's bootstrap
// Secret; this controller neither lists nor watches Secrets (the merged
// ClusterRole still carries list/watch from the OTCCluster controller's
// credentials-rotation watch).
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get

func (r *OTCMachineReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)

	// Fetch OTCMachine
	otcMachine := &infrav1.OTCMachine{}
	if err := r.Get(ctx, req.NamespacedName, otcMachine); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// Fetch owner Machine
	machine, err := util.GetOwnerMachine(ctx, r.Client, otcMachine.ObjectMeta)
	if err != nil {
		return ctrl.Result{}, err
	}
	if machine == nil {
		log.Info("Waiting for Machine Controller to set OwnerRef")
		return ctrl.Result{}, nil
	}

	// Fetch Cluster
	cluster, err := util.GetClusterFromMetadata(ctx, r.Client, machine.ObjectMeta)
	if err != nil {
		return ctrl.Result{}, err
	}
	if cluster == nil {
		log.Info("Waiting for Cluster")
		return ctrl.Result{}, nil
	}

	// Fetch OTCCluster
	otcCluster := &infrav1.OTCCluster{}
	otcClusterName := client.ObjectKey{
		Namespace: cluster.Namespace,
		Name:      cluster.Spec.InfrastructureRef.Name,
	}
	if err := r.Get(ctx, otcClusterName, otcCluster); err != nil {
		return ctrl.Result{}, err
	}

	// Handle paused
	if annotations.IsPaused(cluster, otcMachine) {
		log.Info("Machine or Cluster is paused, skipping reconciliation")
		return ctrl.Result{}, nil
	}

	// Create machine scope
	machineScope, err := scope.NewMachineScope(ctx, scope.MachineScopeParams{
		Client:     r.Client,
		Cluster:    cluster,
		Machine:    machine,
		OTCCluster: otcCluster,
		OTCMachine: otcMachine,
	})
	if err != nil {
		// Most commonly a missing/incomplete credentials Secret. Surface the
		// cause as an event; the returned error triggers backoff retry.
		r.Recorder.Eventf(otcMachine, corev1.EventTypeWarning, "CredentialsUnavailable", "%v", err)
		return ctrl.Result{}, fmt.Errorf("failed to create machine scope: %w", err)
	}

	// Handle deletion
	if !otcMachine.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, machineScope)
	}

	// Handle normal reconciliation
	return r.reconcileNormal(ctx, machineScope)
}

func (r *OTCMachineReconciler) reconcileNormal(ctx context.Context, machineScope *scope.MachineScope) (res ctrl.Result, reterr error) {
	otcMachine := machineScope.OTCMachine

	if !controllerutil.ContainsFinalizer(otcMachine, otcMachineFinalizer) {
		controllerutil.AddFinalizer(otcMachine, otcMachineFinalizer)
		if err := r.Update(ctx, otcMachine); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to add finalizer: %w", err)
		}
		// The Update above triggers a watch event; no explicit requeue needed
		// (Requeue is deprecated in controller-runtime v0.23).
		return ctrl.Result{}, nil
	}

	// Terminal failure already recorded — stop reconciling. CAPI core propagates
	// it to Machine.status and MachineSet/KCP will replace this machine; re-running
	// would just re-hit the OTC API and churn status.
	if otcMachine.Status.FailureReason != nil || otcMachine.Status.FailureMessage != nil {
		return ctrl.Result{}, nil
	}

	// Persist status (including the InstanceReady condition) on EVERY return
	// path via a deferred patch, so the many requeue-only branches below
	// (waiting-for-bootstrap, job polling, BUILD) still record the condition.
	// machineScope.Close uses patch.Helper, which re-baselines its diff after
	// every machineScope.PatchObject call below, so it won't clobber those
	// patches.
	defer func() {
		if err := machineScope.Close(ctx); err != nil && reterr == nil {
			res = ctrl.Result{}
			reterr = fmt.Errorf("failed to patch status: %w", err)
		}
	}()

	if otcMachine.Status.Ready {
		return r.reconcileReadyMachine(ctx, machineScope)
	}

	if otcMachine.Status.InstanceID != nil {
		return r.reconcileInstanceStatus(ctx, machineScope)
	}

	// Poll an already-submitted create job (non-blocking) before submitting a
	// new one. Mirrors the BUILD→ACTIVE poll above: the reconcile goroutine
	// never blocks on the OTC create, so N machines provision concurrently.
	if otcMachine.Status.JobID != nil {
		return r.resolveCreateJob(ctx, machineScope)
	}

	return r.submitCreate(ctx, machineScope)
}

// endpointAttachment is ensureControlPlaneEndpointAttachment's outcome. The
// two reconcile phases map the same outcomes onto different requeue policies
// (see the call sites), so the helper reports facts, not ctrl.Results.
type endpointAttachment int

const (
	// attachmentDone: attached, already attached, or nothing to do.
	attachmentDone endpointAttachment = iota
	// attachmentNoPort: the instance's primary NIC port is not visible yet.
	attachmentNoPort
	// attachmentEIPHeld: the cluster EIP is still bound to another node —
	// e.g. the outgoing control-plane machine during a KCP rolling update.
	attachmentEIPHeld
)

// ensureControlPlaneEndpointAttachment keeps a control-plane node wired into
// the cluster's API endpoint: with the control-plane LB enabled it ensures
// ELB pool membership (idempotent via Status.PoolMemberID); otherwise it
// associates the cluster EIP with the node's primary port (legacy EIP-on-node
// mode — skipped when the LB is on, where associating the EIP to the node
// fails with VPC.0512). One implementation shared by the Ready fast-path and
// the ACTIVE transition, so the guard set cannot drift between them.
func (r *OTCMachineReconciler) ensureControlPlaneEndpointAttachment(
	ctx context.Context, machineScope *scope.MachineScope,
	computeSvc *compute.Service, details *compute.InstanceDetails,
) (endpointAttachment, error) {
	if details == nil || !util.IsControlPlaneMachine(machineScope.Machine) {
		return attachmentDone, nil
	}
	if machineScope.OTCCluster.Spec.ControlPlaneLBEnabled() {
		return attachmentDone, computeSvc.EnsureControlPlaneLBMember(ctx, details)
	}
	clusterEIP := machineScope.OTCCluster.Status.Network.ControlPlaneFIP
	if clusterEIP == nil {
		return attachmentDone, nil
	}
	// Already recorded on this machine — nothing to do.
	for _, addr := range machineScope.OTCMachine.Status.Addresses {
		if addr.Type == infrav1.MachineAddressExternalIP && addr.Address == clusterEIP.Address {
			return attachmentDone, nil
		}
	}
	if details.PortID == "" {
		return attachmentNoPort, nil
	}
	bound, err := computeSvc.EnsureClusterEIPOnNode(ctx, details)
	if err != nil {
		return attachmentDone, err
	}
	if !bound {
		return attachmentEIPHeld, nil
	}
	return attachmentDone, nil
}

// ensureProviderID sets spec.providerID (CAPI contract: the core Machine
// controller needs it to mark Machine.status.infrastructureReady and match
// the workload-cluster node) idempotently and persists it immediately, so
// CAPI core does not need an extra reconcile cycle to detect it.
func ensureProviderID(ctx context.Context, machineScope *scope.MachineScope) error {
	otcMachine := machineScope.OTCMachine
	if otcMachine.Spec.ProviderID != nil || otcMachine.Status.InstanceID == nil {
		return nil
	}
	providerID := fmt.Sprintf("otc:///%s", *otcMachine.Status.InstanceID)
	otcMachine.Spec.ProviderID = &providerID
	if err := machineScope.PatchObject(ctx); err != nil {
		return fmt.Errorf("failed to set providerID: %w", err)
	}
	return nil
}

// reconcileReadyMachine is the Status.Ready fast-path: re-verify the instance
// still exists and is healthy (an instance deleted or broken out-of-band must
// surface as a terminal failure — CAPI then replaces the machine — instead of
// leaving the Machine Ready forever with MachineHealthCheck as the only
// safety net), then keep providerID and the control-plane endpoint attachment
// current.
func (r *OTCMachineReconciler) reconcileReadyMachine(ctx context.Context, machineScope *scope.MachineScope) (ctrl.Result, error) {
	otcMachine := machineScope.OTCMachine
	computeSvc := compute.NewService(machineScope, r.Recorder)

	// Re-verify the instance still exists and is healthy: an instance
	// deleted or broken out-of-band must surface as a terminal failure
	// (CAPI then replaces the machine) instead of leaving the Machine
	// Ready forever with MachineHealthCheck as the only safety net.
	var details *compute.InstanceDetails
	if otcMachine.Status.InstanceID != nil {
		var err error
		details, err = compute.GetInstanceDetails(machineScope.OTCClient, *otcMachine.Status.InstanceID)
		if err != nil {
			if compute.IsNotFoundError(err) {
				return ctrl.Result{}, r.markFailed(ctx, machineScope, infrav1.UpdateMachineError,
					fmt.Sprintf("instance %s no longer exists", *otcMachine.Status.InstanceID))
			}
			return ctrl.Result{}, fmt.Errorf("failed to re-verify instance: %w", err)
		}
		if details.Status == compute.InstanceStatusError {
			return ctrl.Result{}, r.markFailed(ctx, machineScope, infrav1.UpdateMachineError,
				fmt.Sprintf("instance %s is in ERROR state", *otcMachine.Status.InstanceID))
		}
	}
	setInstanceReadyCondition(otcMachine, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
	if err := ensureProviderID(ctx, machineScope); err != nil {
		return ctrl.Result{}, err
	}
	// Keep the endpoint attachment current — in EIP-on-node mode this picks
	// up the cluster EIP once the outgoing CP releases it (rolling update).
	outcome, err := r.ensureControlPlaneEndpointAttachment(ctx, machineScope, computeSvc, details)
	if err != nil {
		return ctrl.Result{}, err
	}
	if outcome == attachmentEIPHeld {
		return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
	}
	// attachmentNoPort on a Ready machine: nothing to chase — the periodic
	// resync retries.
	return ctrl.Result{}, nil
}

// reconcileInstanceStatus handles an in-flight or completed ECS create
// (Status.InstanceID set): it polls current instance state and drives the
// ACTIVE/BUILD/ERROR transitions.
func (r *OTCMachineReconciler) reconcileInstanceStatus(ctx context.Context, machineScope *scope.MachineScope) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)
	otcMachine := machineScope.OTCMachine
	computeSvc := compute.NewService(machineScope, r.Recorder)

	details, err := compute.GetInstanceDetails(machineScope.OTCClient, *otcMachine.Status.InstanceID)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to get instance details: %w", err)
	}

	switch details.Status {
	case compute.InstanceStatusActive:
		otcMachine.Status.Addresses = toMachineAddresses(details.InternalIPs)
		// Control-plane machines: wire the node into the cluster endpoint
		// (ELB pool member, or legacy EIP-on-node when the LB toggle is off).
		outcome, err := r.ensureControlPlaneEndpointAttachment(ctx, machineScope, computeSvc, details)
		if err != nil {
			return ctrl.Result{}, err
		}
		if outcome == attachmentNoPort {
			log.Info("Control plane machine ACTIVE but no port yet; requeueing", "machine", machineScope.Name())
			return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
		}
		// attachmentEIPHeld: during a KCP rolling update the outgoing CP
		// still holds the EIP. Proceed to Ready — the Ready-machine path
		// retries the association every 15 s.

		// Per-machine FIP for workers that opted in via Spec.FloatingIP.
		if res, err := r.attachWorkerFIP(ctx, machineScope, computeSvc, details); err != nil || !res.IsZero() {
			return res, err
		}
		if !otcMachine.Status.Ready {
			r.Recorder.Eventf(otcMachine, corev1.EventTypeNormal, "InstanceReady",
				"ECS instance %s is ACTIVE", *otcMachine.Status.InstanceID)
		}
		otcMachine.Status.Ready = true
		setInstanceReadyCondition(otcMachine, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
		log.Info("OTCMachine is ACTIVE", "machine", machineScope.Name(), "instanceID", *otcMachine.Status.InstanceID)
	case compute.InstanceStatusBuild, compute.InstanceStatusRebuild:
		log.Info("OTCMachine instance still building", "machine", machineScope.Name(), "status", details.Status)
		setInstanceReadyCondition(otcMachine, metav1.ConditionFalse, infrav1.ReasonBuilding,
			fmt.Sprintf("instance in %s state", details.Status))
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	case compute.InstanceStatusError:
		return ctrl.Result{}, r.markFailed(ctx, machineScope, infrav1.CreateMachineError,
			fmt.Sprintf("instance %s is in ERROR state", *otcMachine.Status.InstanceID))
	default:
		log.Info("OTCMachine instance in unknown state, requeueing", "machine", machineScope.Name(), "status", details.Status)
		setInstanceReadyCondition(otcMachine, metav1.ConditionFalse, infrav1.ReasonProvisioning,
			fmt.Sprintf("instance in %s state", details.Status))
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	if err := ensureProviderID(ctx, machineScope); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// attachWorkerFIP allocates and binds the per-machine FIP for a worker that
// opted in via Spec.FloatingIP=true and records it in Status.Addresses.
// Dev/test only: production workers should egress through the cluster NAT
// gateway. No-op for control-plane machines and opted-out workers. A
// non-zero Result means the primary port is not visible yet — requeue.
func (r *OTCMachineReconciler) attachWorkerFIP(
	ctx context.Context, machineScope *scope.MachineScope,
	computeSvc *compute.Service, details *compute.InstanceDetails,
) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)
	otcMachine := machineScope.OTCMachine
	if util.IsControlPlaneMachine(machineScope.Machine) || !otcMachine.Spec.FloatingIP {
		return ctrl.Result{}, nil
	}
	if details.PortID == "" {
		log.Info("Worker machine ACTIVE but no port yet; requeueing", "machine", machineScope.Name())
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}
	fip, err := computeSvc.EnsureMachineFIP(ctx, details.PortID)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to reconcile per-machine FIP: %w", err)
	}
	otcMachine.Status.Addresses = append(otcMachine.Status.Addresses, infrav1.MachineAddress{
		Type:    infrav1.MachineAddressExternalIP,
		Address: fip.Address,
	})
	return ctrl.Result{}, nil
}

// resolveCreateJob polls an already-submitted, non-blocking ECS create job to
// completion. Mirrors the BUILD→ACTIVE poll in reconcileInstanceStatus: the
// reconcile goroutine never blocks on the OTC create, so N machines provision
// concurrently.
func (r *OTCMachineReconciler) resolveCreateJob(ctx context.Context, machineScope *scope.MachineScope) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)
	otcMachine := machineScope.OTCMachine

	jobRes, err := compute.GetCreateJob(machineScope.OTCClient, *otcMachine.Status.JobID)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to poll create job: %w", err)
	}
	switch jobRes.Phase {
	case compute.JobSuccess:
		otcMachine.Status.InstanceID = &jobRes.ServerID
		otcMachine.Status.JobID = nil
		// Instance created but not yet ACTIVE — stays Creating until the
		// BUILD→ACTIVE poll above flips it.
		setInstanceReadyCondition(otcMachine, metav1.ConditionFalse, infrav1.ReasonCreating, "instance created, waiting for ACTIVE")
		log.Info("OTCMachine create job succeeded", "machine", machineScope.Name(), "instanceID", jobRes.ServerID)
		return ctrl.Result{}, nil
	case compute.JobFailed:
		return ctrl.Result{}, r.markFailed(ctx, machineScope, infrav1.CreateMachineError,
			fmt.Sprintf("instance create job %s failed: %s", *otcMachine.Status.JobID, jobRes.FailReason))
	default:
		log.Info("OTCMachine create job still running", "machine", machineScope.Name())
		setInstanceReadyCondition(otcMachine, metav1.ConditionFalse, infrav1.ReasonCreating, "create job in progress")
		return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
	}
}

// submitCreate gates on cluster infrastructure and bootstrap data readiness,
// resolves the machine's network/server-group placement, then submits the
// (non-blocking) ECS create job.
func (r *OTCMachineReconciler) submitCreate(ctx context.Context, machineScope *scope.MachineScope) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)
	otcMachine := machineScope.OTCMachine
	otcCluster := machineScope.OTCCluster

	// CAPI contract: wait for the cluster infrastructure before creating the
	// instance — Status.Network is empty until then, and an ECS create with
	// empty VPC/SG IDs just burns error-backoff retries against the OTC API.
	// The Cluster watch (SetupWithManager) re-enqueues on the flip.
	if !ptr.Deref(machineScope.Cluster.Status.Initialization.InfrastructureProvisioned, false) {
		log.Info("Waiting for cluster infrastructure to become ready", "machine", machineScope.Name())
		setInstanceReadyCondition(otcMachine, metav1.ConditionFalse, infrav1.ReasonWaitingForClusterInfrastructure, "cluster infrastructure is not ready")
		return ctrl.Result{}, nil
	}

	// CAPI contract: bootstrap-kubeadm renders the cloud-init Secret
	// asynchronously. Wait for DataSecretName before creating the VM, else OTC
	// boots with empty user-data and the node never runs kubeadm.
	if machineScope.Machine.Spec.Bootstrap.DataSecretName == nil {
		log.Info("Waiting for bootstrap data secret to be available", "machine", machineScope.Name())
		setInstanceReadyCondition(otcMachine, metav1.ConditionFalse, infrav1.ReasonWaitingForBootstrapData, "waiting for bootstrap data secret")
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}

	bootstrapData, err := r.fetchBootstrapData(ctx,
		*machineScope.Machine.Spec.Bootstrap.DataSecretName,
		machineScope.Namespace())
	if err != nil {
		// Unsupported format is user input, not a transient failure: withhold
		// the create (same shape as the InvalidNetworkRef guard below) instead
		// of error-requeueing toward a node that never joins.
		if errors.Is(err, errInvalidBootstrapFormat) {
			setInstanceReadyCondition(otcMachine, metav1.ConditionFalse, infrav1.ReasonInvalidBootstrapFormat, err.Error())
			r.Recorder.Eventf(otcMachine, corev1.EventTypeWarning, "InvalidBootstrapFormat", "%s", err.Error())
			log.Info("Bootstrap data format unsupported; not submitting create", "machine", machineScope.Name(), "err", err.Error())
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("failed to fetch bootstrap data: %w", err)
	}

	// Guard against a duplicate create: a prior reconcile may have already
	// submitted the create but the cached read here still shows no JobID
	// (informer lag racing the async OTC create). Re-check uncached before the
	// non-idempotent side effect.
	if iid, jid, err := r.pendingCreate(ctx, client.ObjectKeyFromObject(otcMachine)); err != nil {
		return ctrl.Result{}, err
	} else if iid != nil || jid != nil {
		otcMachine.Status.InstanceID = iid
		otcMachine.Status.JobID = jid
		log.Info("Instance create already in flight (uncached recheck); skipping duplicate submit", "machine", machineScope.Name())
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	// Cross-object check: an explicitly-set Subnet/SecurityGroups must belong to
	// the owning cluster's reconciled network. This is done here (not in an
	// admission webhook) because at admission an OTCMachine has no reliable link
	// to its OTCCluster, and this needs the cluster's Status.Network.
	if err := validateMachineNetworkRefs(otcMachine.Spec, otcCluster.Status.Network); err != nil {
		setInstanceReadyCondition(otcMachine, metav1.ConditionFalse, infrav1.ReasonInvalidNetworkRef, err.Error())
		r.Recorder.Eventf(otcMachine, corev1.EventTypeWarning, "InvalidNetworkRef", "%s", err.Error())
		log.Info("OTCMachine network ref invalid; not submitting create", "machine", machineScope.Name(), "err", err.Error())
		return ctrl.Result{}, nil
	}

	input := resolveCreateInput(ctx, machineScope, bootstrapData, r.resolveServerGroupID(ctx, machineScope))
	jobID, instanceID, err := compute.SubmitInstanceCreate(machineScope, input)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to submit instance create: %w", err)
	}

	// Orphan recovery adopted an existing instance: record its ID directly.
	if instanceID != "" {
		otcMachine.Status.InstanceID = &instanceID
	} else {
		otcMachine.Status.JobID = &jobID
	}
	setInstanceReadyCondition(otcMachine, metav1.ConditionFalse, infrav1.ReasonCreating, "instance create submitted")

	if instanceID != "" {
		log.Info("OTCMachine adopted existing instance", "machine", machineScope.Name(), "instanceID", instanceID)
		r.Recorder.Eventf(otcMachine, corev1.EventTypeNormal, "InstanceProvisioning", "adopted existing ECS instance %s", instanceID)
	} else {
		log.Info("OTCMachine create submitted, polling for completion", "machine", machineScope.Name(), "jobID", jobID)
		r.Recorder.Eventf(otcMachine, corev1.EventTypeNormal, "InstanceProvisioning", "submitted ECS create job %s", jobID)
	}
	return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
}

// resolveCreateInput shapes the machine spec + reconciled cluster network into
// the ECS create input: security groups (the machine's explicit override —
// already validated against the cluster network — or the role-aware default,
// see defaultSecurityGroupIDs), the keypair name, and the NIC subnet
// (explicit override, else AZ-correlated with fallback to the first subnet —
// identical to prior behaviour for single-subnet clusters, since OTC VPC
// subnets are region-wide). Pure data-shaping: no API calls, no mutations.
func resolveCreateInput(ctx context.Context, machineScope *scope.MachineScope, bootstrapData, serverGroupID string) compute.ReconcileInstanceInput {
	log := ctrl.LoggerFrom(ctx)
	otcMachine := machineScope.OTCMachine
	otcCluster := machineScope.OTCCluster

	var securityGroups []string
	if len(otcMachine.Spec.SecurityGroups) > 0 {
		for _, ref := range otcMachine.Spec.SecurityGroups {
			securityGroups = append(securityGroups, ref.ID)
		}
	} else {
		securityGroups = defaultSecurityGroupIDs(otcCluster, machineScope.Cluster.Name, util.IsControlPlaneMachine(machineScope.Machine))
	}

	var subnetID string
	if otcMachine.Spec.Subnet != nil {
		subnetID = otcMachine.Spec.Subnet.ID
	} else {
		resolvedAZ := compute.ResolveAvailabilityZone(machineScope.Machine.Spec.FailureDomain, otcMachine.Spec.AvailabilityZone)
		subnet := compute.SelectSubnetForAZ(otcCluster.Status.Network.Subnets, resolvedAZ)
		subnetID = subnet.ID
		if resolvedAZ != "" && len(otcCluster.Status.Network.Subnets) > 0 && subnet.AvailabilityZone != resolvedAZ {
			log.Info("No subnet matches machine AZ; using first subnet",
				"machine", machineScope.Name(), "az", resolvedAZ, "subnet", subnetID)
		}
	}

	return compute.ReconcileInstanceInput{
		VPCID:          otcCluster.Status.Network.VPCID,
		SubnetID:       subnetID,
		SecurityGroups: securityGroups,
		KeyPairName:    resolveKeyPairName(machineScope.Namespace(), machineScope.Cluster.Name, otcCluster),
		UserData:       bootstrapData,
		ServerGroupID:  serverGroupID,
	}
}

// resolveServerGroupID resolves this machine's pool server group when the
// pool opted in via Spec.ServerGroupPolicy (empty = no group), caching the
// result in Status.ServerGroupID. Resolution is best-effort: a failure here —
// most commonly the OTC credential lacking `ecs:serverGroups:manage` — must
// NOT block cluster provisioning. Log it and create the instance without the
// scheduler hint rather than wedging forever.
func (r *OTCMachineReconciler) resolveServerGroupID(ctx context.Context, machineScope *scope.MachineScope) string {
	log := ctrl.LoggerFrom(ctx)
	otcMachine := machineScope.OTCMachine
	if otcMachine.Status.ServerGroupID != nil {
		return *otcMachine.Status.ServerGroupID
	}
	if otcMachine.Spec.ServerGroupPolicy == "" {
		return ""
	}
	name := compute.ServerGroupNameForMachine(machineScope.Namespace(), machineScope.Cluster.Name, machineScope.Machine)
	if name == "" {
		return ""
	}
	groupID, err := compute.FindOrCreateServerGroup(machineScope.OTCClient, name, otcMachine.Spec.ServerGroupPolicy)
	if err != nil {
		log.Error(err, "Could not resolve server group; creating instance without it",
			"machine", machineScope.Name(), "group", name, "policy", otcMachine.Spec.ServerGroupPolicy)
		return ""
	}
	otcMachine.Status.ServerGroupID = &groupID
	return groupID
}

// pendingCreate re-reads the OTCMachine uncached and returns its authoritative
// InstanceID/JobID. A non-nil value means a prior reconcile already submitted or
// adopted a create that the informer cache may not yet reflect — the caller must
// NOT submit another (would create a duplicate ECS instance).
func (r *OTCMachineReconciler) pendingCreate(ctx context.Context, key client.ObjectKey) (instanceID, jobID *string, err error) {
	fresh := &infrav1.OTCMachine{}
	if err := r.APIReader.Get(ctx, key, fresh); err != nil {
		return nil, nil, fmt.Errorf("uncached re-read before instance create: %w", err)
	}
	return fresh.Status.InstanceID, fresh.Status.JobID, nil
}

// markFailed records a terminal, unrecoverable failure on the OTCMachine. CAPI
// core propagates FailureReason/FailureMessage to Machine.status; MachineSet
// (workers) and KCP (control plane) then delete and replace the machine. The
// caller returns the result with no requeue — there is nothing left to retry on
// this instance. Persists immediately via the scope's patch helper (whose
// baseline re-arms after every patch), so the failure is durable even if the
// deferred Close never runs.
func (r *OTCMachineReconciler) markFailed(ctx context.Context, machineScope *scope.MachineScope, reason infrav1.MachineStatusError, message string) error {
	log := ctrl.LoggerFrom(ctx)
	otcMachine := machineScope.OTCMachine
	otcMachine.Status.FailureReason = &reason
	otcMachine.Status.FailureMessage = &message
	setInstanceReadyCondition(otcMachine, metav1.ConditionFalse, string(reason), message)
	if err := machineScope.PatchObject(ctx); err != nil {
		return fmt.Errorf("failed to patch terminal failure status: %w", err)
	}
	log.Info("OTCMachine entered terminal failure; CAPI will replace it",
		"machine", client.ObjectKeyFromObject(otcMachine), "reason", reason, "message", message)
	r.Recorder.Eventf(otcMachine, corev1.EventTypeWarning, "InstanceFailed", "%s: %s", reason, message)
	return nil
}

// validateMachineNetworkRefs checks that a machine's explicitly-set Subnet and
// SecurityGroups belong to the cluster network. Returns nil when the refs are
// empty or when the network status is not yet populated (still reconciling), so
// it never blocks a machine while the cluster's network is still being built.
func validateMachineNetworkRefs(spec infrav1.OTCMachineSpec, net infrav1.NetworkStatus) error {
	if spec.Subnet != nil && len(net.Subnets) > 0 {
		found := false
		for _, s := range net.Subnets {
			if s.ID == spec.Subnet.ID {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("spec.subnet %q is not a subnet of the owning cluster", spec.Subnet.ID)
		}
	}
	if len(spec.SecurityGroups) > 0 && len(net.SecurityGroups) > 0 {
		valid := make(map[string]bool, len(net.SecurityGroups))
		for _, g := range net.SecurityGroups {
			valid[g.ID] = true
		}
		for _, want := range spec.SecurityGroups {
			if !valid[want.ID] {
				return fmt.Errorf("spec.securityGroups entry %q is not a security group of the owning cluster", want.ID)
			}
		}
	}
	return nil
}

func toMachineAddresses(ips []string) []infrav1.MachineAddress {
	addrs := make([]infrav1.MachineAddress, 0, len(ips))
	for _, ip := range ips {
		addrs = append(addrs, infrav1.MachineAddress{
			Type:    infrav1.MachineAddressInternalIP,
			Address: ip,
		})
	}
	return addrs
}

// resolveKeyPairName picks the keypair injected into a machine: the
// user-provided OTCCluster.spec.sshKeyName (BYO — the cluster controller
// then neither generates a keypair nor writes the private-key Secret) wins
// over the generated per-cluster name.
func resolveKeyPairName(namespace, clusterName string, otcCluster *infrav1.OTCCluster) string {
	if otcCluster.Spec.SSHKeyName != nil {
		return *otcCluster.Spec.SSHKeyName
	}
	return compute.KeyPairName(namespace, clusterName)
}

// errInvalidBootstrapFormat is the sentinel submitCreate matches to withhold
// the ECS create (condition + Warning event, no requeue) instead of retrying
// a create that would boot a node that never joins.
var errInvalidBootstrapFormat = errors.New("unsupported bootstrap data format")

func (r *OTCMachineReconciler) fetchBootstrapData(ctx context.Context, secretName, namespace string) (string, error) {
	secret := &corev1.Secret{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: secretName}, secret); err != nil {
		return "", fmt.Errorf("failed to get bootstrap secret %s/%s: %w", namespace, secretName, err)
	}
	// CAPI bootstrap contract: the Secret may carry an optional "format" key
	// (kubeadm bootstrap emits "cloud-config", or "ignition" with the Ignition
	// feature gate; absent means cloud-config). ECS user_data is raw
	// pass-through, so any other format must fail fast at the controller.
	if f, ok := secret.Data["format"]; ok {
		if format := string(f); format != "" && format != "cloud-config" && format != "ignition" {
			return "", fmt.Errorf("%w %q in bootstrap secret %s/%s (supported: cloud-config, ignition)",
				errInvalidBootstrapFormat, format, namespace, secretName)
		}
	}
	data, ok := secret.Data["value"]
	if !ok {
		return "", fmt.Errorf("bootstrap secret %s/%s has no 'value' key", namespace, secretName)
	}
	return string(data), nil
}

// SetupWithManager sets up the controller with the Manager. options carries
// operator tuning (MaxConcurrentReconciles via --otcmachine-concurrency,
// default 5 — high enough that a KCP rollout or MachineDeployment scale-up
// submits creates concurrently). The global event filter honors the CAPI
// watch-filter label (--watch-filter).
func (r *OTCMachineReconciler) SetupWithManager(mgr ctrl.Manager, options controller.Options) error {
	log := ctrl.LoggerFrom(context.Background())
	clusterToOTCMachines, err := util.ClusterToTypedObjectsMapper(mgr.GetClient(), &infrav1.OTCMachineList{}, mgr.GetScheme())
	if err != nil {
		return fmt.Errorf("failed to create Cluster-to-OTCMachines mapper: %w", err)
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrav1.OTCMachine{}).
		WithOptions(options).
		WithEventFilter(predicates.ResourceNotPausedAndHasFilterLabel(mgr.GetScheme(), log, r.WatchFilterValue)).
		// Watch the owner Machine so bootstrap-data readiness
		// (Spec.Bootstrap.DataSecretName), the assigned FailureDomain, and
		// providerID propagation trigger an immediate reconcile instead of
		// waiting for the next periodic requeue.
		Watches(
			&clusterv1.Machine{},
			handler.EnqueueRequestsFromMapFunc(
				util.MachineToInfrastructureMapFunc(infrav1.GroupVersion.WithKind("OTCMachine")),
			),
		).
		// Watch the owner Cluster: machines waiting on Cluster unpause or on
		// InfrastructureReady are re-enqueued the moment either flips, instead
		// of waiting for the periodic resync.
		Watches(
			&clusterv1.Cluster{},
			handler.EnqueueRequestsFromMapFunc(clusterToOTCMachines),
			builder.WithPredicates(predicates.ClusterPausedTransitionsOrInfrastructureProvisioned(mgr.GetScheme(), log)),
		).
		Named("otcmachine").
		Complete(r)
}
