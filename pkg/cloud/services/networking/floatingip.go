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

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v1/eips"
)

// FloatingIP captures the fields the controller cares about for an OTC EIP.
type FloatingIP struct {
	ID      string
	Address string
	PortID  string
}

// AllocateEIP reserves a new dynamic-BGP EIP with a 5 Mbit/s dedicated bandwidth.
// The bandwidth defaults are deliberately small/cheap; spec-driven sizing is a
// follow-up.
func AllocateEIP(client *cloud.Client, name string) (FloatingIP, error) {
	if client == nil {
		return FloatingIP{}, fmt.Errorf("OTC client not initialized")
	}

	opts := eips.ApplyOpts{
		IP: eips.PublicIpOpts{
			Type: "5_bgp",
			Name: name,
		},
		Bandwidth: eips.BandwidthOpts{
			Name:      name,
			Size:      5,
			ShareType: "PER",
		},
	}

	res, err := eips.Apply(client.NetworkV1, opts).Extract()
	if err != nil {
		return FloatingIP{}, fmt.Errorf("failed to allocate EIP: %w", err)
	}
	return FloatingIP{
		ID:      res.ID,
		Address: res.PublicAddress,
		PortID:  res.PortID,
	}, nil
}

// FindEIPByAddress looks up an existing EIP by its public address. Used for
// recovery when OTCCluster.Status was lost — without it, reconcile would
// allocate a duplicate and orphan the original.
func FindEIPByAddress(client *cloud.Client, address string) (FloatingIP, error) {
	if client == nil {
		return FloatingIP{}, fmt.Errorf("OTC client not initialized")
	}
	if address == "" {
		return FloatingIP{}, nil
	}

	list, err := eips.List(client.NetworkV1, eips.ListOpts{PublicAddress: address})
	if err != nil {
		return FloatingIP{}, fmt.Errorf("failed to list EIPs: %w", err)
	}
	for _, e := range list {
		if e.PublicAddress == address {
			return FloatingIP{ID: e.ID, Address: e.PublicAddress, PortID: e.PortID}, nil
		}
	}
	return FloatingIP{}, nil
}

// FindEIPByName looks up an existing EIP by its alias (Name). The OTC list API
// doesn't accept name as a query parameter, so we filter client-side. Used as
// a stale-cache safety net before AllocateEIP — controller-runtime's read cache
// can lag behind a freshly-persisted Status patch by tens of ms, long enough
// for a tight reconcile loop to allocate twice without this check.
func FindEIPByName(client *cloud.Client, name string) (FloatingIP, error) {
	if client == nil {
		return FloatingIP{}, fmt.Errorf("OTC client not initialized")
	}
	if name == "" {
		return FloatingIP{}, nil
	}
	list, err := eips.List(client.NetworkV1, eips.ListOpts{})
	if err != nil {
		return FloatingIP{}, fmt.Errorf("failed to list EIPs: %w", err)
	}
	for _, e := range list {
		if e.Name == name {
			return FloatingIP{ID: e.ID, Address: e.PublicAddress, PortID: e.PortID}, nil
		}
	}
	return FloatingIP{}, nil
}

// AssociateEIP idempotently binds the EIP to the given port. Returns nil if
// the EIP is already bound to the same port.
func AssociateEIP(client *cloud.Client, eipID, portID string) error {
	_, _, err := AssociateEIPIfFree(client, eipID, portID)
	return err
}

// AssociateEIPIfFree binds the EIP to the given port when it is free.
// Returns (true, false, nil) if the EIP was already correctly bound (no OTC
// mutation performed) — callers that only settle/re-poll after a genuine
// change should skip that step on this outcome. Returns (true, true, nil)
// if this call actually issued the bind. Returns (false, false, nil) if the
// EIP is currently bound to a different port — the caller should retry
// later (e.g. during a KCP rolling update the old CP still holds the EIP; it
// will be freed when that machine is deleted).
func AssociateEIPIfFree(client *cloud.Client, eipID, portID string) (bound, mutated bool, err error) {
	if client == nil {
		return false, false, fmt.Errorf("OTC client not initialized")
	}
	if eipID == "" || portID == "" {
		return false, false, fmt.Errorf("eipID and portID are required")
	}

	current, err := eips.Get(client.NetworkV1, eipID).Extract()
	if err != nil {
		return false, false, fmt.Errorf("failed to read EIP %s: %w", eipID, err)
	}
	if current.PortID == portID {
		return true, false, nil
	}
	if current.PortID != "" && current.PortID != portID {
		return false, false, nil
	}

	if _, err := eips.Update(client.NetworkV1, eipID, eips.UpdateOpts{PortID: portID}).Extract(); err != nil {
		return false, false, fmt.Errorf("failed to associate EIP %s to port %s: %w", eipID, portID, err)
	}
	return true, true, nil
}

// ReleaseEIP deletes the EIP. 404-tolerant.
func ReleaseEIP(client *cloud.Client, eipID string) error {
	if client == nil {
		return fmt.Errorf("OTC client not initialized")
	}
	return deleteIgnoring404("EIP", eipID, func() error {
		return eips.Delete(client.NetworkV1, eipID).ExtractErr()
	})
}
