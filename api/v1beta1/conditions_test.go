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

package v1beta1

import (
	"testing"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestSetAndFindCondition(t *testing.T) {
	var conds []metav1.Condition
	SetCondition(&conds, 3, "NATGatewayReady", metav1.ConditionFalse, "Provisioning", "waiting")
	c := apimeta.FindStatusCondition(conds, "NATGatewayReady")
	if c == nil {
		t.Fatal("condition not found after SetCondition")
	}
	if c.Status != metav1.ConditionFalse || c.Reason != "Provisioning" || c.ObservedGeneration != 3 {
		t.Errorf("unexpected condition: %+v", c)
	}
	if apimeta.FindStatusCondition(conds, "Missing") != nil {
		t.Error("absent condition types must resolve to nil")
	}
	// Idempotent update flips in place, no duplicate entry.
	SetCondition(&conds, 4, "NATGatewayReady", metav1.ConditionTrue, "Reconciled", "")
	if len(conds) != 1 || conds[0].Status != metav1.ConditionTrue {
		t.Errorf("update must replace, got %+v", conds)
	}
}
