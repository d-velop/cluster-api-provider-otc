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

package compute

import (
	"testing"
	"time"
)

func TestJobDuration(t *testing.T) {
	// OTC ECS job timestamps (verify exact form against a live job; these layouts
	// cover the documented millisecond-Z and no-Z variants).
	d, ok := jobDuration("2026-07-05T10:00:00.000Z", "2026-07-05T10:00:42.000Z")
	if !ok || d != 42*time.Second {
		t.Fatalf("jobDuration = %v, %v; want 42s, true", d, ok)
	}

	if _, ok := jobDuration("", "2026-07-05T10:00:42.000Z"); ok {
		t.Error("expected ok=false when begin is empty")
	}
	if _, ok := jobDuration("garbage", "also-garbage"); ok {
		t.Error("expected ok=false on unparseable timestamps")
	}
	// End before begin → not a usable duration.
	if _, ok := jobDuration("2026-07-05T10:00:42.000Z", "2026-07-05T10:00:00.000Z"); ok {
		t.Error("expected ok=false when end precedes begin")
	}
}
