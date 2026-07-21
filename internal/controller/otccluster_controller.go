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

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/klog/v2"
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
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/services/networking"
	"sigs.k8s.io/cluster-api/util"
	"sigs.k8s.io/cluster-api/util/annotations"
	"sigs.k8s.io/cluster-api/util/predicates"
)

const otcClusterFinalizer = "otccluster.infrastructure.cluster.x-k8s.io"

// credentialsSecretFinalizer protects the referenced credentials Secret while
// any OTCCluster uses it. Without it, `kubectl delete namespace` removes the
// Secret before the OTCCluster, and teardown deadlocks with no credentials to
// delete the cloud resources. Removed by the last referencing cluster's
// reconcileDelete.
const credentialsSecretFinalizer = "otccluster.infrastructure.cluster.x-k8s.io/credentials"

// OTCClusterReconciler reconciles an OTCCluster object
type OTCClusterReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder

	// WatchFilterValue is the CAPI watch-filter label value (--watch-filter):
	// when non-empty, only resources labeled with it are reconciled.
	WatchFilterValue string

	// workloadClientFor builds a client for the workload cluster (from the
	// <cluster>-kubeconfig Secret). Overridable in tests; nil = default.
	workloadClientFor func(ctx context.Context, clusterScope *scope.ClusterScope) (client.Client, error)
	// neutronIDsFor resolves the neutron network/subnet IDs for the CCM
	// cloud.conf (ccmconfig.go, its only consumer). Overridable in tests;
	// nil = networking.GetSubnetNeutronIDs.
	neutronIDsFor func(clusterScope *scope.ClusterScope, vpcID, subnetID string) (string, string, error)
}

// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=otcclusters,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=otcclusters/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=otcclusters/finalizers,verbs=update
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusters,verbs=get;list;watch
// Secrets: every verb below is load-bearing — get/list/watch for the
// credentials Secret (+ its rotation watch) and the bootstrap/kubeconfig
// reads; create/delete for the generated <cluster>-ssh-private-key Secret;
// patch for the credentials-Secret teardown-protection finalizer. `update`
// is deliberately absent (nothing uses it). Reaching peers' read-only
// posture requires dropping the generated-keypair feature (CAPO-style
// sshKeyName) and the credentials finalizer — tracked in ROADMAP M2.
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

func (r *OTCClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)

	// Fetch OTCCluster
	otcCluster := &infrav1.OTCCluster{}
	if err := r.Get(ctx, req.NamespacedName, otcCluster); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// Fetch owner Cluster
	cluster, err := util.GetOwnerCluster(ctx, r.Client, otcCluster.ObjectMeta)
	if err != nil {
		return ctrl.Result{}, err
	}
	if cluster == nil {
		log.Info("Waiting for Cluster Controller to set OwnerRef")
		return ctrl.Result{}, nil
	}

	// Handle paused cluster
	if annotations.IsPaused(cluster, otcCluster) {
		log.Info("Cluster or OTCCluster is paused, skipping reconciliation")
		return ctrl.Result{}, nil
	}

	// Externally managed infrastructure (cluster.x-k8s.io/managed-by annotation,
	// CAPI contract): some external system owns the OTC resources and this
	// controller must not touch them — no create, no teardown, no status
	// writes (the external manager sets spec.controlPlaneEndpoint and
	// status.ready). Checked in-reconcile rather than via a builder
	// predicate so a deletion still gets its finalizer released below (the
	// annotation may have been added mid-life, after our finalizer).
	if annotations.IsExternallyManaged(otcCluster) {
		if !otcCluster.DeletionTimestamp.IsZero() && controllerutil.ContainsFinalizer(otcCluster, otcClusterFinalizer) {
			log.Info("OTCCluster is externally managed; releasing finalizer without cloud teardown")
			controllerutil.RemoveFinalizer(otcCluster, otcClusterFinalizer)
			if err := r.Update(ctx, otcCluster); err != nil {
				return ctrl.Result{}, fmt.Errorf("failed to remove finalizer from externally managed OTCCluster: %w", err)
			}
			return ctrl.Result{}, nil
		}
		log.V(2).Info("OTCCluster is externally managed, skipping reconciliation")
		return ctrl.Result{}, nil
	}

	// Create cluster scope
	clusterScope, err := scope.NewClusterScope(ctx, scope.ClusterScopeParams{
		Client:     r.Client,
		Cluster:    cluster,
		OTCCluster: otcCluster,
	})
	if err != nil {
		// Most commonly a missing/incomplete credentials Secret. Surface the
		// cause as an event; the returned error triggers backoff retry.
		r.Recorder.Eventf(otcCluster, corev1.EventTypeWarning, "CredentialsUnavailable", "%v", err)
		return ctrl.Result{}, fmt.Errorf("failed to create cluster scope: %w", err)
	}

	// Handle deletion
	if !otcCluster.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, clusterScope)
	}

	// Handle normal reconciliation
	return r.reconcileNormal(ctx, clusterScope)
}

