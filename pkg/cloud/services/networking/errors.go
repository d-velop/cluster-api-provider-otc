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
	"errors"
	"fmt"
	"strings"
	"time"

	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
)

// isNotFoundOTCError returns true when the OTC API responded with 404 Not
// Found, anywhere in the error chain.
func isNotFoundOTCError(err error) bool {
	var notFound golangsdk.ErrDefault404
	return errors.As(err, &notFound)
}

// isOTCErrorCode returns true when the OTC error body carries the given error
// code. Matches on the bare code string rather than a JSON fragment, so it is
// insensitive to the whitespace/quoting OTC (or the SDK) happens to emit.
// Resource-specific code matchers live next to the resource they classify
// (subnet.go, natgateway.go, vpc.go).
func isOTCErrorCode(err error, code string) bool {
	return err != nil && strings.Contains(err.Error(), code)
}

// StatusActive is the healthy/ready status OTC reports for provisioned
// resources (subnets, NAT gateways, load balancers, ECS instances).
const StatusActive = "ACTIVE"

// StatusError is the terminal ERROR status OTC reports for a resource that
// failed to provision.
const StatusError = "ERROR"

// NATProvisioningTimeout matches terraform-provider-opentelekomcloud's
// 10-minute TimeoutCreate for the NAT gateway resource. After this elapses
// without ACTIVE, the reconciler stops retrying and surfaces a Condition.
const NATProvisioningTimeout = 10 * time.Minute

// ErrNATGatewayTimedOut signals the caller that the NAT gateway is
// definitively stuck (ERROR or PENDING_CREATE > NATProvisioningTimeout). The
// Condition is already set by the time this is returned; the caller stops
// reconciling NAT and leaves Status.Ready=false. Operator must delete the
// OTCCluster to retry.
var ErrNATGatewayTimedOut = fmt.Errorf("NAT gateway provisioning timed out")

// LBProvisioningTimeout bounds how long the control-plane LB (either backend)
// may sit in a non-ACTIVE PENDING_* state before the reconciler stops
// requeuing and fails loud. Matches NATProvisioningTimeout.
const LBProvisioningTimeout = 10 * time.Minute

// ErrLoadBalancerTimedOut signals the caller that the control-plane LB is
// definitively stuck (ERROR or PENDING_* past LBProvisioningTimeout). The
// Condition is already set by the time this is returned; the caller stops
// reconciling the LB and leaves Status.Ready=false. Operator must delete the
// OTCCluster to retry.
var ErrLoadBalancerTimedOut = fmt.Errorf("control-plane load balancer provisioning timed out")

// RetryLaterError signals the caller to requeue after a bounded delay rather
// than treat this as a Reconcile error (which would trigger exponential
// backoff). Used for "still provisioning, check again shortly" states across
// the networking service's multi-step orchestrations.
type RetryLaterError struct {
	After time.Duration
	Msg   string
}

// Error implements the error interface.
func (e *RetryLaterError) Error() string { return e.Msg }

// AsRetryLater unwraps err looking for a *RetryLaterError via errors.As, so
// callers can recover the retry delay even when the error was wrapped (e.g.
// via fmt.Errorf("...: %w", ...)).
func AsRetryLater(err error) (*RetryLaterError, bool) {
	var rl *RetryLaterError
	if errors.As(err, &rl) {
		return rl, true
	}
	return nil, false
}

// deleteIgnoring404 runs one 404-tolerant delete: no-op on empty id, swallows
// not-found (the resource being gone IS the desired state), wraps any other
// error with what/id. Shared skeleton for every delete primitive in this
// package — callers keep only their client guard and the SDK call.
func deleteIgnoring404(what, id string, del func() error) error {
	if id == "" {
		return nil
	}
	err := del()
	if isNotFoundOTCError(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to delete %s %s: %w", what, id, err)
	}
	return nil
}
