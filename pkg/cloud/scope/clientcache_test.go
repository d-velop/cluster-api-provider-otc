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
	"errors"
	"testing"

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
)

var errCreateFailed = errors.New("create failed")

func TestClientCacheReturnsCachedClientForSameResourceVersion(t *testing.T) {
	c := &otcClientCache{entries: map[string]clientCacheEntry{}}
	creates := 0
	create := func() (*cloud.Client, error) {
		creates++
		return &cloud.Client{}, nil
	}

	first, err := c.getOrCreate("key-1", "rv-1", create)
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.getOrCreate("key-1", "rv-1", create)
	if err != nil {
		t.Fatal(err)
	}

	if creates != 1 {
		t.Errorf("create called %d times, want 1 (second call should hit the cache)", creates)
	}
	if first != second {
		t.Error("second call returned a different *cloud.Client than the cached one")
	}
}

func TestClientCacheRecreatesOnResourceVersionChange(t *testing.T) {
	c := &otcClientCache{entries: map[string]clientCacheEntry{}}
	creates := 0
	create := func() (*cloud.Client, error) {
		creates++
		return &cloud.Client{}, nil
	}

	if _, err := c.getOrCreate("key-1", "rv-1", create); err != nil {
		t.Fatal(err)
	}
	// Simulates a credential rotation: the Secret's resourceVersion changed.
	if _, err := c.getOrCreate("key-1", "rv-2", create); err != nil {
		t.Fatal(err)
	}

	if creates != 2 {
		t.Errorf("create called %d times, want 2 (resourceVersion change must miss the cache)", creates)
	}
}

func TestClientCacheIsolatesDifferentKeys(t *testing.T) {
	c := &otcClientCache{entries: map[string]clientCacheEntry{}}
	creates := 0
	create := func() (*cloud.Client, error) {
		creates++
		return &cloud.Client{}, nil
	}

	if _, err := c.getOrCreate("cluster-a", "rv-1", create); err != nil {
		t.Fatal(err)
	}
	if _, err := c.getOrCreate("cluster-b", "rv-1", create); err != nil {
		t.Fatal(err)
	}

	if creates != 2 {
		t.Errorf("create called %d times, want 2 (different keys must not share a cache entry)", creates)
	}
}

func TestClientCacheDoesNotCacheOnCreateError(t *testing.T) {
	c := &otcClientCache{entries: map[string]clientCacheEntry{}}
	calls := 0
	create := func() (*cloud.Client, error) {
		calls++
		if calls == 1 {
			return nil, errCreateFailed
		}
		return &cloud.Client{}, nil
	}

	if _, err := c.getOrCreate("key-1", "rv-1", create); err == nil {
		t.Fatal("expected the first call's error to propagate")
	}
	got, err := c.getOrCreate("key-1", "rv-1", create)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("expected a client on the retry")
	}
	if calls != 2 {
		t.Errorf("create called %d times, want 2 (a failed create must not poison the cache)", calls)
	}
}
