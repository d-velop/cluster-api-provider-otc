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

// Package otcenv is the single place hack/ CLI tools read OTC credentials
// from the environment. It accepts both env-var dialects historically used
// by the tools:
//
//	canonical:  OTC_ACCESS_KEY, OTC_SECRET_KEY, OTC_DOMAIN_NAME, OTC_PROJECT_NAME
//	fallback:   OTC_AK,         OTC_SK,         OTC_DOMAIN,      OTC_PROJECT
//
// plus the optional OTC_REGION (default "eu-de") and OTC_SECURITY_TOKEN
// (required only for temporary AK/SK from `otc-auth temp-access-token`;
// see hack/terraform/bootstrap).
package otcenv

import (
	"fmt"
	"os"

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
)

// DefaultRegion is used when OTC_REGION is unset — the default every hack
// tool historically applied.
const DefaultRegion = "eu-de"

// firstEnv returns the value of the first environment variable in names that
// is set to a non-empty value.
func firstEnv(names ...string) string {
	for _, n := range names {
		if v := os.Getenv(n); v != "" {
			return v
		}
	}
	return ""
}

// Client authenticates against OTC using credentials from the environment.
// Region comes from OTC_REGION (default eu-de), project from
// OTC_PROJECT_NAME / OTC_PROJECT (may be empty — the SDK then scopes to the
// region's default project).
func Client() (*cloud.Client, error) {
	region := os.Getenv("OTC_REGION")
	if region == "" {
		region = DefaultRegion
	}
	return ClientFor(region, firstEnv("OTC_PROJECT_NAME", "OTC_PROJECT"))
}

// ClientFor authenticates like Client but with an explicit region and project
// name — for tools that take --region / --project-name flags instead of env.
func ClientFor(region, projectName string) (*cloud.Client, error) {
	ak := firstEnv("OTC_ACCESS_KEY", "OTC_AK")
	sk := firstEnv("OTC_SECRET_KEY", "OTC_SK")
	domain := firstEnv("OTC_DOMAIN_NAME", "OTC_DOMAIN")
	if ak == "" || sk == "" || domain == "" {
		return nil, fmt.Errorf(
			"missing OTC credentials: set OTC_ACCESS_KEY (or OTC_AK), OTC_SECRET_KEY (or OTC_SK), OTC_DOMAIN_NAME (or OTC_DOMAIN)")
	}
	return cloud.NewClient(cloud.Credentials{
		AccessKey:     ak,
		SecretKey:     sk,
		DomainName:    domain,
		ProjectName:   projectName,
		Region:        region,
		SecurityToken: os.Getenv("OTC_SECURITY_TOKEN"),
	})
}
