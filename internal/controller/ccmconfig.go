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

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
)

const (
	ccmDefaultBandwidthMbit = 100

	// ccmLabelKey/Value gate the CCM-config writer: only Clusters labeled
	// ccm: otc (the same label the static otc-ccm ClusterResourceSet selects
	// on) get a cloud.conf written into them.
	ccmLabelKey   = "ccm"
	ccmLabelValue = "otc"

	// ccmConfigSecretName/Namespace is where the CCM DaemonSet mounts
	// cloud.conf from (cloudConfigSecretName in the CCM chart).
	ccmConfigSecretName      = "otc-cloud-config"
	ccmConfigSecretNamespace = "kube-system"
)

// ccmCloudConf holds everything rendered into the CCM's cloud.conf. It
// embeds credentials — values of this type must never be logged, wrapped
// into errors, or written into events/conditions.
type ccmCloudConf struct {
	cloud.Credentials
	SubnetID    string // neutron subnet ID (vip_subnet_cidr_id / member subnet)
	NetworkID   string // neutron network ID (elb_virsubnet_ids)
	ClusterName string
}

// renderCCMCloudConf renders the exact INI the CCM's readConfig parses (see
// cloud-provider-otc pkg/otc/config.go). Key names and the [LoadBalancer]
// section layout are a wire contract — change only in lockstep with the CCM.
func renderCCMCloudConf(c ccmCloudConf) string {
	return fmt.Sprintf(`[Global]
access-key   = %s
secret-key   = %s
domain-name  = %s
region       = %s
project-name = %s

[LoadBalancer]
subnet-id      = %s
network-id     = %s
bandwidth-mbit = %d
cluster-name   = %s
`, c.AccessKey, c.SecretKey, c.DomainName, c.Region, c.ProjectName,
		c.SubnetID, c.NetworkID, ccmDefaultBandwidthMbit, c.ClusterName)
}

// ccmAddon describes the CCM cloud.conf writer; the write choreography lives
// in reconcileAddonConfig.
func (r *OTCClusterReconciler) ccmAddon() addonConfig {
	return addonConfig{
		name:            "ccm",
		logName:         "CCM",
		labelKey:        ccmLabelKey,
		labelValue:      ccmLabelValue,
		conditionType:   infrav1.ConditionCCMConfigReady,
		secretName:      ccmConfigSecretName,
		secretNamespace: ccmConfigSecretNamespace,
		eventReason:     "CCMConfigWritten",
		revision: func(s *infrav1.OTCClusterStatus) *string {
			return &s.CCMConfigCredentialsRevision
		},
		buildConf: func(clusterScope *scope.ClusterScope, credsSecret *corev1.Secret) (string, error) {
			conf, err := r.ccmConfFor(clusterScope, credsSecret)
			if err != nil {
				return "", err
			}
			return renderCCMCloudConf(conf), nil
		},
	}
}

// reconcileCCMConfig writes the CCM's cloud.conf Secret into the workload
// cluster for Clusters labeled ccm: otc. See reconcileAddonConfig for the
// requeue/condition/rotation semantics.
func (r *OTCClusterReconciler) reconcileCCMConfig(
	ctx context.Context, clusterScope *scope.ClusterScope,
) (bool, error) {
	return r.reconcileAddonConfig(ctx, clusterScope, r.ccmAddon())
}

// ccmConfFor gathers every cloud.conf input. Errors are static text +
// resource names — never credential or config values.
func (r *OTCClusterReconciler) ccmConfFor(
	clusterScope *scope.ClusterScope, credsSecret *corev1.Secret,
) (ccmCloudConf, error) {
	otcCluster := clusterScope.OTCCluster
	creds, err := scope.CredentialsFromSecret(credsSecret, otcCluster.Spec.Region)
	if err != nil {
		return ccmCloudConf{}, fmt.Errorf("ccm config: %w", err)
	}

	if otcCluster.Status.Network.VPCID == "" || len(otcCluster.Status.Network.Subnets) == 0 {
		return ccmCloudConf{}, errors.New("ccm config: cluster network (VPC/subnet) not reconciled yet")
	}
	vpcID := otcCluster.Status.Network.VPCID
	subnetID := otcCluster.Status.Network.Subnets[0].ID

	networkID, neutronSubnetID, err := r.neutronIDs(clusterScope, vpcID, subnetID)
	if err != nil {
		return ccmCloudConf{}, fmt.Errorf("ccm config: resolving neutron subnet ids: %w", err)
	}

	return ccmCloudConf{
		Credentials: creds,
		SubnetID:    neutronSubnetID,
		NetworkID:   networkID,
		ClusterName: clusterScope.Cluster.Name,
	}, nil
}