func (r *OTCClusterReconciler) reconcileNormal(ctx context.Context, clusterScope *scope.ClusterScope) (res ctrl.Result, reterr error) {
	otcCluster := clusterScope.OTCCluster

	if requeue, err := r.ensureFinalizers(ctx, otcCluster); err != nil {
		return ctrl.Result{}, err
	} else if requeue {
		// The Update above triggers a watch event; no explicit requeue needed
		// (Requeue is deprecated in controller-runtime v0.23).
		return ctrl.Result{}, nil
	}

	// Persist status (including conditions) on EVERY return path — success,
	// requeue, or early error return — so a False condition set just before a
	// stage's error return is durable. Recompute the summary Ready condition
	// from whatever per-resource conditions are present at return time.
	// clusterScope.Close uses patch.Helper, which re-baselines its diff after
	// every clusterScope.PatchObject call below, so it won't clobber the
	// inner sub-reconciler patches issued in between.
	defer func() {
		setReadyCondition(otcCluster)
		if err := clusterScope.Close(ctx); err != nil && reterr == nil {
			res = ctrl.Result{}
			reterr = fmt.Errorf("failed to patch status: %w", err)
		}
	}()

	// Publish failure domains (OTC AZs) so CAPI core copies them up and
	// KCP/MachineDeployment spread machines across them. Independent of the
	// network resources below; persisted by the deferred status patch.
	otcCluster.Status.FailureDomains = buildFailureDomains(otcCluster.Spec.FailureDomains, otcCluster.Spec.Region)

	// Core network stages (VPC → subnets → security groups): each stage's
	// closure does the service call and status-field assignment; the shared
	// error/condition choreography lives once in runNetworkStage.
	if err := runNetworkStage(otcCluster, clusterScope.Name(), "VPC", infrav1.ConditionVPCReady, func() error {
		vpcID, err := networking.ReconcileVPC(clusterScope)
		if err != nil {
			return err
		}
		otcCluster.Status.Network.VPCID = vpcID
		return nil
	}); err != nil {
		return ctrl.Result{}, err
	}

	if err := runNetworkStage(otcCluster, clusterScope.Name(), "subnets", infrav1.ConditionSubnetsReady, func() error {
		subnets, err := networking.ReconcileSubnets(clusterScope, otcCluster.Status.Network.VPCID)
		if err != nil {
			return err
		}
		otcCluster.Status.Network.Subnets = subnets
		return nil
	}); err != nil {
		return ctrl.Result{}, err
	}

	if err := runNetworkStage(otcCluster, clusterScope.Name(), "security groups", infrav1.ConditionSecurityGroupsReady, func() error {
		securityGroups, err := networking.ReconcileSecurityGroups(clusterScope)
		if err != nil {
			return err
		}
		otcCluster.Status.Network.SecurityGroups = securityGroups
		return nil
	}); err != nil {
		return ctrl.Result{}, err
	}

	// Persist core network status (VPC, subnets, SGs) before any sub-step that
	// calls r.Status().Patch independently. Status patches replace the local
	// object with the server response; if VPCID was never on the server it would
	// be wiped from memory, causing "VPC not yet reconciled" errors inside
	// reconcileNATGateway and similar functions.
	if err := clusterScope.PatchObject(ctx); err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to patch core network status: %w", err)
	}

	// Reconcile SSH keypair for this cluster — unless the user brings their
	// own via spec.sshKeyName (then nothing is generated and no private-key
	// Secret is written; existence is checked implicitly at machine create).
	if otcCluster.Spec.SSHKeyName == nil {
		if _, err := compute.ReconcileKeyPair(ctx, clusterScope); err != nil {
			klog.ErrorS(err, "Failed to reconcile keypair", "cluster", clusterScope.Name())
			return ctrl.Result{}, fmt.Errorf("failed to reconcile keypair: %w", err)
		}
	}

	// networkSvc orchestrates the control-plane FIP and NAT gateway egress —
	// implemented in pkg/cloud/services/networking so that multi-step,
	// status-persisting orchestration is unit-testable without a live
	// envtest reconcile loop.
	networkSvc := networking.NewService(clusterScope, r.Recorder)

	// Reconcile control plane Elastic IP. Persists status.FIP immediately
	// to prevent duplicate allocation on watch-triggered re-reconciles.
	if err := networkSvc.ReconcileControlPlaneFIP(ctx); err != nil {
		klog.ErrorS(err, "Failed to reconcile control plane EIP", "cluster", clusterScope.Name())
		return ctrl.Result{}, fmt.Errorf("failed to reconcile control plane EIP: %w", err)
	}

	lbRes, lbStop, lbErr := applyControlPlaneLBOutcome(otcCluster, networkSvc.ReconcileControlPlaneLB(ctx))
	if lbStop {
		return lbRes, lbErr
	}

	// Reconcile cluster-scoped NAT egress (gateway + dedicated EIP + SNAT rule).
	// Each step persists status immediately, like reconcileControlPlaneFIP.
	// Spec.Network.SkipNATGateway turns this off for dev/test (workers use
	// per-machine FIPs instead of shared NAT egress).
	if otcCluster.Spec.Network.SkipNATGateway {
		klog.InfoS("NAT gateway reconcile skipped per Spec.Network.SkipNATGateway", "cluster", clusterScope.Name())
	} else if err := networkSvc.ReconcileNATGateway(ctx); err != nil {
		// NAT gateway provisioning is async (~30-90s). Quiet requeue while
		// waiting for ACTIVE instead of an exponential-backoff error retry.
		if rl, ok := networking.AsRetryLater(err); ok {
			klog.InfoS("NAT gateway not yet ACTIVE, requeueing", "cluster", clusterScope.Name())
			setClusterCondition(otcCluster, infrav1.ConditionNATGatewayReady, metav1.ConditionFalse, infrav1.ReasonProvisioning, rl.Msg)
			return ctrl.Result{RequeueAfter: rl.After}, nil
		}
		// Definitive failure (ERROR / stuck >10m). setNATGatewayTimeoutCondition
		// already set NATGatewayReady=False(ProvisioningTimeout); stop reconciling
		// NAT, leave Status.Ready=false. Operator deletes the OTCCluster to retry.
		if errors.Is(err, networking.ErrNATGatewayTimedOut) {
			markClusterFailed(otcCluster, fmt.Sprintf(
				"NAT gateway provisioning timed out (stuck >%s); delete the OTCCluster to retry",
				networking.NATProvisioningTimeout))
			return ctrl.Result{}, nil
		}
		klog.ErrorS(err, "Failed to reconcile NAT gateway", "cluster", clusterScope.Name())
		setClusterCondition(otcCluster, infrav1.ConditionNATGatewayReady, metav1.ConditionFalse, infrav1.ReasonReconcileFailed, err.Error())
		return ctrl.Result{}, fmt.Errorf("failed to reconcile NAT gateway: %w", err)
	} else {
		setClusterCondition(otcCluster, infrav1.ConditionNATGatewayReady, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
	}

	// CAPI contract: write the control-plane endpoint to InfraCluster.Spec
	// (the Cluster controller copies from there into Cluster.Spec). Skip if the
	// operator already set it (e.g. for ELB testing).
	// No apiserver certSAN patching is needed: kubeadm automatically includes
	// ClusterConfiguration.controlPlaneEndpoint (which KCP populates from
	// Cluster.spec.controlPlaneEndpoint, i.e. this value) in the serving-cert
	// SANs — live-verified 2026-07-07, see
	// docs/design/2026-07-07-section5-refactor-design.md.
	if otcCluster.Spec.ControlPlaneEndpoint.Host == "" && otcCluster.Status.Network.ControlPlaneFIP != nil {
		otcCluster.Spec.ControlPlaneEndpoint = infrav1.APIEndpoint{
			Host: otcCluster.Status.Network.ControlPlaneFIP.Address,
			Port: 6443,
		}
		if err := clusterScope.PatchObject(ctx); err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to patch spec.controlPlaneEndpoint: %w", err)
		}
	}

	// Flip Ready once the endpoint is published (the contract reads the
	// endpoint from spec; status does not duplicate it).
	if otcCluster.Spec.ControlPlaneEndpoint.Host != "" {
		if !otcCluster.Status.Ready {
			r.Recorder.Eventf(otcCluster, corev1.EventTypeNormal, "InfrastructureReady",
				"OTCCluster infrastructure ready; control-plane endpoint %s", otcCluster.Spec.ControlPlaneEndpoint.Host)
		}
		otcCluster.Status.Ready = true
		klog.InfoS("OTCCluster infrastructure ready", "cluster", clusterScope.Name(),
			"endpoint", otcCluster.Spec.ControlPlaneEndpoint.Host)
	}

	// Addon config: for ccm=otc / csi=otc clusters, write each addon's
	// cloud.conf into the workload cluster once it is reachable. Never
	// blocks Ready. This is the last stage, so its result is
	// reconcileNormal's final return value (status, including the summary
	// Ready condition, is persisted by the deferred patch registered at the
	// top of this function either way).
	return r.addonConfigTail(ctx, clusterScope)
}

