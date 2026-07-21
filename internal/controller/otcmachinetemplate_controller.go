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
	"k8s.io/klog/v2"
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

	// flavorCapacityFor resolves the flavor sizing. Overridable in tests;
	// nil = compute.GetFlavorCapacity against the scope's OTC client.
	flavorCapacityFor func(clusterScope *scope.ClusterScope, flavor string) (compute.FlavorCapacity, error)
}

// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=otcmachinetemplates,verbs=get;list;watch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=otcmachinetemplates/status,verbs=get;update;patch

// Reconcile resolves the template's flavor into Status.Capacity once. The
// spec's template is immutable (webhook-enforced), so a set Capacity never
// drifts and short-circuits every later reconcile.
func (r *OTCMachineTemplateReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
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
		klog.V(2).InfoS("OTCMachineTemplate has no owner Cluster yet; skipping capacity resolution",
			"template", klog.KObj(tmpl))
		return ctrl.Result{}, nil
	}
	if !cluster.Spec.InfrastructureRef.IsDefined() {
		return ctrl.Result{}, nil
	}
	otcCluster := &infrav1.OTCCluster{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: tmpl.Namespace, Name: cluster.Spec.InfrastructureRef.Name}, otcCluster); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	capFor := r.flavorCapacityFor
	if capFor == nil {
		capFor = func(cs *scope.ClusterScope, flavor string) (compute.FlavorCapacity, error) {
			return compute.GetFlavorCapacity(cs.OTCClient, flavor)
		}
	}
	clusterScope, err := scope.NewClusterScope(ctx, scope.ClusterScopeParams{
		Client: r.Client, Cluster: cluster, OTCCluster: otcCluster,
	})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to create cluster scope: %w", err)
	}

	capacity, err := capFor(clusterScope, tmpl.Spec.Template.Spec.Flavor)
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
	klog.InfoS("OTCMachineTemplate capacity resolved from ECS flavor", "template", klog.KObj(tmpl),
		"flavor", tmpl.Spec.Template.Spec.Flavor, "cpu", capacity.VCPUs, "memoryMiB", capacity.RAMMiB)
	return ctrl.Result{}, nil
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
