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

	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
)

func TestIsNotFoundOTCError(t *testing.T) {
	if isNotFoundOTCError(nil) {
		t.Fatal("expected false for nil error")
	}
	if isNotFoundOTCError(fmt.Errorf("some error")) {
		t.Fatal("expected false for non-404 error")
	}
	if !isNotFoundOTCError(golangsdk.ErrDefault404{}) {
		t.Fatal("expected true for ErrDefault404")
	}
}