// applyControlPlaneLBOutcome maps ReconcileControlPlaneLB's outcome onto the
// reconcile contract and the ControlPlaneLoadBalancerReady condition.
// stop=true means reconcileNormal must return (res, err) immediately.
// Outcomes, top to bottom:
//  1. Timed-out sentinel — definitive failure. Handled FIRST because the
//     service already set ControlPlaneLoadBalancerReady=False(ProvisioningTimeout)
//     and the condition switch below would overwrite it (its default branch
//     would flip it to True/Reconciled). Stop reconciling clean, leave
//     Status.Ready=false; operator deletes the OTCCluster to retry.
//  2. RetryLater — still provisioning: requeue + Provisioning condition.
//  3. Any other error — ReconcileFailed condition, propagate.
//  4. nil — condition True, continue.
func applyControlPlaneLBOutcome(otcCluster *infrav1.OTCCluster, svcErr error) (ctrl.Result, bool, error) {
	if errors.Is(svcErr, networking.ErrLoadBalancerTimedOut) {
		markClusterFailed(otcCluster, fmt.Sprintf(
			"control-plane load balancer provisioning timed out (stuck >%s); delete the OTCCluster to retry",
			networking.LBProvisioningTimeout))
		return ctrl.Result{}, true, nil
	}
	var lbRes ctrl.Result
	var lbErr error
	if rl, ok := networking.AsRetryLater(svcErr); ok {
		lbRes = ctrl.Result{RequeueAfter: rl.After}
	} else {
		lbErr = svcErr
	}
	if controlPlaneLBEnabled(otcCluster) {
		switch {
		case lbErr != nil:
			setClusterCondition(otcCluster, infrav1.ConditionControlPlaneLoadBalancerReady, metav1.ConditionFalse, infrav1.ReasonReconcileFailed, lbErr.Error())
		case !lbRes.IsZero():
			setClusterCondition(otcCluster, infrav1.ConditionControlPlaneLoadBalancerReady, metav1.ConditionFalse, infrav1.ReasonProvisioning, "control-plane load balancer provisioning")
		default:
			setClusterCondition(otcCluster, infrav1.ConditionControlPlaneLoadBalancerReady, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
		}
	}
	return lbRes, lbErr != nil || !lbRes.IsZero(), lbErr
}

// runNetworkStage executes one core-network stage (VPC/subnets/security
// groups): fn does the service call and the status-field assignment; the
// error/condition choreography — log, False(ReconcileFailed) condition,
// wrapped error on failure; True(Reconciled) condition on success — lives
// here exactly once.
func runNetworkStage(otcCluster *infrav1.OTCCluster, clusterName, name, condType string, fn func() error) error {
	if err := fn(); err != nil {
		klog.ErrorS(err, "Failed to reconcile "+name, "cluster", clusterName)
		setClusterCondition(otcCluster, condType, metav1.ConditionFalse, infrav1.ReasonReconcileFailed, err.Error())
		return fmt.Errorf("failed to reconcile %s: %w", name, err)
	}
	setClusterCondition(otcCluster, condType, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
	return nil
}

// markClusterFailed records a terminal provisioning failure in the CAPI
// failure fields so core CAPI and its tooling see the cluster as failed
// instead of provisioning-forever. Set-once: the first recorded cause wins.
// The scope's deferred status patch persists the fields.
func markClusterFailed(otcCluster *infrav1.OTCCluster, message string) {
	if otcCluster.Status.FailureReason != nil {
		return
	}
	reason := infrav1.CreateClusterError
	otcCluster.Status.FailureReason = &reason
	otcCluster.Status.FailureMessage = &message
}

// buildFailureDomains turns the configured AZ list into the CAPI failure-domain
// map published on OTCCluster.Status.FailureDomains. Every AZ is marked
// control-plane-suitable. When spec is empty, a single domain "<region>-01" is
// returned (preserves the prior single-AZ, no-spread behaviour); region falls
// back to "eu-de" when unset.
func buildFailureDomains(spec []string, region string) map[string]infrav1.FailureDomain {
	azs := spec
	if len(azs) == 0 {
		if region == "" {
			region = "eu-de"
		}
		azs = []string{region + "-01"}
	}
	cpTrue := true
	domains := make(map[string]infrav1.FailureDomain, len(azs))
	for _, az := range azs {
		if az == "" {
			continue
		}
		domains[az] = infrav1.FailureDomain{ControlPlane: &cpTrue}
	}
	return domains
}

func (r *OTCClusterReconciler) reconcileDelete(ctx context.Context, clusterScope *scope.ClusterScope) (ctrl.Result, error) {
	otcCluster := clusterScope.OTCCluster

	klog.InfoS("Deleting OTCCluster", "cluster", clusterScope.Name())

	// Best-effort: delete the ECS anti-affinity server groups created for this
	// cluster's pools. CAPI deletes Machines (and their ECS instances) before
	// the InfraCluster, so the groups are empty by now; a leaked empty group is
	// non-billable, so log-and-continue like the other orphan-tolerant steps.
	// Uses the CAPI namespace + Cluster.Name, matching ServerGroupNameForMachine.
	if err := compute.DeleteServerGroupsForCluster(clusterScope.OTCClient, clusterScope.Namespace(), clusterScope.Cluster.Name); err != nil {
		klog.ErrorS(err, "Failed to delete anti-affinity server groups, continuing", "cluster", clusterScope.Name())
	}

	// networkSvc orchestrates the cloud-networking teardown (security groups,
	// NAT egress, control-plane LB, subnets, control-plane EIP, VPC) —
	// implemented in pkg/cloud/services/networking alongside the create-side
	// orchestration in reconcileNormal.
	networkSvc := networking.NewService(clusterScope, r.Recorder)
	if err := networkSvc.DeleteNetwork(ctx); err != nil {
		if rl, ok := networking.AsRetryLater(err); ok {
			return ctrl.Result{RequeueAfter: rl.After}, nil
		}
		return ctrl.Result{}, err
	}

	// Delete SSH keypair and its backing Secret. Non-fatal: don't block cluster
	// deletion on these. Both must go so a future cluster of the same name
	// regenerates cleanly instead of tripping stale-keypair detection.
	// A user-provided spec.sshKeyName keypair is NOT ours to delete (the
	// generated Secret never existed for it either).
	if clusterScope.OTCCluster.Spec.SSHKeyName == nil {
		if err := compute.DeleteKeyPairAndSecret(ctx, clusterScope); err != nil {
			klog.ErrorS(err, "Failed to delete keypair/SSH secret, continuing", "cluster", clusterScope.Name())
		}
	}

	// Cloud teardown is done — release the credentials Secret (unless another
	// OTCCluster still references it), then drop our own finalizer.
	if err := r.releaseCredentialsSecretFinalizer(ctx, otcCluster); err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to release credentials secret: %w", err)
	}

	controllerutil.RemoveFinalizer(otcCluster, otcClusterFinalizer)
	if err := r.Update(ctx, otcCluster); err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to remove finalizer: %w", err)
	}

	klog.InfoS("OTCCluster deleted", "cluster", clusterScope.Name())
	return ctrl.Result{}, nil
}

