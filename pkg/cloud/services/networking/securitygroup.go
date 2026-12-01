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
	"errors"
	"fmt"
	"strings"
	"time"

	"k8s.io/utils/ptr"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	golangsdk "github.com/opentelekomcloud/gophertelekomcloud"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v2/extensions/security/groups"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/networking/v2/extensions/security/rules"
)

// Rule vocabulary for the default security groups.
const (
	// anyIPv4CIDR is the "from anywhere" remote prefix for ingress rules.
	anyIPv4CIDR = "0.0.0.0/0"
	// protocolTCP is the Neutron protocol string for TCP rules.
	protocolTCP = "tcp"
)

// selfSecurityGroup is the sentinel RemoteGroupID that resolves to the security
// group the rule is created in, so node-to-node rules stay confined to that group.
const selfSecurityGroup = "self"

// isSecurityGroupInUseError returns true when OTC returned "SecurityGroupInUse",
// meaning a port still references the group. Transient right after an ECS delete;
// OTC's port cleanup lags the server delete job by a few seconds.
func isSecurityGroupInUseError(err error) bool {
	return err != nil && strings.Contains(err.Error(), `"SecurityGroupInUse"`)
}

// ReconcileSecurityGroups ensures security groups exist for the cluster
func ReconcileSecurityGroups(clusterScope *scope.ClusterScope) ([]infrav1.SecurityGroupSpec, error) {
	sgSpecs := clusterScope.OTCCluster.Spec.Network.SecurityGroups
	if len(sgSpecs) == 0 {
		// Create default security groups if none specified.
		// Pass the LB toggle so the health-check SG rule is added when enabled.
		sgSpecs = getDefaultSecurityGroups(clusterScope.Cluster.Name,
			clusterScope.OTCCluster.Spec.ControlPlaneLBEnabled(),
			clusterScope.OTCCluster.Spec.ControlPlaneAllowedCIDRs)
	}

	reconciledSGs := make([]infrav1.SecurityGroupSpec, 0, len(sgSpecs))

	for _, sgSpec := range sgSpecs {
		sg, err := reconcileSecurityGroup(clusterScope, sgSpec)
		if err != nil {
			return nil, fmt.Errorf("failed to reconcile security group %s: %w", sgSpec.Name, err)
		}
		reconciledSGs = append(reconciledSGs, sg)
	}

	return reconciledSGs, nil
}

// securityGroupDescription is the ownership marker for security groups this
// provider manages. Adoption-by-name requires it, so a pre-existing user SG
// that happens to carry a derived name is never adopted (we would otherwise
// inject rules into it and delete it at teardown). Namespace-qualified:
// Neutron SGs are project-global and SG names only cluster-qualified, so two
// same-named clusters in different namespaces would otherwise adopt each
// other's groups. Migration note: SGs written by versions before the
// namespace qualifier ("Security group for <cluster>") are no longer
// adopted — a mid-life upgrade recreates them and leaks the old ones.
func securityGroupDescription(namespace, clusterName string) string {
	return fmt.Sprintf("Security group for %s/%s", namespace, clusterName)
}

// reconcileSecurityGroup ensures a single security group exists with rules
func reconcileSecurityGroup(
	clusterScope *scope.ClusterScope, spec infrav1.SecurityGroupSpec,
) (infrav1.SecurityGroupSpec, error) {
	// Use existing security group if ID provided (user-managed: no rule
	// injection, and the delete path must leave it alone).
	if spec.ID != "" {
		return spec, nil
	}

	// Lookup by name if provided
	if spec.Name != "" {
		existingID, err := findSecurityGroupByName(clusterScope, spec.Name)
		if err != nil {
			return spec, err
		}
		if existingID != "" {
			spec.ID = existingID
			// Converge rules on the adopted SG: a crash between SG create and
			// rule create would otherwise leave it rule-less forever (no 6443
			// ingress → cluster never becomes Ready, with no visible cause).
			if err := ensureSecurityGroupRules(clusterScope, existingID, spec.Rules); err != nil {
				return spec, fmt.Errorf("failed to reconcile rules on security group %s: %w", existingID, err)
			}
			return spec, nil
		}
	}

	// Create new security group
	createOpts := groups.CreateOpts{
		Name:        spec.Name,
		Description: securityGroupDescription(clusterScope.Namespace(), clusterScope.Cluster.Name),
	}

	sg, err := groups.Create(clusterScope.OTCClient.Network, createOpts).Extract()
	if err != nil {
		return spec, fmt.Errorf("failed to create security group: %w", err)
	}

	spec.ID = sg.ID

	// Create rules for the security group
	if err := createSecurityGroupRules(clusterScope, sg.ID, spec.Rules); err != nil {
		return spec, fmt.Errorf("failed to create security group rules: %w", err)
	}

	return spec, nil
}

