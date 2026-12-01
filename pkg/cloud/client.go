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

package cloud

import (
	"fmt"
	"net"
	"net/http"
	"time"

	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack"
)

// DefaultRegion is the OTC region assumed when none is configured.
const DefaultRegion = "eu-de"

// DefaultAvailabilityZone returns the first AZ of region ("eu-de" ->
// "eu-de-01"), falling back to DefaultRegion when region is empty. Used
// wherever a single AZ must be chosen and the spec names none (failure
// domains, control-plane LB placement).
func DefaultAvailabilityZone(region string) string {
	if region == "" {
		region = DefaultRegion
	}
	return region + "-01"
}

// Credentials holds OTC authentication details
type Credentials struct {
	AccessKey   string
	SecretKey   string
	DomainName  string
	ProjectName string
	Region      string
	// SecurityToken is the STS token that must accompany temporary AK/SK
	// credentials (e.g. from `otc-auth temp-access-token`). Optional: leave
	// empty for permanent AK/SK — auth behavior is then unchanged.
	SecurityToken string
}

// Client wraps OTC service clients
type Client struct {
	Provider *golangsdk.ProviderClient
	// Compute is the Nova v2 client (keypairs).
	Compute *golangsdk.ServiceClient
	// ComputeV1 is the OTC ECS v1 client (cloudservers) — needed for modern flavors.
	ComputeV1 *golangsdk.ServiceClient
	// Network is the Neutron v2 client (security groups, ports).
	Network *golangsdk.ServiceClient
	// NetworkV1 is the OTC-specific VPC v1 client (VPCs, subnets).
	NetworkV1 *golangsdk.ServiceClient
	// NAT is the OTC NAT v2 client (NAT gateways, SNAT rules).
	NAT          *golangsdk.ServiceClient
	LoadBalancer *golangsdk.ServiceClient
	// LoadBalancerV2 is the classic/shared Neutron LBaaS v2 client
	// (/v2.0/lbaas). Shared control-plane LBs use this; dedicated LBs use
	// LoadBalancer (ELB v3). eu-de's v3 endpoint is dedicated-only.
	LoadBalancerV2 *golangsdk.ServiceClient
	// ImageV2 is the OTC IMS v2 client (image lookup by name).
	ImageV2     *golangsdk.ServiceClient
	Credentials Credentials
}

// NewClient creates a new OTC client
func NewClient(creds Credentials) (*Client, error) {
	authInfo := &openstack.AuthInfo{
		AuthURL:       fmt.Sprintf("https://iam.%s.otc.t-systems.com/v3", creds.Region),
		AccessKey:     creds.AccessKey,
		SecretKey:     creds.SecretKey,
		DomainName:    creds.DomainName,
		ProjectName:   creds.ProjectName,
		SecurityToken: creds.SecurityToken,
	}

	authOpts, err := openstack.AuthOptionsFromInfo(authInfo, openstack.AuthType("aksk"))
	if err != nil {
		return nil, fmt.Errorf("failed to build auth options: %w", err)
	}
	// AuthOptionsFromInfo does not propagate AuthInfo.SecurityToken into the
	// AKSK options it returns (SDK v0.9.5), but the provider client reads
	// AKSKAuthOptions.SecurityToken to send X-Security-Token on every request.
	// Patch it in so temporary (STS) AK/SK credentials work.
	if creds.SecurityToken != "" {
		if aksk, ok := authOpts.(golangsdk.AKSKAuthOptions); ok {
			aksk.SecurityToken = creds.SecurityToken
			authOpts = aksk
		}
	}

	provider, err := openstack.AuthenticatedClient(authOpts)
	if err != nil {
		return nil, fmt.Errorf("authentication failed: %w", err)
	}

	// Wire-level retries live entirely in retryRoundTripper: connection
	// failures AND 429/502/504, idempotent methods only (see transport.go).
	// The SDK's built-in backoff (fixed 60s, up to 20 retries) is deliberately
	// NOT enabled — it re-sends non-idempotent creates (double-billing risk
	// for EIP/NAT/LB/ECS) and a single stuck call could pin a reconcile
	// worker for 20 minutes.
	//
	// Per-attempt network bounds replace the previously-missing client
	// timeout: without them a black-holed connection blocks a reconcile
	// worker indefinitely. The overall Client.Timeout is a generous backstop
	// spanning all retries (their backoff sleeps included).
	baseTransport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
	}
	rt := &retryRoundTripper{Rt: baseTransport, MaxRetries: 5}
	if provider.AKSKAuthOptions.AccessKey != "" {
		rt.SignOptions = &golangsdk.SignOptions{
			AccessKey: provider.AKSKAuthOptions.AccessKey,
			SecretKey: provider.AKSKAuthOptions.SecretKey,
		}
	}
	provider.HTTPClient = http.Client{
		Transport: rt,
		Timeout:   3 * time.Minute,
		CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			if rt.SignOptions != nil {
				golangsdk.ReSign(req, *rt.SignOptions)
			}
			return nil
		},
	}

	compute, err := openstack.NewComputeV2(provider, golangsdk.EndpointOpts{Region: creds.Region})
	if err != nil {
		return nil, fmt.Errorf("failed to create compute client: %w", err)
	}

	computeV1, err := openstack.NewComputeV1(provider, golangsdk.EndpointOpts{Region: creds.Region})
	if err != nil {
		return nil, fmt.Errorf("failed to create compute v1 client: %w", err)
	}

	network, err := openstack.NewNetworkV2(provider, golangsdk.EndpointOpts{Region: creds.Region})
	if err != nil {
		return nil, fmt.Errorf("failed to create network client: %w", err)
	}

	networkV1, err := openstack.NewNetworkV1(provider, golangsdk.EndpointOpts{Region: creds.Region})
	if err != nil {
		return nil, fmt.Errorf("failed to create network v1 client: %w", err)
	}

	natClient, err := openstack.NewNatV2(provider, golangsdk.EndpointOpts{Region: creds.Region})
	if err != nil {
		return nil, fmt.Errorf("failed to create NAT v2 client: %w", err)
	}

	lbClient, err := openstack.NewELBV3(provider, golangsdk.EndpointOpts{Region: creds.Region})
	if err != nil {
		return nil, fmt.Errorf("failed to create ELB v3 client: %w", err)
	}

	lbV2Client, err := openstack.NewELBV2(provider, golangsdk.EndpointOpts{Region: creds.Region})
	if err != nil {
		return nil, fmt.Errorf("failed to create ELB v2 (shared) client: %w", err)
	}

	imageClient, err := openstack.NewIMSV2(provider, golangsdk.EndpointOpts{Region: creds.Region})
	if err != nil {
		return nil, fmt.Errorf("failed to create IMS v2 client: %w", err)
	}

	return &Client{
		Provider:       provider,
		Compute:        compute,
		ComputeV1:      computeV1,
		Network:        network,
		NetworkV1:      networkV1,
		NAT:            natClient,
		LoadBalancer:   lbClient,
		LoadBalancerV2: lbV2Client,
		ImageV2:        imageClient,
		Credentials:    creds,
	}, nil
}
