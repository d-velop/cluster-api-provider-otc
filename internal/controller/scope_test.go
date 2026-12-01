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
	"testing"

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
)

// mustClusterScope builds a ClusterScope through its constructor (the one
// way to get a scope that persists) and fails the test on error. Pass
// params.OTCClient to skip OTC authentication.
func mustClusterScope(t *testing.T, params scope.ClusterScopeParams) *scope.ClusterScope {
	t.Helper()
	cs, err := scope.NewClusterScope(context.Background(), params)
	if err != nil {
		t.Fatalf("NewClusterScope: %v", err)
	}
	return cs
}

// mustMachineScope is mustClusterScope for MachineScope.
func mustMachineScope(t *testing.T, params scope.MachineScopeParams) *scope.MachineScope {
	t.Helper()
	ms, err := scope.NewMachineScope(context.Background(), params)
	if err != nil {
		t.Fatalf("NewMachineScope: %v", err)
	}
	return ms
}
