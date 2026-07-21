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
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"time"

	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"

	"github.com/d-velop/cluster-api-provider-otc/pkg/metrics"
)

// retryRoundTripper retries connection-level failures (response == nil) and
// transient gateway statuses (429/502/504) — but ONLY for idempotent methods.
// A POST (ECS/EIP/NAT/LB create) is never re-sent at the wire level: a 502/504
// or connection reset does not mean OTC didn't process the create, and a
// re-send can double-create a billable resource. Non-idempotent requests fail
// fast instead; the reconcile layer's find-by-name adoption is the safe retry.
//
// Retry mechanics ported from terraform-provider-opentelekomcloud
// (common/cfg/logger.go) — the reason their calls succeed in degraded OTC
// conditions where single-shot ones fail.
type retryRoundTripper struct {
	Rt          http.RoundTripper
	MaxRetries  int
	SignOptions *golangsdk.SignOptions
}

const retryMaxBackoff = 20 * time.Second

// retryableMethod reports whether the request may be safely re-sent.
func retryableMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete, http.MethodOptions:
		return true
	}
	return false
}

// retryableStatus mirrors the transient statuses gophertelekomcloud's built-in
// backoff handles (rate limit + gateway errors).
func retryableStatus(code int) bool {
	return code == http.StatusTooManyRequests ||
		code == http.StatusBadGateway ||
		code == http.StatusGatewayTimeout
}

func (lrt *retryRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := lrt.roundTripOnce(req)
	if !retryableMethod(req.Method) {
		return resp, err
	}
	retry := 1
	for resp == nil || retryableStatus(resp.StatusCode) {
		if retry > lrt.MaxRetries {
			if resp != nil {
				return resp, err
			}
			return nil, fmt.Errorf("OTC connection error, retries exhausted: %w", err)
		}
		if resp != nil {
			// Drain and close so the connection can be reused.
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		time.Sleep(retryTimeout(retry))
		// Rewind the body: the previous attempt may have consumed it (a resend
		// with an empty body fails client-side with "ContentLength=N with Body
		// length 0" until MaxRetries is burned).
		if req.GetBody != nil {
			body, bodyErr := req.GetBody()
			if bodyErr != nil {
				return nil, fmt.Errorf("failed to rewind request body for retry: %w", bodyErr)
			}
			req.Body = body
		}
		if lrt.SignOptions != nil {
			golangsdk.ReSign(req, *lrt.SignOptions)
		}
		resp, err = lrt.roundTripOnce(req)
		retry++
	}
	return resp, err
}

// roundTripOnce performs one underlying attempt and records an API metric for it.
func (lrt *retryRoundTripper) roundTripOnce(req *http.Request) (*http.Response, error) {
	start := time.Now()
	resp, err := lrt.Rt.RoundTrip(req)
	if resp != nil {
		metrics.ObserveAPIRequest(req.Method, req.URL.Host, resp.StatusCode, time.Since(start))
	} else {
		metrics.ObserveAPIError(req.Method, req.URL.Host, time.Since(start))
	}
	return resp, err
}

// retryTimeout returns 2^count seconds capped at 20s, plus jitter in [0, half).
func retryTimeout(count int) time.Duration {
	timeout := min(time.Duration(math.Pow(2, float64(count)))*time.Second, retryMaxBackoff)
	half := timeout / 2
	return half + time.Duration(rand.Float64()*float64(half))
}
