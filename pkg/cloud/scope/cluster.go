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

package scope

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/klog/v2"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
)

// ClusterScope defines the scope for a cluster reconciliation
type ClusterScope struct {
	client.Client
	Cluster    *clusterv1.Cluster
	OTCCluster *infrav1.OTCCluster
	// OTCClient is the authenticated OTC client. Never nil for a scope built
	// by NewClusterScope: an OTCCluster without credentials cannot be
	// reconciled, so the constructor fails instead — service code may use
	// the client without guarding.
	OTCClient *cloud.Client

	// patch carries the diff-baseline state; see patch.go.
	patch patchState
}

// ClusterScopeParams holds parameters for creating a ClusterScope
type ClusterScopeParams struct {
	Client     client.Client
	Cluster    *clusterv1.Cluster
	OTCCluster *infrav1.OTCCluster
	// OTCClient, when set, is used as-is instead of authenticating against
	// OTC from the identityRef Secret — for callers that already hold a
	// client (tests against a fake OTC server, tooling). Nil means
	// authenticate.
	OTCClient *cloud.Client
}

// NewClusterScope creates a new ClusterScope
func NewClusterScope(ctx context.Context, params ClusterScopeParams) (*ClusterScope, error) {
	if params.Client == nil {
		return nil, errors.New("client is required")
	}
	if params.Cluster == nil {
		return nil, errors.New("cluster is required")
	}
	if params.OTCCluster == nil {
		return nil, errors.New("otcCluster is required")
	}

	// The caller (Reconcile) just fetched OTCCluster and hasn't mutated it
	// yet, so it is an accurate diff baseline (see patch.go).
	patch, err := newPatchState(params.OTCCluster, params.Client)
	if err != nil {
		return nil, err
	}
	scope := &ClusterScope{
		Client:     params.Client,
		Cluster:    params.Cluster,
		OTCCluster: params.OTCCluster,
		OTCClient:  params.OTCClient,
		patch:      patch,
	}
	if scope.OTCClient == nil {
		// Load OTC credentials. A failure here (no identityRef,
		// missing/incomplete Secret, IAM auth error) is fatal for the scope:
		// callers must see the cause, and every downstream service call may
		// rely on a non-nil client.
		scope.OTCClient, err = createOTCClient(ctx, params.Client, params.OTCCluster)
		if err != nil {
			return nil, fmt.Errorf("failed to initialize OTC client: %w", err)
		}
		klog.InfoS("OTC client initialized", "cluster", params.Cluster.Name)
	}
	return scope, nil
}

// IdentitySecretKey resolves the credentials Secret referenced by the
// OTCCluster's IdentityRef. The Secret always lives in the OTCCluster's own
// namespace (cross-namespace references are not supported — they would let
// any OTCCluster author read any Secret the controller can access). ok=false
// when no IdentityRef is set.
func IdentitySecretKey(otcCluster *infrav1.OTCCluster) (client.ObjectKey, bool) {
	ref := otcCluster.Spec.IdentityRef
	if ref == nil {
		return client.ObjectKey{}, false
	}
	return client.ObjectKey{Namespace: otcCluster.Namespace, Name: ref.Name}, true
}

func createOTCClient(
	ctx context.Context, k8sClient client.Client, otcCluster *infrav1.OTCCluster,
) (*cloud.Client, error) {
	secretObjKey, ok := IdentitySecretKey(otcCluster)
	if !ok {
		return nil, errors.New("spec.identityRef is required: no credentials Secret to reach OTC with")
	}

	// Get credentials secret
	secret := &corev1.Secret{}
	if err := k8sClient.Get(ctx, secretObjKey, secret); err != nil {
		return nil, fmt.Errorf("failed to get credentials secret %s: %w", secretObjKey, err)
	}

	// Cache key includes Region: the same credentials Secret can be shared
	// across OTCClusters in different regions, and projectName falls back to
	// Region when the Secret doesn't set one explicitly, so two clusters on
	// the same Secret but different regions must not share a cache entry.
	cacheKey := secretObjKey.String() + "|" + otcCluster.Spec.Region
	return defaultClientCache.getOrCreate(cacheKey, secret.ResourceVersion, func() (*cloud.Client, error) {
		creds, err := CredentialsFromSecret(secret, otcCluster.Spec.Region)
		if err != nil {
			return nil, err
		}
		return cloud.NewClient(creds)
	})
}

// CredentialsFromSecret parses the OTC credentials out of an identityRef
// Secret: accessKey, secretKey, and domainName are required; projectName
// falls back to the region (OTC's default project name). Shared by the OTC
// client construction and the CCM/CSI cloud.conf writers so the Secret
// contract is spelled exactly once. The returned value embeds credentials —
// never log it, wrap it into errors, or write it into events/conditions.
func CredentialsFromSecret(secret *corev1.Secret, region string) (cloud.Credentials, error) {
	creds := cloud.Credentials{
		AccessKey:   string(secret.Data["accessKey"]),
		SecretKey:   string(secret.Data["secretKey"]),
		DomainName:  string(secret.Data["domainName"]),
		ProjectName: string(secret.Data["projectName"]),
		Region:      region,
	}
	if creds.AccessKey == "" || creds.SecretKey == "" || creds.DomainName == "" {
		return cloud.Credentials{}, errors.New("credentials secret missing required fields: accessKey, secretKey, domainName")
	}
	if creds.ProjectName == "" {
		creds.ProjectName = region
	}
	return creds, nil
}

// Name returns the cluster name
func (s *ClusterScope) Name() string {
	return s.Cluster.Name
}

// Namespace returns the cluster namespace
func (s *ClusterScope) Namespace() string {
	return s.Cluster.Namespace
}

// PatchObject persists all in-memory OTCCluster changes (spec and status) now
// and refreshes the diff baseline so later patches only carry newer changes.
// Call it right after mutations that must be durable before the next
// non-idempotent cloud call.
func (s *ClusterScope) PatchObject(ctx context.Context) error {
	return s.patch.patchObject(ctx, s.Client, s.OTCCluster)
}

// Close persists any remaining changes; deferred once per reconcile.
func (s *ClusterScope) Close(ctx context.Context) error {
	return s.patch.closePatch(ctx, s.OTCCluster)
}