// ensureFinalizers adds the OTCCluster's own finalizer (requeueing on first
// add) and then protects the referenced credentials Secret for the lifetime of
// this cluster (see credentialsSecretFinalizer) — before any cloud resource
// exists, so teardown can never be left without credentials.
func (r *OTCClusterReconciler) ensureFinalizers(ctx context.Context, otcCluster *infrav1.OTCCluster) (requeue bool, err error) {
	if !controllerutil.ContainsFinalizer(otcCluster, otcClusterFinalizer) {
		controllerutil.AddFinalizer(otcCluster, otcClusterFinalizer)
		if err := r.Update(ctx, otcCluster); err != nil {
			return false, fmt.Errorf("failed to add finalizer: %w", err)
		}
		return true, nil
	}
	if err := r.ensureCredentialsSecretFinalizer(ctx, otcCluster); err != nil {
		return false, fmt.Errorf("failed to protect credentials secret: %w", err)
	}
	return false, nil
}

// ensureCredentialsSecretFinalizer adds credentialsSecretFinalizer to the
// Secret referenced by the cluster's identityRef. Idempotent; no-op without an
// identityRef.
func (r *OTCClusterReconciler) ensureCredentialsSecretFinalizer(ctx context.Context, otcCluster *infrav1.OTCCluster) error {
	key, ok := scope.IdentitySecretKey(otcCluster)
	if !ok {
		return nil
	}
	secret := &corev1.Secret{}
	if err := r.Get(ctx, key, secret); err != nil {
		return fmt.Errorf("failed to get credentials secret %s: %w", key, err)
	}
	if controllerutil.ContainsFinalizer(secret, credentialsSecretFinalizer) {
		return nil
	}
	base := secret.DeepCopy()
	controllerutil.AddFinalizer(secret, credentialsSecretFinalizer)
	if err := r.Patch(ctx, secret, client.MergeFrom(base)); err != nil {
		return fmt.Errorf("failed to add finalizer to credentials secret %s: %w", key, err)
	}
	klog.InfoS("Protected credentials secret with finalizer", "secret", key.String(), "cluster", otcCluster.Name)
	return nil
}

