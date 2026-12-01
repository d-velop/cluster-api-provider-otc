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

	"sigs.k8s.io/cluster-api/util/patch"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// patchState holds the patch helper shared by ClusterScope and MachineScope.
// The constructors create it from the object they were handed — which the
// caller has just fetched and not yet mutated, so it is the API server's view
// and an accurate diff baseline. After every successful patch the helper is
// rebuilt from the in-memory object, which is then known to match what was
// just written, so later patches carry only newer changes.
//
// A scope assembled by struct literal has no helper and cannot persist; the
// constructors (optionally with a pre-built OTCClient, see the *Params types)
// are the one way to get a scope that patches.
type patchState struct {
	helper *patch.Helper
}

// errNoPatchHelper is returned when a scope built by struct literal tries to
// persist. Build scopes with NewClusterScope / NewMachineScope instead.
var errNoPatchHelper = errors.New("scope has no patch helper; build it with its constructor")

func newPatchState(obj client.Object, c client.Client) (patchState, error) {
	h, err := patch.NewHelper(obj, c)
	if err != nil {
		return patchState{}, fmt.Errorf("create patch helper: %w", err)
	}
	return patchState{helper: h}, nil
}

// patchObject persists all in-memory changes to obj (spec and status) now and
// refreshes the diff baseline so later patches only carry newer changes. Call
// it right after mutations that must be durable before the next
// non-idempotent cloud call.
func (p *patchState) patchObject(ctx context.Context, c client.Client, obj client.Object) error {
	if p.helper == nil {
		return errNoPatchHelper
	}
	if err := p.helper.Patch(ctx, obj); err != nil {
		return fmt.Errorf("patch %T: %w", obj, err)
	}
	next, err := newPatchState(obj, c)
	if err != nil {
		return err
	}
	*p = next
	return nil
}

// closePatch persists any remaining changes; deferred once per reconcile.
func (p *patchState) closePatch(ctx context.Context, obj client.Object) error {
	if p.helper == nil {
		return errNoPatchHelper
	}
	return p.helper.Patch(ctx, obj)
}
