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
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/cluster-api/util/kubeconfig"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/services/networking"
)

// addonConfig describes one workload-cluster cloud.conf writer (CCM, CSI).
// The whole write choreography lives once in reconcileAddonConfig; a
// descriptor contributes only what genuinely differs per addon — its gate
// label, condition, target Secret, and how to build the conf content.
type addonConfig struct {
	// name is the lowercase error/JSON prefix ("ccm"); logName the
	// human-facing spelling ("CCM").
	name    string
	logName string
	// labelKey/labelValue gate the writer: only Clusters carrying this label
	// (the same one the addon's ClusterResourceSet selects on) get a
	// cloud.conf written into them.
	labelKey   string
	labelValue string
	// conditionType records progress/success on the OTCCluster.
	conditionType string
	// secretName/secretNamespace is where the addon mounts cloud.conf from.
	secretName      string
	secretNamespace string
	// eventReason for the success Event ("CCMConfigWritten").
	eventReason string
	// revision points at the Status field holding the credentials-Secret
	// resourceVersion of the last successful write (the rotation re-sync
	// gate).
	revision func(*infrav1.OTCClusterStatus) *string
	// buildConf gathers the addon's inputs and renders cloud.conf. The
	// returned string embeds credentials — never log it, wrap it into
	// errors, or write it into events/conditions.
	buildConf func(clusterScope *scope.ClusterScope, credsSecret *corev1.Secret) (string, error)
}

// reconcileAddonConfig writes one addon's cloud.conf Secret into the workload
// cluster. Runs after the infrastructure is Ready. Returns requeue=true while
// the workload API server is not yet reachable (normal during control-plane
// boot); real input errors (missing credentials, subnet, neutron lookup
// failure) are returned as errors. Success is recorded in the addon's
// condition plus the credentials Secret's resourceVersion; the step is a
// no-op only while both still match, so a credential rotation (new
// resourceVersion, reconciled immediately via the Secret watch) re-renders
// the workload Secret.
func (r *OTCClusterReconciler) reconcileAddonConfig(
	ctx context.Context, clusterScope *scope.ClusterScope, cfg addonConfig,
) (bool, error) {
	log := ctrl.LoggerFrom(ctx)
	otcCluster := clusterScope.OTCCluster
	if clusterScope.Cluster.Labels[cfg.labelKey] != cfg.labelValue {
		return false, nil
	}
	credsSecret, err := credentialsSecretFor(ctx, clusterScope.Client, clusterScope.OTCCluster)
	if err != nil {
		return false, fmt.Errorf("%s config: %w", cfg.name, err)
	}
	if c := apimeta.FindStatusCondition(otcCluster.Status.Conditions, cfg.conditionType); c != nil && c.Status == metav1.ConditionTrue &&
		*cfg.revision(&otcCluster.Status) == credsSecret.ResourceVersion {
		return false, nil
	}

	conf, err := cfg.buildConf(clusterScope, credsSecret)
	if err != nil {
		return false, err
	}

	wc, err := r.workloadClient(ctx, clusterScope)
	if err != nil {
		// Kubeconfig not yet published or API server still booting — normal
		// early in the cluster's life. Requeue; static message only.
		setClusterCondition(otcCluster, cfg.conditionType, metav1.ConditionFalse,
			infrav1.ReasonProvisioning, "waiting for the workload cluster API server")
		log.V(2).Info("Addon config: workload cluster not reachable yet, requeueing",
			"addon", cfg.name, "cluster", clusterScope.Name())
		return true, nil
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: cfg.secretName, Namespace: cfg.secretNamespace},
	}
	if _, err := controllerutil.CreateOrUpdate(ctx, wc, secret, func() error {
		secret.Data = map[string][]byte{"cloud.conf": []byte(conf)}
		return nil
	}); err != nil {
		// Transient write failure (API flapping during boot) — same handling
		// as unreachable. NEVER wrap err into the condition (it could echo
		// request bodies); static message + log without the error body.
		setClusterCondition(otcCluster, cfg.conditionType, metav1.ConditionFalse,
			infrav1.ReasonProvisioning, "writing cloud.conf to the workload cluster failed; retrying")
		log.V(2).Info("Addon config: secret write failed, requeueing",
			"addon", cfg.name, "cluster", clusterScope.Name())
		return true, nil
	}

	*cfg.revision(&otcCluster.Status) = credsSecret.ResourceVersion
	setClusterCondition(otcCluster, cfg.conditionType, metav1.ConditionTrue,
		infrav1.ReasonReconciled, "")
	r.Recorder.Eventf(otcCluster, corev1.EventTypeNormal, cfg.eventReason,
		"cloud.conf written to %s/%s in the workload cluster", cfg.secretNamespace, cfg.secretName)
	log.Info("Addon config written to workload cluster",
		"addon", cfg.name, "cluster", clusterScope.Name())
	return false, nil
}