// releaseCredentialsSecretFinalizer removes credentialsSecretFinalizer from
// the referenced Secret — but only when no OTHER OTCCluster still references
// it (clusters may share one credentials Secret). Tolerates an already-deleted
// Secret.
func (r *OTCClusterReconciler) releaseCredentialsSecretFinalizer(ctx context.Context, otcCluster *infrav1.OTCCluster) error {
	key, ok := scope.IdentitySecretKey(otcCluster)
	if !ok {
		return nil
	}
	refs, err := r.otcClustersReferencingSecret(ctx, key)
	if err != nil {
		return fmt.Errorf("failed to list OTCClusters referencing credentials secret: %w", err)
	}
	self := client.ObjectKeyFromObject(otcCluster)
	for _, ref := range refs {
		if ref == self {
			continue
		}
		klog.InfoS("Credentials secret still referenced by another OTCCluster; keeping finalizer",
			"secret", key.String(), "referencedBy", ref.String())
		return nil
	}
	secret := &corev1.Secret{}
	if err := r.Get(ctx, key, secret); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !controllerutil.ContainsFinalizer(secret, credentialsSecretFinalizer) {
		return nil
	}
	base := secret.DeepCopy()
	controllerutil.RemoveFinalizer(secret, credentialsSecretFinalizer)
	if err := r.Patch(ctx, secret, client.MergeFrom(base)); err != nil {
		return fmt.Errorf("failed to remove finalizer from credentials secret %s: %w", key, err)
	}
	klog.InfoS("Released credentials secret finalizer", "secret", key.String(), "cluster", otcCluster.Name)
	return nil
}

