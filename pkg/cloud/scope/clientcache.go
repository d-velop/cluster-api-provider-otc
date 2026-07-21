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
	"sync"

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
)

// clientCacheEntry pairs a cached OTC client with the credentials Secret
// resourceVersion it was built from, so a credential rotation (which changes
// resourceVersion) naturally invalidates the cache entry — no separate
// eviction logic needed, since the existing Secret watch (OTCCluster
// reconciles immediately on rotation) guarantees a fresh reconcile sees the
// new resourceVersion. Token expiry/revocation on OTC's side is handled by
// the SDK's own ReauthFunc (wired up by openstack.AuthenticatedClient), so
// no TTL is needed either.
type clientCacheEntry struct {
	client                *cloud.Client
	secretResourceVersion string
}

// otcClientCache avoids re-authenticating against OTC's IAM on every single
// reconcile — previously every OTCCluster reconcile AND every OTCMachine
// reconcile (NewMachineScope builds its own ClusterScope), a real network
// round-trip that scaled with reconcile frequency rather than actual need.
// Package-level and shared across both controllers, since both funnel
// through createOTCClient.
type otcClientCache struct {
	mu      sync.Mutex
	entries map[string]clientCacheEntry
}

var defaultClientCache = &otcClientCache{entries: map[string]clientCacheEntry{}}

// getOrCreate returns the cached client for key if its stored
// secretResourceVersion matches secretResourceVersion, else calls create and
// caches the result under key.
func (c *otcClientCache) getOrCreate(
	key, secretResourceVersion string, create func() (*cloud.Client, error),
) (*cloud.Client, error) {
	c.mu.Lock()
	if entry, ok := c.entries[key]; ok && entry.secretResourceVersion == secretResourceVersion {
		c.mu.Unlock()
		return entry.client, nil
	}
	c.mu.Unlock()

	otcClient, err := create()
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	c.entries[key] = clientCacheEntry{client: otcClient, secretResourceVersion: secretResourceVersion}
	c.mu.Unlock()
	return otcClient, nil
}
