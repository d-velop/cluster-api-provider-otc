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

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
)

const (
	// csiLabelKey/Value gate the CSI-config writer: only Clusters labeled
	// csi: otc (the same label the static otc-csi ClusterResourceSet selects
	// on) get a cloud.conf written into them.
	csiLabelKey   = "csi"
	csiLabelValue = "otc"

	// csiConfigSecretName/Namespace is where the CSI driver's Controller
	// Deployment mounts cloud.conf from (cloudConfigSecretName in the
	// csi-driver-otc chart). Deliberately NOT ccmConfigSecretName — sharing
	// one Secret between the two charts overwrites the CCM's [LoadBalancer]
	// section (discovered live during csi-driver-otc verification).
	csiConfigSecretName      = "csi-otc-cloud-config"
	csiConfigSecretNamespace = "kube-system"
)

// renderCSICloudConf renders the exact INI csi-driver-otc's ReadConfig parses
// (see that repo's pkg/otc/config.go) — a [Global] section only, no
// [LoadBalancer]: the CSI driver never touches ELB. Its input is exactly the
// parsed credentials Secret (scope.CredentialsFromSecret) — the rendered
// string embeds credentials and must never be logged, wrapped into errors, or
// written into events/conditions.
func renderCSICloudConf(c cloud.Credentials) string {
	return fmt.Sprintf(`[Global]
access-key   = %s
secret-key   = %s
domain-name  = %s
region       = %s
project-name = %s
`, c.AccessKey, c.SecretKey, c.DomainName, c.Region, c.ProjectName)
}

// csiAddon describes the CSI cloud.conf writer; the write choreography lives
// in reconcileAddonConfig. Unlike the CCM, the CSI driver's cloud.conf
// carries only credentials + region — no VPC/subnet/neutron lookups.
func (r *OTCClusterReconciler) csiAddon() addonConfig {
	return addonConfig{
		name:            "csi",
		logName:         "CSI",
		labelKey:        csiLabelKey,
		labelValue:      csiLabelValue,
		conditionType:   infrav1.ConditionCSIConfigReady,
		secretName:      csiConfigSecretName,
		secretNamespace: csiConfigSecretNamespace,
		eventReason:     "CSIConfigWritten",
		revision: func(s *infrav1.OTCClusterStatus) *string {
			return &s.CSIConfigCredentialsRevision
		},
		buildConf: func(clusterScope *scope.ClusterScope, credsSecret *corev1.Secret) (string, error) {
			creds, err := scope.CredentialsFromSecret(credsSecret, clusterScope.OTCCluster.Spec.Region)
			if err != nil {
				return "", fmt.Errorf("csi config: %w", err)
			}
			return renderCSICloudConf(creds), nil
		},
	}
}

// reconcileCSIConfig writes the CSI driver's cloud.conf Secret into the
// workload cluster for Clusters labeled csi: otc. See reconcileAddonConfig
// for the requeue/condition/rotation semantics.
func (r *OTCClusterReconciler) reconcileCSIConfig(
	ctx context.Context, clusterScope *scope.ClusterScope,
) (bool, error) {
	return r.reconcileAddonConfig(ctx, clusterScope, r.csiAddon())
}
