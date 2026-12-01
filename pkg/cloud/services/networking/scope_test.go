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

package networking

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
)

// mustClusterScope builds a persisting ClusterScope for cluster "c1" through
// the constructor, with the given fake OTC client injected in place of
// authentication. c must already hold otc (with its status subresource).
func mustClusterScope(
	t *testing.T, c client.Client, otc *infrav1.OTCCluster, otcClient *cloud.Client,
) *scope.ClusterScope {
	t.Helper()
	cs, err := scope.NewClusterScope(context.Background(), scope.ClusterScopeParams{
		Client:     c,
		Cluster:    &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		OTCCluster: otc,
		OTCClient:  otcClient,
	})
	if err != nil {
		t.Fatalf("NewClusterScope: %v", err)
	}
	return cs
}