// buildRuleCreateOpts maps one spec rule to Neutron create options.
func buildRuleCreateOpts(sgID string, ruleSpec infrav1.SecurityGroupRule) rules.CreateOpts {
	createOpts := rules.CreateOpts{
		SecGroupID: sgID,
		Direction:  rules.RuleDirection(ruleSpec.Direction),
		EtherType:  rules.EtherType4,
	}

	// RemoteGroupID and RemoteIPPrefix are mutually exclusive in Neutron.
	// A RemoteGroupID of "self" scopes the rule to the group being created,
	// used for node-to-node rules (etcd, kubelet) among control-plane nodes.
	switch {
	case ruleSpec.RemoteGroupID == selfSecurityGroup:
		createOpts.RemoteGroupID = sgID
	case ruleSpec.RemoteGroupID != "":
		createOpts.RemoteGroupID = ruleSpec.RemoteGroupID
	default:
		createOpts.RemoteIPPrefix = ruleSpec.RemoteIPPrefix
	}

	if ruleSpec.Protocol != "" {
		createOpts.Protocol = rules.RuleProtocol(ruleSpec.Protocol)
	}

	if ruleSpec.PortRangeMin != nil {
		portMin := int(*ruleSpec.PortRangeMin)
		createOpts.PortRangeMin = &portMin
	}

	if ruleSpec.PortRangeMax != nil {
		portMax := int(*ruleSpec.PortRangeMax)
		createOpts.PortRangeMax = &portMax
	}

	return createOpts
}

// createSecurityGroupRules creates rules for a security group
func createSecurityGroupRules(
	clusterScope *scope.ClusterScope, sgID string, ruleSpecs []infrav1.SecurityGroupRule,
) error {
	for _, ruleSpec := range ruleSpecs {
		if _, err := rules.Create(clusterScope.OTCClient.Network, buildRuleCreateOpts(sgID, ruleSpec)).Extract(); err != nil {
			// A concurrent/prior reconcile already created this exact rule.
			if isRuleExistsError(err) {
				continue
			}
			return fmt.Errorf("failed to create rule: %w", err)
		}
	}

	return nil
}

// isRuleExistsError returns true when Neutron rejected a rule create because
// an identical rule already exists (409 SecurityGroupRuleExists).
func isRuleExistsError(err error) bool {
	var conflict golangsdk.ErrDefault409
	return errors.As(err, &conflict)
}

// ruleKey is the identity of a security group rule for diffing purposes.
type ruleKey struct {
	direction, protocol, remoteIPPrefix, remoteGroupID string
	portMin, portMax                                   int
}

func ruleKeyFromSpec(sgID string, r infrav1.SecurityGroupRule) ruleKey {
	k := ruleKey{
		direction: r.Direction,
		protocol:  r.Protocol,
	}
	switch {
	case r.RemoteGroupID == selfSecurityGroup:
		k.remoteGroupID = sgID
	case r.RemoteGroupID != "":
		k.remoteGroupID = r.RemoteGroupID
	default:
		k.remoteIPPrefix = r.RemoteIPPrefix
	}
	if r.PortRangeMin != nil {
		k.portMin = int(*r.PortRangeMin)
	}
	if r.PortRangeMax != nil {
		k.portMax = int(*r.PortRangeMax)
	}
	return k
}

