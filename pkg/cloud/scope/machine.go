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

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
)

// MachineScope defines the scope for a machine reconciliation
type MachineScope struct {
	client.Client
	Cluster    *clusterv1.Cluster
	Machine    *clusterv1.Machine
	OTCCluster *infrav1.OTCCluster
	OTCMachine *infrav1.OTCMachine
	// OTCClient is the authenticated OTC client (the owning OTCCluster's
	// credentials). Never nil for a scope built by NewMachineScope — see
	// ClusterScope.OTCClient.
	OTCClient *cloud.Client

	// patch carries the diff-baseline state; see patch.go.
	patch patchState
}

// MachineScopeParams holds parameters for creating a MachineScope
type MachineScopeParams struct {
	Client     client.Client
	Cluster    *clusterv1.Cluster
	Machine    *clusterv1.Machine
	OTCCluster *infrav1.OTCCluster
	OTCMachine *infrav1.OTCMachine
	// OTCClient, when set, is used as-is instead of authenticating from the
	// owning OTCCluster's identityRef Secret — see ClusterScopeParams.OTCClient.
	OTCClient *cloud.Client
}

// NewMachineScope creates a new MachineScope
func NewMachineScope(ctx context.Context, params MachineScopeParams) (*MachineScope, error) {
	if params.Client == nil {
		return nil, errors.New("client is required")
	}
	if params.Machine == nil {
		return nil, errors.New("machine is required")
	}
	if params.OTCMachine == nil {
		return nil, errors.New("otcMachine is required")
	}
	if params.OTCCluster == nil {
		return nil, errors.New("otcCluster is required")
	}

	// The caller (Reconcile) just fetched OTCMachine and hasn't mutated it
	// yet, so it is an accurate diff baseline (see patch.go).
	patch, err := newPatchState(params.OTCMachine, params.Client)
	if err != nil {
		return nil, err
	}
	scope := &MachineScope{
		Client:     params.Client,
		Cluster:    params.Cluster,
		Machine:    params.Machine,
		OTCCluster: params.OTCCluster,
		OTCMachine: params.OTCMachine,
		OTCClient:  params.OTCClient,
		patch:      patch,
	}
	if scope.OTCClient == nil {
		// Reuse cluster credentials for machine. A credential failure
		// (including a missing identityRef) must propagate so the machine
		// reconcile surfaces the cause; like ClusterScope, OTCClient is never
		// nil past this point.
		scope.OTCClient, err = createOTCClient(ctx, params.Client, params.OTCCluster)
		if err != nil {
			return nil, fmt.Errorf("failed to initialize OTC client for machine: %w", err)
		}
	}
	return scope, nil
}

// Name returns the machine name
func (s *MachineScope) Name() string {
	return s.Machine.Name
}

// Namespace returns the machine namespace
func (s *MachineScope) Namespace() string {
	return s.Machine.Namespace
}

// PatchObject persists all in-memory OTCMachine changes (spec and status) now
// and refreshes the diff baseline so later patches only carry newer changes.
// Call it right after mutations that must be durable before the next
// non-idempotent cloud call.
func (s *MachineScope) PatchObject(ctx context.Context) error {
	return s.patch.patchObject(ctx, s.Client, s.OTCMachine)
}

// Close persists any remaining changes; deferred once per reconcile.
func (s *MachineScope) Close(ctx context.Context) error {
	return s.patch.closePatch(ctx, s.OTCMachine)
}
