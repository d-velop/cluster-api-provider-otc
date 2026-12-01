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

package controller

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
)

// infraScheme builds a scheme with just infrav1 registered — shared by the
// fake-client tests in this file and secretwatch_test.go (this package has no
// package-level scheme; every test file builds its own). Formerly
// certSANScheme in certsans_test.go, relocated when the certSAN patching was
// deleted (kubeadm covers the endpoint SAN itself).
func infraScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := infrav1.AddToScheme(s); err != nil {
		t.Fatalf("add to scheme: %v", err)
	}
	return s
}

// drainEvents returns all buffered events from a FakeRecorder without blocking.
func drainEvents(rec *record.FakeRecorder) []string {
	var out []string
	for {
		select {
		case e := <-rec.Events:
			out = append(out, e)
		default:
			return out
		}
	}
}

func countContaining(events []string, substr string) int {
	n := 0
	for _, e := range events {
		if strings.Contains(e, substr) {
			n++
		}
	}
	return n
}

// Provisioning-timeout Warning event coverage (failProvisioningTimeout, shared
// by the NAT gateway and control-plane LB stages) lives in
// pkg/cloud/services/networking/{natgateway,loadbalancer}_service_test.go
// alongside the function itself.

func TestMachineFailedEvent(t *testing.T) {
	scheme := infraScheme(t)
	otcm := &infrav1.OTCMachine{ObjectMeta: metav1.ObjectMeta{Name: "m1", Namespace: "default"}}
	c := ctrlfake.NewClientBuilder().WithScheme(scheme).WithObjects(otcm).WithStatusSubresource(otcm).Build()
	rec := record.NewFakeRecorder(8)
	r := &OTCMachineReconciler{Client: c, Recorder: rec}

	machineScope := mustMachineScope(t, scope.MachineScopeParams{
		Client:     c,
		Cluster:    &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		Machine:    &clusterv1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "m1", Namespace: "default"}},
		OTCCluster: &infrav1.OTCCluster{ObjectMeta: metav1.ObjectMeta{Name: "c1", Namespace: "default"}},
		OTCMachine: otcm,
		OTCClient:  &cloud.Client{},
	})
	if err := r.markFailed(context.Background(), machineScope, infrav1.CreateMachineError, "instance entered ERROR"); err != nil {
		t.Fatalf("markFailed returned error: %v", err)
	}
	events := drainEvents(rec)
	if got := countContaining(events, "InstanceFailed"); got != 1 {
		t.Fatalf("expected 1 InstanceFailed event, got %d: %v", got, events)
	}
	if got := countContaining(events, "Warning"); got != 1 {
		t.Fatalf("expected the InstanceFailed event to be a Warning, got %d: %v", got, events)
	}
}