func ruleKeyFromNeutron(r rules.SecGroupRule) ruleKey {
	k := ruleKey{
		direction:      r.Direction,
		protocol:       r.Protocol,
		remoteIPPrefix: r.RemoteIPPrefix,
		remoteGroupID:  r.RemoteGroupID,
	}
	if r.PortRangeMin != nil {
		k.portMin = *r.PortRangeMin
	}
	if r.PortRangeMax != nil {
		k.portMax = *r.PortRangeMax
	}
	return k
}

// ensureSecurityGroupRules diffs the SG's current IPv4 rules against the
// wanted spec rules and creates the missing ones. Extra rules are left in
// place (conservative: never revoke something an operator added by hand).
func ensureSecurityGroupRules(clusterScope *scope.ClusterScope, sgID string, wanted []infrav1.SecurityGroupRule) error {
	sg, err := groups.Get(clusterScope.OTCClient.Network, sgID).Extract()
	if err != nil {
		return fmt.Errorf("failed to get security group %s: %w", sgID, err)
	}

	existing := make(map[ruleKey]bool, len(sg.Rules))
	for _, r := range sg.Rules {
		if r.EtherType != "" && r.EtherType != string(rules.EtherType4) {
			continue
		}
		existing[ruleKeyFromNeutron(r)] = true
	}

	var missing []infrav1.SecurityGroupRule
	for _, r := range wanted {
		if !existing[ruleKeyFromSpec(sgID, r)] {
			missing = append(missing, r)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return createSecurityGroupRules(clusterScope, sgID, missing)
}

// findSecurityGroupByName searches for a security group we own by name. Only
// groups carrying this provider's description marker are returned — a foreign
// SG with a colliding name is skipped, and the caller creates a fresh one
// (Neutron allows duplicate names).
func findSecurityGroupByName(clusterScope *scope.ClusterScope, name string) (string, error) {
	listOpts := groups.ListOpts{
		Name: name,
	}

	allPages, err := groups.List(clusterScope.OTCClient.Network, listOpts).AllPages()
	if err != nil {
		return "", fmt.Errorf("failed to list security groups: %w", err)
	}

	sgList, err := groups.ExtractGroups(allPages)
	if err != nil {
		return "", fmt.Errorf("failed to extract security groups: %w", err)
	}

	marker := securityGroupDescription(clusterScope.Namespace(), clusterScope.Cluster.Name)
	for _, sg := range sgList {
		if sg.Name == name && sg.Description == marker {
			return sg.ID, nil
		}
	}

	return "", nil
}

// DeleteSecurityGroup deletes a security group. Retries briefly on
// "SecurityGroupInUse" to outlast OTC's port cleanup lag after an ECS delete.
// The in-process retry is deliberately short: the caller returns the error to
// the reconciler, whose exponential backoff drives further retries — a long
// synchronous wait here (formerly up to 3 min) stalls the reconcile worker.
func DeleteSecurityGroup(clusterScope *scope.ClusterScope, sgID string) error {
	if sgID == "" {
		return nil
	}

	const maxAttempts = 3
	var err error
	for range maxAttempts {
		err = groups.Delete(clusterScope.OTCClient.Network, sgID).ExtractErr()
		if err == nil || isNotFoundOTCError(err) {
			return nil
		}
		if !isSecurityGroupInUseError(err) {
			break
		}
		time.Sleep(2 * time.Second)
	}
	return fmt.Errorf("failed to delete security group: %w", err)
}

// DefaultControlPlaneSGName returns the name getDefaultSecurityGroups gives
// the control-plane security group for clusterName. Exported so callers
// that need to identify (not just create) that specific group — e.g. the
// machine controller's role-aware default SG selection — use the same
// string, instead of a second literal that could drift.
func DefaultControlPlaneSGName(clusterName string) string {
	return fmt.Sprintf("%s-controlplane", clusterName)
}

// getDefaultSecurityGroups returns default security group configurations for a cluster.
// When lbEnabled is true an extra health-check rule (TCP 6443 from 100.125.0.0/16,
// the OTC ELB health-probe source range) is added to the control-plane SG so the
// load balancer can probe the apiserver. apiAllowedCIDRs restricts the API
// server rule to those source CIDRs (one rule each); empty means 0.0.0.0/0.
func getDefaultSecurityGroups(
	clusterName string, lbEnabled bool, apiAllowedCIDRs []string,
) []infrav1.SecurityGroupSpec {
	if len(apiAllowedCIDRs) == 0 {
		apiAllowedCIDRs = []string{anyIPv4CIDR}
	}
	cpRules := make([]infrav1.SecurityGroupRule, 0, len(apiAllowedCIDRs)+5)
	for _, cidr := range apiAllowedCIDRs {
		// Kubernetes API
		cpRules = append(cpRules, infrav1.SecurityGroupRule{
			Direction:      infrav1.RuleDirectionIngress,
			Protocol:       protocolTCP,
			PortRangeMin:   ptr.To[int32](6443),
			PortRangeMax:   ptr.To[int32](6443),
			RemoteIPPrefix: cidr,
		})
	}
	if lbEnabled {
		// OTC ELB health-check probes originate from 100.125.0.0/16.
		cpRules = append(cpRules, infrav1.SecurityGroupRule{
			Direction:      infrav1.RuleDirectionIngress,
			Protocol:       protocolTCP,
			PortRangeMin:   ptr.To[int32](6443),
			PortRangeMax:   ptr.To[int32](6443),
			RemoteIPPrefix: "100.125.0.0/16",
		})
	}
	cpRules = append(cpRules,
		// etcd client + peer — node-to-node among control-plane nodes only.
		infrav1.SecurityGroupRule{
			Direction:     infrav1.RuleDirectionIngress,
			Protocol:      protocolTCP,
			PortRangeMin:  ptr.To[int32](2379),
			PortRangeMax:  ptr.To[int32](2380),
			RemoteGroupID: selfSecurityGroup,
		},
		// kubelet API — node-to-node among control-plane nodes. Required for
		// KCP's per-member etcd health check, which port-forwards through the
		// API server to the etcd pod via the target node's kubelet on 10250.
		// Without this, a multi-CP cluster behind one LB reports some etcd
		// members Unhealthy/Unknown and KCP loops on preflight checks.
		infrav1.SecurityGroupRule{
			Direction:     infrav1.RuleDirectionIngress,
			Protocol:      protocolTCP,
			PortRangeMin:  ptr.To[int32](10250),
			PortRangeMax:  ptr.To[int32](10250),
			RemoteGroupID: selfSecurityGroup,
		},
		// SSH
		infrav1.SecurityGroupRule{
			Direction:      infrav1.RuleDirectionIngress,
			Protocol:       protocolTCP,
			PortRangeMin:   ptr.To[int32](22),
			PortRangeMax:   ptr.To[int32](22),
			RemoteIPPrefix: anyIPv4CIDR,
		},
	)
	return []infrav1.SecurityGroupSpec{
		{
			Name:  DefaultControlPlaneSGName(clusterName),
			Rules: cpRules,
		},
		{
			Name: fmt.Sprintf("%s-worker", clusterName),
			Rules: []infrav1.SecurityGroupRule{
				// Intra-cluster node-to-node: pod-to-pod across nodes (CNI
				// overlays like VXLAN/Geneve), kubelet, and any other
				// cluster-internal traffic. Every machine — control-plane and
				// worker alike — is a member of this SG (control-plane
				// machines get it in addition to the CP SG; workers on the
				// built-in defaults get only this one, see
				// defaultSecurityGroupIDs), so a self rule here still covers
				// the whole cluster.
				{
					Direction:     infrav1.RuleDirectionIngress,
					RemoteGroupID: selfSecurityGroup,
				},
				// Node ports
				{
					Direction:      infrav1.RuleDirectionIngress,
					Protocol:       protocolTCP,
					PortRangeMin:   ptr.To[int32](30000),
					PortRangeMax:   ptr.To[int32](32767),
					RemoteIPPrefix: anyIPv4CIDR,
				},
				// SSH
				{
					Direction:      infrav1.RuleDirectionIngress,
					Protocol:       protocolTCP,
					PortRangeMin:   ptr.To[int32](22),
					PortRangeMax:   ptr.To[int32](22),
					RemoteIPPrefix: anyIPv4CIDR,
				},
			},
		},
	}
}
