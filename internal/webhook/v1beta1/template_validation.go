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
	"context"
	"fmt"
	"reflect"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"sigs.k8s.io/cluster-api/util/topology"

	infrastructurev1beta1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
)

// validateTemplateSpecImmutable enforces that a template's spec.template.spec
// is immutable after creation (standard CAPI practice: change a template by
// creating a new object, not by editing this one in place). It is shared by
// the OTCMachineTemplate and OTCClusterTemplate validators, parameterized by
// kind.
//
// This is a Go webhook, not CRD CEL, specifically so it can read
// metadata.annotations: CAPI's topology controller always probes a desired
// change via a server-side-apply dry-run before deciding whether to rotate
// the template (create new + repoint the reference) or patch in place, and
// marks that dry-run request with the topology.cluster.x-k8s.io/dry-run
// annotation so immutability checks can let it through — root-scoped CRD
// XValidation rules cannot see annotations (Kubernetes only exposes
// name/generateName/namespace/labels via self.metadata at that scope;
// confirmed live 2026-07-12, CEL compile error "undefined field
// 'annotations'"). Without this exemption the dry-run itself is rejected and
// the topology controller can never discover that a rotation — not an
// in-place patch — is what's actually needed, breaking every
// ClusterClass-driven version/image upgrade.
//
// The exemption uses CAPI's topology.IsDryRunRequest, which
// requires the admission request to actually BE a dry-run in addition to
// carrying the annotation — an annotated but persisted update stays rejected,
// so the annotation alone cannot be used to bypass immutability.
func validateTemplateSpecImmutable(ctx context.Context, kind string, newObj metav1.Object, oldSpec, newSpec any) error {
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return apierrors.NewInternalError(fmt.Errorf("expected an admission request in the context: %w", err))
	}
	if topology.IsDryRunRequest(req, newObj) {
		return nil
	}
	if !reflect.DeepEqual(oldSpec, newSpec) {
		return apierrors.NewInvalid(
			infrastructurev1beta1.GroupVersion.WithKind(kind).GroupKind(),
			newObj.GetName(),
			field.ErrorList{field.Invalid(
				field.NewPath("spec", "template", "spec"), newSpec,
				kind+" spec.template.spec is immutable; create a new template instead of editing in place",
			)},
		)
	}
	return nil
}

// ptrEqual reports whether two pointers are both nil or point to equal values.
func ptrEqual[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
