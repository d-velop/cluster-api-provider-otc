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
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/cluster-api/util/patch"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// patchState carries the patch helper shared by ClusterScope and MachineScope.
// The zero value is valid: struct-literal scopes (tests) start unsynced, which
// triggers the one-time baseline re-fetch below.
type patchState struct {
	helper *patch.Helper
	// synced is set once ensurePatch has established a baseline that is
	// known to match the API server (either freshly fetched, or just written
	// by a successful Patch). Guards the one-time re-fetch below.
	synced bool
}

// ensurePatch lazily creates the patch helper so struct-literal scopes (tests)
// work without the New*Scope constructors. The very first call re-fetches the
// object from the API server to use as the diff baseline: the constructors
// call this immediately after construction (before any mutation), so that
// re-fetch is a harmless no-op re-read there. But a struct-literal scope
// (every existing test, and future pkg/cloud/services callers) commonly
// mutates the object before ever calling PatchObject/Close — snapshotting the
// in-memory object at that point would already include those mutations and
// produce an empty diff, silently dropping them. Subsequent re-baselines
// (after a successful Patch) reuse the in-memory object directly, since it is
// then known to match what was just written.
func (p *patchState) ensurePatch(ctx context.Context, c client.Client, obj client.Object) error {
	if p.helper != nil {
		return nil
	}
	before := obj
	if !p.synced {
		fetched := obj.DeepCopyObject().(client.Object)
		switch err := c.Get(ctx, client.ObjectKeyFromObject(obj), fetched); {
		case err == nil:
			before = fetched
		case apierrors.IsNotFound(err):
			// Not persisted yet (e.g. a scope built directly around an
			// in-memory object in a unit test) — nothing to diff against,
			// fall back to the in-memory object as its own baseline.
		default:
			return fmt.Errorf("get %T for patch baseline: %w", obj, err)
		}
		p.synced = true
	}
	h, err := patch.NewHelper(before, c)
	if err != nil {
		return fmt.Errorf("create patch helper: %w", err)
	}
	p.helper = h
	return nil
}

// patchObject persists all in-memory changes to obj (spec and status) now and
// refreshes the diff baseline so later patches only carry newer changes. Call
// it right after mutations that must be durable before the next
// non-idempotent cloud call.
func (p *patchState) patchObject(ctx context.Context, c client.Client, obj client.Object) error {
	if err := p.ensurePatch(ctx, c, obj); err != nil {
		return err
	}
	if err := p.helper.Patch(ctx, obj); err != nil {
		return fmt.Errorf("patch %T: %w", obj, err)
	}
	p.helper = nil // re-baseline on next use
	return p.ensurePatch(ctx, c, obj)
}

// closePatch persists any remaining changes; deferred once per reconcile.
func (p *patchState) closePatch(ctx context.Context, c client.Client, obj client.Object) error {
	if err := p.ensurePatch(ctx, c, obj); err != nil {
		return err
	}
	return p.helper.Patch(ctx, obj)
}
