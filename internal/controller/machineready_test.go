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
	"net/http"
	"net/http/httptest"
	"testing"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

// readyOTCMachine returns an OTCMachine that has been provisioned (Ready with
// an instance ID) — the steady state whose re-verification is under test.
func readyOTCMachine(instanceID string) *infrav1.OTCMachine {
	m := &infrav1.OTCMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "m1", Namespace: "default", Finalizers: []string{otcMachineFinalizer}},
	}
	m.Status.Ready = true
	m.Status.InstanceID = &instanceID
	return m
}

func TestMachineReadyReVerifiesInstance(t *testing.T) {
	t.Run("instance gone out-of-band -> terminal failure", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"error":{"code":"Ecs.0114","message":"not found"}}`, http.StatusNotFound)
		}))
		defer srv.Close()

		r, ms := machineDeleteFixture(t, srv.URL, readyOTCMachine("srv-1"))
		if _, err := r.reconcileNormal(context.Background(), ms); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		m := ms.OTCMachine
		if m.Status.FailureReason == nil || *m.Status.FailureReason != infrav1.UpdateMachineError {
			t.Fatalf("expected FailureReason=UpdateMachineError for a vanished instance, got %v", m.Status.FailureReason)
		}
	})

	t.Run("instance in ERROR -> terminal failure", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"server":{"id":"srv-1","status":"ERROR"}}`))
		}))
		defer srv.Close()

		r, ms := machineDeleteFixture(t, srv.URL, readyOTCMachine("srv-1"))
		if _, err := r.reconcileNormal(context.Background(), ms); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ms.OTCMachine.Status.FailureReason == nil {
			t.Fatal("expected terminal failure for an ERROR instance")
		}
	})

	t.Run("instance healthy -> stays Ready", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"server":{"id":"srv-1","status":"ACTIVE","addresses":{}}}`))
		}))
		defer srv.Close()

		r, ms := machineDeleteFixture(t, srv.URL, readyOTCMachine("srv-1"))
		if _, err := r.reconcileNormal(context.Background(), ms); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ms.OTCMachine.Status.FailureReason != nil {
			t.Fatalf("healthy instance must not fail the machine: %v", *ms.OTCMachine.Status.FailureMessage)
		}
		if !ms.OTCMachine.Status.Ready {
			t.Fatal("machine must stay Ready")
		}
	})
}

func TestMachineWaitsForClusterInfrastructure(t *testing.T) {
	// A machine reconciled before the cluster infrastructure is ready must
	// wait (with a telling condition) instead of submitting an ECS create
	// with empty VPC/SG IDs that burns error-backoff against the OTC API.
	r, ms := machineDeleteFixture(t, "http://unreachable.invalid", &infrav1.OTCMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "m1", Namespace: "default", Finalizers: []string{otcMachineFinalizer}},
	})
	ms.Cluster.Status.Initialization.InfrastructureProvisioned = nil
	ms.OTCClient = nil // any OTC call on this path would error loudly

	res, err := r.reconcileNormal(context.Background(), ms)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsZero() {
		t.Fatalf("expected a clean wait (Cluster watch re-enqueues), got %+v", res)
	}
	cond := apimeta.FindStatusCondition(ms.OTCMachine.Status.Conditions, infrav1.ConditionInstanceReady)
	if cond == nil || cond.Reason != infrav1.ReasonWaitingForClusterInfrastructure {
		t.Fatalf("expected InstanceReady condition with reason WaitingForClusterInfrastructure, got %+v", cond)
	}
}
