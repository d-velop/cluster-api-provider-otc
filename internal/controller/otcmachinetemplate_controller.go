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

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util"
	"sigs.k8s.io/cluster-api/util/predicates"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/services/compute"
)

// OTCMachineTemplateReconciler populates OTCMachineTemplate.Status.Capacity
// from the ECS flavor — CAPI's opt-in infra-machine-template contract that
// lets the cluster-autoscaler scale a MachineDeployment from zero without
// hand-maintained capacity annotations (docs/autoscaling.md).
type OTCMachineTemplateReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// WatchFilterValue is the CAPI watch-filter label value (--watch-filter):
	// when non-empty, only resources labeled with it are reconciled.
	WatchFilterValue string

	// flavorCapacityFor resolves the flavor sizing for the template's owning
	// cluster. Overridable in tests (no OTC credentials there); nil =
	// authenticate via a ClusterScope and query Nova (defaultFlavorCapacity).
	flavorCapacityFor func(ctx context.Context, cluster *clusterv1.Cluster, otcCluster *infrav1.OTCCluster, flavor string) (compute.FlavorCapacity, error)
}

// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=otcmachinetemplates,verbs=get;list;watch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=otcmachinetemplates/status,verbs=get;update;patch

// Reconcile resolves the template's flavor into Status.Capacity once. The
// spec's template is immutable (webhook-enforced), so a set Capacity never
// drifts and short-circuits every later reconcile.
func (r *OTCMachineTemplateReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)
	tmpl := &infrav1.OTCMachineTemplate{}
	if err := r.Get(ctx, req.NamespacedName, tmpl); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !tmpl.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	if len(tmpl.Status.Capacity) > 0 {
		return ctrl.Result{}, nil
	}

	// Credentials come from the owning Cluster's OTCCluster. CAPI core sets
	// the Cluster ownerRef on referenced templates; until then (or for
	// standalone templates) there is nothing to authenticate with — skip
	// without requeue, the ownerRef update event re-enqueues.
	cluster, err := util.GetOwnerCluster(ctx, r.Client, tmpl.ObjectMeta)
	if err != nil {
		return ctrl.Result{}, err
	}
	if cluster == nil {
		log.V(2).Info("OTCMachineTemplate has no owner Cluster yet; skipping capacity resolution",
			"template", client.ObjectKeyFromObject(tmpl))
		return ctrl.Result{}, nil
	}
	if !cluster.Spec.InfrastructureRef.IsDefined() {
		return ctrl.Result{}, nil
	}
	otcCluster := &infrav1.OTCCluster{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: tmpl.Namespace, Name: cluster.Spec.InfrastructureRef.Name}, otcCluster); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	capacity, err := r.flavorCapacity(ctx, cluster, otcCluster, tmpl.Spec.Template.Spec.Flavor)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to resolve capacity for OTCMachineTemplate %s: %w", req.NamespacedName, err)
	}

	tmpl.Status.Capacity = corev1.ResourceList{
		corev1.ResourceCPU:    *resource.NewQuantity(int64(capacity.VCPUs), resource.DecimalSI),
		corev1.ResourceMemory: *resource.NewQuantity(int64(capacity.RAMMiB)*1024*1024, resource.BinarySI),
	}
	if err := r.Status().Update(ctx, tmpl); err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to update OTCMachineTemplate status: %w", err)
	}
	log.Info("OTCMachineTemplate capacity resolved from ECS flavor", "template", client.ObjectKeyFromObject(tmpl),
		"flavor", tmpl.Spec.Template.Spec.Flavor, "cpu", capacity.VCPUs, "memoryMiB", capacity.RAMMiB)
	return ctrl.Result{}, nil
}

// flavorCapacity resolves the flavor sizing, honoring the test seam
// (r.flavorCapacityFor).
func (r *OTCMachineTemplateReconciler) flavorCapacity(
	ctx context.Context, cluster *clusterv1.Cluster, otcCluster *infrav1.OTCCluster, flavor string,
) (compute.FlavorCapacity, error) {
	if r.flavorCapacityFor != nil {
		return r.flavorCapacityFor(ctx, cluster, otcCluster, flavor)
	}
	return defaultFlavorCapacity(ctx, r.Client, cluster, otcCluster, flavor)
}

// defaultFlavorCapacity authenticates against OTC with the owning cluster's
// credentials and reads the flavor from Nova.
func defaultFlavorCapacity(
	ctx context.Context, c client.Client, cluster *clusterv1.Cluster, otcCluster *infrav1.OTCCluster, flavor string,
) (compute.FlavorCapacity, error) {
	clusterScope, err := scope.NewClusterScope(ctx, scope.ClusterScopeParams{
		Client: c, Cluster: cluster, OTCCluster: otcCluster,
	})
	if err != nil {
		return compute.FlavorCapacity{}, fmt.Errorf("failed to create cluster scope: %w", err)
	}
	return compute.GetFlavorCapacity(clusterScope.OTCClient, flavor)
}

// SetupWithManager sets up the controller with the Manager.
func (r *OTCMachineTemplateReconciler) SetupWithManager(mgr ctrl.Manager, options controller.Options) error {
	log := ctrl.LoggerFrom(context.Background())
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrav1.OTCMachineTemplate{}).
		WithOptions(options).
		WithEventFilter(predicates.ResourceNotPausedAndHasFilterLabel(mgr.GetScheme(), log, r.WatchFilterValue)).
		Named("otcmachinetemplate").
		Complete(r)
}
