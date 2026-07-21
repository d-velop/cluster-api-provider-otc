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

package cloud

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	metricspkg "github.com/d-velop/cluster-api-provider-otc/pkg/metrics"
)

// flakyTransport drops the first n requests by returning a connection error
// (response == nil), then delegates to the wrapped transport.
type flakyTransport struct {
	drops atomic.Int32
	inner http.RoundTripper
}

func (f *flakyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if f.drops.Add(-1) >= 0 {
		return nil, &net.OpError{Op: "dial", Err: errors.New("connection refused (simulated)")}
	}
	return f.inner.RoundTrip(req)
}

func TestRetryRoundTripper_RecoversFromConnectionErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)

	flaky := &flakyTransport{inner: srv.Client().Transport}
	flaky.drops.Store(2) // first 2 attempts fail, 3rd succeeds

	rt := &retryRoundTripper{Rt: flaky, MaxRetries: 5}
	// Backoff is exponential 2^n seconds + jitter (capped 20s), so 2 retries
	// can take up to ~6s. Client.Timeout must comfortably exceed that.
	client := &http.Client{Transport: rt, Timeout: 60 * time.Second}

	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("expected request to succeed after retries, got: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
}

func TestRetryRoundTripper_GivesUpAfterMaxRetries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)

	flaky := &flakyTransport{inner: srv.Client().Transport}
	flaky.drops.Store(100)

	rt := &retryRoundTripper{Rt: flaky, MaxRetries: 1}
	client := &http.Client{Transport: rt, Timeout: 30 * time.Second}

	if _, err := client.Get(srv.URL); err == nil {
		t.Fatal("expected error when drops exceed MaxRetries, got nil")
	}
}

func TestRetryRoundTripper_DoesNotRetryPOST(t *testing.T) {
	// A POST (ECS/EIP/NAT/LB create) must never be re-sent by the wire layer:
	// a gateway 502/504 or connection reset does not mean OTC didn't process
	// the create, and a re-send can double-create a billable resource. The
	// reconcile layer's find-by-name adoption is the safe retry.
	t.Run("connection error", func(t *testing.T) {
		var attempts atomic.Int32
		flaky := &flakyTransport{inner: nil}
		flaky.drops.Store(100)
		counting := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			attempts.Add(1)
			return flaky.RoundTrip(req)
		})
		rt := &retryRoundTripper{Rt: counting, MaxRetries: 5}
		req, _ := http.NewRequest(http.MethodPost, "https://vpc.eu-de.otc.t-systems.com/v1/x", nil)
		if _, err := rt.RoundTrip(req); err == nil {
			t.Fatal("expected connection error to surface")
		}
		if got := attempts.Load(); got != 1 {
			t.Fatalf("POST must not be retried, got %d attempts", got)
		}
	})

	t.Run("502 response", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		}))
		t.Cleanup(srv.Close)
		rt := &retryRoundTripper{Rt: srv.Client().Transport, MaxRetries: 5}
		client := &http.Client{Transport: rt, Timeout: 30 * time.Second}
		resp, err := client.Post(srv.URL, "application/json", nil)
		if err != nil {
			t.Fatalf("unexpected transport error: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("expected the 502 to surface, got %d", resp.StatusCode)
		}
		if got := attempts.Load(); got != 1 {
			t.Fatalf("POST must not be retried on 502, got %d attempts", got)
		}
	})
}

func TestRetryRoundTripper_RetriesIdempotentOn502(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)

	rt := &retryRoundTripper{Rt: srv.Client().Transport, MaxRetries: 3}
	client := &http.Client{Transport: rt, Timeout: 60 * time.Second}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("expected GET to succeed after 502 retry, got: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after retry, got %d", resp.StatusCode)
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("expected exactly 2 attempts, got %d", got)
	}
}

func TestRetryRoundTripper_RewindsBodyOnRetry(t *testing.T) {
	// Without a GetBody rewind, the retry re-sends a consumed body and every
	// attempt after the first fails client-side ("ContentLength=N with Body
	// length 0"). PUT is idempotent, so it is retried — with the full body.
	var bodies []string
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)

	rt := &retryRoundTripper{Rt: srv.Client().Transport, MaxRetries: 3}
	client := &http.Client{Transport: rt, Timeout: 60 * time.Second}
	req, _ := http.NewRequest(http.MethodPut, srv.URL, strings.NewReader(`{"k":"v"}`))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("expected PUT to succeed after retry, got: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if len(bodies) != 2 || bodies[0] != `{"k":"v"}` || bodies[1] != `{"k":"v"}` {
		t.Fatalf("expected identical bodies on both attempts, got %q", bodies)
	}
}

// roundTripFunc adapts a function to http.RoundTripper.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type scriptedTransport struct {
	code int
	err  error
}

func (s *scriptedTransport) RoundTrip(*http.Request) (*http.Response, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &http.Response{StatusCode: s.code, Body: http.NoBody}, nil
}

func TestRetryRoundTripper_RecordsMetrics(t *testing.T) {
	metricspkg.Register() // idempotent: ensures collectors are in ctrlmetrics.Registry

	cases := []struct {
		name string
		code int
		err  error
	}{
		{name: "success", code: 200},
		{name: "server-error", code: 500},                          // still a response
		{name: "conn-error", err: errors.New("dial tcp: refused")}, // resp == nil → "error"
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lrt := &retryRoundTripper{Rt: &scriptedTransport{code: c.code, err: c.err}, MaxRetries: 0}
			req, _ := http.NewRequest(http.MethodGet, "https://ecs.eu-de.otc.t-systems.com/v1/x", nil)

			before, err := testutil.GatherAndCount(ctrlmetrics.Registry, "otc_api_request_duration_seconds")
			if err != nil {
				t.Fatalf("gather before: %v", err)
			}
			_, _ = lrt.RoundTrip(req)
			after, err := testutil.GatherAndCount(ctrlmetrics.Registry, "otc_api_request_duration_seconds")
			if err != nil {
				t.Fatalf("gather after: %v", err)
			}
			// Each subtest uses a distinct status_class (2xx / 5xx / error) on the
			// shared registry, so its first observation creates exactly one new
			// series. Require the count to increase — this fails if the transport
			// records no metric at all (before would equal after).
			if after < before+1 {
				t.Fatalf("%s: expected a new otc_api_request_duration_seconds series (before=%d after=%d)", c.name, before, after)
			}
		})
	}
}
