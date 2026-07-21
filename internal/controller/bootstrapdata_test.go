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
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// bootstrapDataFixture builds an OTCMachineReconciler whose client holds one
// bootstrap Secret with the given data map.
func bootstrapDataFixture(t *testing.T, data map[string][]byte) *OTCMachineReconciler {
	t.Helper()
	s := runtime.NewScheme()
	if err := corev1.AddToScheme(s); err != nil {
		t.Fatalf("add to scheme: %v", err)
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "m1-bootstrap", Namespace: "default"},
		Data:       data,
	}
	c := ctrlfake.NewClientBuilder().WithScheme(s).WithObjects(secret).Build()
	return &OTCMachineReconciler{Client: c, Recorder: record.NewFakeRecorder(24)}
}

// TestFetchBootstrapDataFormatValidation covers the CAPI bootstrap contract's
// optional "format" key: cloud-config/ignition/absent/empty pass through,
// anything else fails fast with the errInvalidBootstrapFormat sentinel — ECS
// user_data is raw pass-through, so an unknown format would boot a node that
// never joins.
func TestFetchBootstrapDataFormatValidation(t *testing.T) {
	cases := []struct {
		name        string
		data        map[string][]byte
		wantValue   string
		wantInvalid bool
		wantErr     bool
	}{
		{name: "no format key", data: map[string][]byte{"value": []byte("#cloud-config\n")}, wantValue: "#cloud-config\n"},
		{name: "empty format", data: map[string][]byte{"value": []byte("x"), "format": []byte("")}, wantValue: "x"},
		{name: "cloud-config", data: map[string][]byte{"value": []byte("x"), "format": []byte("cloud-config")}, wantValue: "x"},
		{name: "ignition", data: map[string][]byte{"value": []byte("{}"), "format": []byte("ignition")}, wantValue: "{}"},
		{name: "unknown format", data: map[string][]byte{"value": []byte("x"), "format": []byte("shellscript")}, wantInvalid: true, wantErr: true},
		{name: "missing value key", data: map[string][]byte{"format": []byte("cloud-config")}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := bootstrapDataFixture(t, tc.data)
			got, err := r.fetchBootstrapData(context.Background(), "m1-bootstrap", "default")
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				if got := errors.Is(err, errInvalidBootstrapFormat); got != tc.wantInvalid {
					t.Fatalf("errors.Is(err, errInvalidBootstrapFormat) = %v, want %v (err: %v)", got, tc.wantInvalid, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.wantValue {
				t.Fatalf("value = %q, want %q", got, tc.wantValue)
			}
		})
	}
}
