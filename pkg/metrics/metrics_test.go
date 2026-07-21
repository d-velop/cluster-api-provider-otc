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

package metrics

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestServiceFromHost(t *testing.T) {
	cases := map[string]string{
		"ecs.eu-de.otc.t-systems.com": "ecs",
		"vpc.eu-de.otc.t-systems.com": "vpc",
		"elb.eu-de.otc.t-systems.com": "elb",
		"iam.eu-de.otc.t-systems.com": "iam",
		"":                            "unknown",
		"nodots":                      "nodots",
	}
	for host, want := range cases {
		if got := serviceFromHost(host); got != want {
			t.Errorf("serviceFromHost(%q) = %q, want %q", host, got, want)
		}
	}
}

func TestStatusClass(t *testing.T) {
	cases := map[int]string{199: "unknown", 200: "2xx", 204: "2xx", 302: "3xx", 404: "4xx", 500: "5xx", 503: "5xx"}
	for code, want := range cases {
		if got := statusClass(code); got != want {
			t.Errorf("statusClass(%d) = %q, want %q", code, got, want)
		}
	}
}

func TestObserveAPIRequestCreatesSeries(t *testing.T) {
	// Distinct label combo → CollectAndCount increases by exactly one new series.
	before := testutil.CollectAndCount(apiRequestDuration)
	ObserveAPIRequest("GET", "ecs.eu-de.otc.t-systems.com", 200, 5*time.Millisecond)
	if after := testutil.CollectAndCount(apiRequestDuration); after != before+1 {
		t.Fatalf("series count = %d, want %d (new GET/ecs/2xx series)", after, before+1)
	}
}

func TestObserveAPIErrorUsesErrorClass(t *testing.T) {
	before := testutil.CollectAndCount(apiRequestDuration)
	ObserveAPIError("POST", "vpc.eu-de.otc.t-systems.com", 3*time.Millisecond)
	if after := testutil.CollectAndCount(apiRequestDuration); after != before+1 {
		t.Fatalf("series count = %d, want %d (new POST/vpc/error series)", after, before+1)
	}
}

func TestObserveJobCreatesSeries(t *testing.T) {
	before := testutil.CollectAndCount(ecsJobDuration)
	ObserveJob("create", "success", 42*time.Second)
	if after := testutil.CollectAndCount(ecsJobDuration); after != before+1 {
		t.Fatalf("series count = %d, want %d", after, before+1)
	}
}

func TestRecordOrphanedResource(t *testing.T) {
	before := testutil.CollectAndCount(orphanedResources)
	RecordOrphanedResource("nat-gateway")
	if after := testutil.CollectAndCount(orphanedResources); after != before+1 {
		t.Fatalf("series count = %d, want %d (new nat-gateway series)", after, before+1)
	}
	RecordOrphanedResource("nat-gateway")
	if got := testutil.ToFloat64(orphanedResources.WithLabelValues("nat-gateway")); got != 2 {
		t.Fatalf("nat-gateway counter = %v, want 2", got)
	}
}

func TestRegisterIsIdempotent(t *testing.T) {
	Register()
	Register() // must not panic on duplicate registration
}
