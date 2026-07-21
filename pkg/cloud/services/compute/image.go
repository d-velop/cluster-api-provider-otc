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

package compute

import (
	"fmt"
	"regexp"

	"github.com/opentelekomcloud/gophertelekomcloud/openstack/ims/v2/images"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
)

// uuidPattern matches an OTC image UUID (8-4-4-4-12 hex). OTCMachine.Spec.Image
// accepts either a UUID or an image name; a UUID is used verbatim (no IMS call),
// keeping existing ID-based manifests working without the ims:images:list grant.
var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// isImageID reports whether s is an OTC image UUID rather than a name.
func isImageID(s string) bool {
	return uuidPattern.MatchString(s)
}

// selectImage picks the image to use from an IMS list result. The caller queries
// with SortKey=created_at, SortDir=desc, so the newest active match is first;
// this disambiguates the case where several images share a name (mirrors the
// terraform data source's most_recent behaviour). Returns an error if empty.
func selectImage(name string, list []images.ImageInfo) (string, error) {
	if len(list) == 0 {
		return "", fmt.Errorf("no active OTC image found with name %q", name)
	}
	return list[0].Id, nil
}

// ResolveImageID turns OTCMachine.Spec.Image (a name or a UUID) into an image
// UUID for the ECS create. A UUID is returned as-is; a name is resolved via the
// IMS v2 list API. Visibility is intentionally NOT filtered, so it resolves both
// public images (e.g. "Standard_Ubuntu_22.04_latest") and project-owned private
// images (e.g. the baked Flatcar image "capi-flatcar-k8s-<ver>").
func ResolveImageID(client *cloud.Client, nameOrID string) (string, error) {
	if nameOrID == "" {
		return "", fmt.Errorf("image name or ID is required")
	}
	if isImageID(nameOrID) {
		return nameOrID, nil
	}
	if client == nil || client.ImageV2 == nil {
		return "", fmt.Errorf("OTC IMS client not initialized")
	}
	list, err := images.ListImages(client.ImageV2, images.ListImagesOpts{
		Name:    nameOrID,
		Status:  "active",
		SortKey: "created_at",
		SortDir: "desc",
	})
	if err != nil {
		return "", fmt.Errorf("failed to list OTC images by name %q: %w", nameOrID, err)
	}
	return selectImage(nameOrID, list)
}

// ResolveImageRef resolves an ImageRef to an image UUID: the ID passes
// through; a name is looked up via IMS (newest active image with that name).
// The CEL rule on the field guarantees exactly one of ID/Name is set.
func ResolveImageRef(client *cloud.Client, ref infrav1.ImageRef) (string, error) {
	if ref.ID != "" {
		return ref.ID, nil
	}
	return ResolveImageID(client, ref.Name)
}