// SetupWithManager sets up the controller with the Manager. options carries
// operator tuning (MaxConcurrentReconciles via --otccluster-concurrency).
// The global event filter honors the CAPI watch-filter label: with
// --watch-filter set, only labeled resources are reconciled — including the
// watched credentials Secret, which must carry the label too or rotation
// loses its immediate re-reconcile (see the flag help in cmd/main.go).
func (r *OTCClusterReconciler) SetupWithManager(mgr ctrl.Manager, options controller.Options) error {
	ctx := context.Background()
	log := ctrl.LoggerFrom(ctx)
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrav1.OTCCluster{}).
		WithOptions(options).
		WithEventFilter(predicates.ResourceNotPausedAndHasFilterLabel(mgr.GetScheme(), log, r.WatchFilterValue)).
		// Watch the owner Cluster so we reconcile immediately when the core
		// controller sets the ownerRef / unpauses, instead of waiting for a
		// periodic requeue (the "Waiting for Cluster Controller to set OwnerRef"
		// loop).
		Watches(
			&clusterv1.Cluster{},
			handler.EnqueueRequestsFromMapFunc(
				util.ClusterToInfrastructureMapFunc(ctx, infrav1.GroupVersion.WithKind("OTCCluster"), mgr.GetClient(), &infrav1.OTCCluster{}),
			),
			builder.WithPredicates(predicates.ClusterUnpaused(mgr.GetScheme(), log)),
		).
		// Watch the referenced credentials Secret so rotation (a Secret update)
		// triggers an immediate reconcile instead of waiting for the periodic
		// requeue. The mapper filters to only the OTCClusters that reference the
		// changed Secret, so unrelated Secret churn enqueues nothing.
		Watches(
			&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.secretToOTCClusters),
		).
		Named("otccluster").
		Complete(r)
}

