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

// One-shot tool to create (or delete) a VPC + subnet OUTSIDE the provider,
// for exercising the BYO-VPC path (spec.network.vpc.id / subnets[].id):
// user-provided resources must be adopted at bring-up and left untouched at
// teardown.
//
// Usage:
//
//	OTC_ACCESS_KEY=... OTC_SECRET_KEY=... OTC_DOMAIN_NAME=... \
//	  go run ./hack/vpc-create --region eu-de --project-name <proj> --name byo-test
//	  go run ./hack/vpc-create --region eu-de --project-name <proj> --delete-vpc <vpc-id>
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v1/subnets"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v1/vpcs"

	"github.com/d-velop/cluster-api-provider-otc/hack/internal/otcenv"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/services/networking"
)

func main() {
	region := flag.String("region", "eu-de", "OTC region")
	projectName := flag.String("project-name", "", "OTC project name; defaults to region")
	name := flag.String("name", "byo-test", "Base name for the VPC/subnet")
	vpcCIDR := flag.String("vpc-cidr", "192.168.0.0/16", "VPC CIDR")
	subnetCIDR := flag.String("subnet-cidr", "192.168.1.0/24", "Subnet CIDR")
	gatewayIP := flag.String("gateway-ip", "192.168.1.1", "Subnet gateway IP")
	deleteVPC := flag.String("delete-vpc", "", "Delete this VPC ID (and its subnets) instead of creating")
	flag.Parse()
	if *projectName == "" {
		*projectName = *region
	}

	client, err := otcenv.ClientFor(*region, *projectName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: failed to create OTC client: %v\n", err)
		os.Exit(1)
	}

	if *deleteVPC != "" {
		subList, _ := subnets.List(client.NetworkV1, subnets.ListOpts{VpcID: *deleteVPC})
		for _, s := range subList {
			if err := subnets.Delete(client.NetworkV1, *deleteVPC, s.ID).ExtractErr(); err != nil {
				fmt.Fprintf(os.Stderr, "subnet %s delete error: %v\n", s.ID, err)
			} else {
				fmt.Printf("deleted subnet %s\n", s.ID)
			}
		}
		if err := vpcs.Delete(client.NetworkV1, *deleteVPC).ExtractErr(); err != nil {
			fmt.Fprintf(os.Stderr, "vpc delete error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("deleted vpc %s\n", *deleteVPC)
		return
	}

	vpc, err := vpcs.Create(client.NetworkV1, vpcs.CreateOpts{Name: *name + "-vpc", CIDR: *vpcCIDR}).Extract()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: vpc create: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("vpc:    %s\n", vpc.ID)

	subnet, err := subnets.Create(client.NetworkV1, subnets.CreateOpts{
		Name:      *name + "-subnet",
		CIDR:      *subnetCIDR,
		GatewayIP: *gatewayIP,
		VpcID:     vpc.ID,
		// OTC internal DNS — a subnet without resolvers breaks apt-get /
		// pkgs.k8s.io fetches during cloud-init (same defaults the provider
		// uses, pkg/cloud/services/networking/subnet.go). BYO subnets fed to
		// spec.network.subnets MUST carry DNS servers.
		PrimaryDNS:   networking.DefaultPrimaryDNS,
		SecondaryDNS: networking.DefaultSecondaryDNS,
	}).Extract()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: subnet create: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("subnet: %s (cidr %s)\n", subnet.ID, *subnetCIDR)
}
