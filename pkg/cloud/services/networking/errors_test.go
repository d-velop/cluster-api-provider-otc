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

package networking

import (
	"fmt"
	"testing"
	"time"

	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
)

// TestAsRetryLater covers the RetryLaterError flow-control protocol: recovery
// through fmt.Errorf-style wrapping (errors.As), and rejection of unrelated
// errors including nil.
func TestAsRetryLater(t *testing.T) {
	wrapped := fmt.Errorf("still provisioning: %w", &RetryLaterError{After: 15 * time.Second, Msg: "still provisioning"})
	rl, ok := AsRetryLater(wrapped)
	if !ok || rl == nil {
		t.Fatal("expected AsRetryLater to recover the wrapped *RetryLaterError")
	}
	if rl.After != 15*time.Second {
		t.Fatalf("expected After=15s, got %v", rl.After)
	}
	if rl.Error() != "still provisioning" {
		t.Fatalf("expected Error() to return Msg, got %q", rl.Error())
	}

	if _, ok := AsRetryLater(fmt.Errorf("plain error")); ok {
		t.Fatal("plain error must not be recognized as a RetryLaterError")
	}
	if _, ok := AsRetryLater(nil); ok {
		t.Fatal("nil error must not be recognized as a RetryLaterError")
	}
}

func notFoundErr() error {
	return golangsdk.ErrDefault404{
		ErrUnexpectedResponseCode: golangsdk.ErrUnexpectedResponseCode{
			Actual: 404,
			Body:   []byte(`{"code":"VPC.0202","message":"not found"}`),
		},
	}
}

func TestIsNotFoundOTCErrorWrapped(t *testing.T) {
	if !isNotFoundOTCError(fmt.Errorf("failed to delete: %w", notFoundErr())) {
		t.Fatal("wrapped ErrDefault404 must be detected")
	}
}

func TestTransientTeardownErrorClassifiers(t *testing.T) {
	// Both were observed live 2026-07-06: OTC's SNAT-rule and route cleanup
	// are async, so a fast teardown hits these transiently. They must be
	// retryable (finalizer retry), NOT best-effort-leaked.
	ruleErr := fmt.Errorf("delete failed: %s",
		`{"NeutronError": {"type": "RuleHasNotBeenDeleted", "message": "Rule has not been deleted."}}`)
	if !IsNATGatewayRuleNotDeletedError(ruleErr) {
		t.Fatal("RuleHasNotBeenDeleted must be classified as transient")
	}
	if IsNATGatewayRuleNotDeletedError(fmt.Errorf("boom")) || IsNATGatewayRuleNotDeletedError(nil) {
		t.Fatal("unrelated errors must not match RuleHasNotBeenDeleted")
	}

	routesErr := fmt.Errorf("delete failed: %s", `{"code": "VPC.0210", "message": "Subnet has been used by routes"}`)
	if !IsSubnetUsedByRoutesError(routesErr) {
		t.Fatal("VPC.0210 must be classified as transient")
	}
	if IsSubnetUsedByRoutesError(fmt.Errorf(`{"code":"VPC.0217"}`)) {
		t.Fatal("VPC.0217 must not match the routes classifier")
	}
}

func TestOTCErrorCodeMatching(t *testing.T) {
	compact := fmt.Errorf("delete failed: %s", `{"code":"VPC.0104","message":"Router contains subnets"}`)
	spaced := fmt.Errorf("delete failed: %s", `{"code": "VPC.0104", "message": "Router contains subnets"}`)
	other := fmt.Errorf("delete failed: %s", `{"code":"VPC.9999","message":"other"}`)

	if !isVPCHasSubnetsError(compact) {
		t.Fatal("compact JSON VPC.0104 must match")
	}
	if !isVPCHasSubnetsError(spaced) {
		t.Fatal("whitespace-formatted JSON VPC.0104 must match")
	}
	if isVPCHasSubnetsError(other) || isVPCHasSubnetsError(nil) {
		t.Fatal("non-VPC.0104 must not match")
	}

	if !isSubnetDetachedError(fmt.Errorf(`{"code": "VPC.0207"}`)) {
		t.Fatal("whitespace-formatted VPC.0207 must match")
	}
	if !IsSubnetInUseByNATError(fmt.Errorf(`{"code": "VPC.0217"}`)) {
		t.Fatal("whitespace-formatted VPC.0217 must match")
	}
}