// secretToOTCClusters enqueues every OTCCluster whose IdentityRef points at the
// given Secret (same-namespace by definition). Returns nil for non-Secret
// objects or on list error (a transient miss is recovered by the periodic requeue).
func (r *OTCClusterReconciler) secretToOTCClusters(ctx context.Context, obj client.Object) []ctrl.Request {
	secret, ok := obj.(*corev1.Secret)
	if !ok {
		return nil
	}
	refs, err := r.otcClustersReferencingSecret(ctx, client.ObjectKeyFromObject(secret))
	if err != nil {
		return nil
	}
	reqs := make([]ctrl.Request, 0, len(refs))
	for _, ref := range refs {
		reqs = append(reqs, ctrl.Request{NamespacedName: ref})
	}
	return reqs
}

// otcClustersReferencingSecret returns the keys of every OTCCluster whose
// identityRef resolves to the given Secret. The one spelling of "does this
// OTCCluster reference Secret K" — shared by the credentials-Secret watch
// mapper and the finalizer release, so identityRef resolution semantics
// (scope.IdentitySecretKey: same-namespace only) cannot drift between them.
func (r *OTCClusterReconciler) otcClustersReferencingSecret(ctx context.Context, secretKey client.ObjectKey) ([]client.ObjectKey, error) {
	list := &infrav1.OTCClusterList{}
	if err := r.List(ctx, list); err != nil {
		return nil, err
	}
	var refs []client.ObjectKey
	for i := range list.Items {
		c := &list.Items[i]
		if key, ok := scope.IdentitySecretKey(c); ok && key == secretKey {
			refs = append(refs, client.ObjectKeyFromObject(c))
		}
	}
	return refs, nil
}