// addonConfigTail runs every addon-config writer and turns their combined
// outcome into the ctrl.Result/error pair reconcileNormal returns as its
// final step. Each addon is independently gated by its own Cluster label, and
// the writers are independent: one addon's error never skips another's write
// — all always run, their errors are joined, and if none errors, any one
// requesting a requeue wins.
func (r *OTCClusterReconciler) addonConfigTail(
	ctx context.Context, clusterScope *scope.ClusterScope,
) (ctrl.Result, error) {
	log := ctrl.LoggerFrom(ctx)
	var errs []error
	requeue := false
	for _, cfg := range []addonConfig{r.ccmAddon(), r.csiAddon()} {
		rq, err := r.reconcileAddonConfig(ctx, clusterScope, cfg)
		if err != nil {
			log.Error(err, "Failed to reconcile addon config",
				"addon", cfg.name, "cluster", clusterScope.Name())
			setClusterCondition(clusterScope.OTCCluster, cfg.conditionType, metav1.ConditionFalse,
				infrav1.ReasonReconcileFailed, "gathering "+cfg.logName+" config inputs failed")
			errs = append(errs, err)
		}
		requeue = requeue || rq
	}
	if len(errs) > 0 {
		return ctrl.Result{}, fmt.Errorf("failed to reconcile addon config: %w", errors.Join(errs...))
	}
	if requeue {
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}
	return ctrl.Result{}, nil
}

// credentialsSecretFor reads the OTCCluster's identityRef Secret from the
// management cluster — the controller's one spelling of that read, shared by
// the addon writers (which need AK/SK plus the resourceVersion for the
// rotation-driven re-sync gate) and the credentials-Secret finalizer. Errors
// are static text + resource names — never credential values.
func credentialsSecretFor(ctx context.Context, c client.Client, otcCluster *infrav1.OTCCluster) (*corev1.Secret, error) {
	secretKey, ok := scope.IdentitySecretKey(otcCluster)
	if !ok {
		return nil, errors.New("no identityRef on the OTCCluster")
	}
	credsSecret := &corev1.Secret{}
	if err := c.Get(ctx, secretKey, credsSecret); err != nil {
		return nil, fmt.Errorf("reading credentials secret %s: %w", secretKey, err)
	}
	return credsSecret, nil
}

// workloadClient returns a client for the workload cluster, honoring the
// test seam (r.workloadClientFor).
func (r *OTCClusterReconciler) workloadClient(ctx context.Context, clusterScope *scope.ClusterScope) (client.Client, error) {
	if r.workloadClientFor != nil {
		return r.workloadClientFor(ctx, clusterScope)
	}
	return defaultWorkloadClientFor(ctx, clusterScope)
}

// neutronIDs resolves the neutron network/subnet IDs for a VPC subnet,
// honoring the test seam (r.neutronIDsFor).
func (r *OTCClusterReconciler) neutronIDs(clusterScope *scope.ClusterScope, vpcID, subnetID string) (string, string, error) {
	if r.neutronIDsFor != nil {
		return r.neutronIDsFor(clusterScope, vpcID, subnetID)
	}
	return networking.GetSubnetNeutronIDs(clusterScope.OTCClient, vpcID, subnetID)
}

// defaultWorkloadClientFor builds a client from the standard CAPI
// <cluster>-kubeconfig Secret.
func defaultWorkloadClientFor(ctx context.Context, clusterScope *scope.ClusterScope) (client.Client, error) {
	data, err := kubeconfig.FromSecret(ctx, clusterScope.Client, client.ObjectKey{
		Namespace: clusterScope.Cluster.Namespace, Name: clusterScope.Cluster.Name,
	})
	if err != nil {
		return nil, err
	}
	restCfg, err := clientcmd.RESTConfigFromKubeConfig(data)
	if err != nil {
		return nil, err
	}
	return client.New(restCfg, client.Options{})
}
