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
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	"k8s.io/client-go/tools/record"
)

func TestRenderCCMCloudConf(t *testing.T) {
	got := renderCCMCloudConf(ccmCloudConf{
		Credentials: cloud.Credentials{
			AccessKey:   "AKIA",
			SecretKey:   "S3CR3T",
			DomainName:  "OTC-EU-DE-000000000010000XXXXX",
			Region:      "eu-de",
			ProjectName: "eu-de_capi-dev",
		},
		SubnetID:    "11111111-2222-3333-4444-555555555555",
		NetworkID:   "66666666-7777-8888-9999-000000000000",
		ClusterName: "test-cluster",
	})
	want := `[Global]
access-key   = AKIA
secret-key   = S3CR3T
domain-name  = OTC-EU-DE-000000000010000XXXXX
region       = eu-de
project-name = eu-de_capi-dev

[LoadBalancer]
subnet-id      = 11111111-2222-3333-4444-555555555555
network-id     = 66666666-7777-8888-9999-000000000000
bandwidth-mbit = 100
cluster-name   = test-cluster
`
	if got != want {
		t.Errorf("renderCCMCloudConf mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

// ccmConfigScheme mirrors infraScheme/credentialsScheme (this package has
// no shared package-level scheme; every test file builds its own).
func ccmConfigScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		corev1.AddToScheme, clusterv1.AddToScheme, infrav1.AddToScheme,
	} {
		if err := add(s); err != nil {
			t.Fatalf("add to scheme: %v", err)
		}
	}
	return s
}

const (
	testNeutronNetworkID = "neutron-net-1"
	testNeutronSubnetID  = "neutron-sub-1"
)

func ccmTestScope(t *testing.T, labeled bool, withIdentity bool) *scope.ClusterScope {
	t.Helper()
	scheme := ccmConfigScheme(t)
	labels := map[string]string{}
	if labeled {
		labels[ccmLabelKey] = ccmLabelValue
	}
	cluster := &clusterv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test-cl", Namespace: "default", Labels: labels},
	}
	otcCluster := &infrav1.OTCCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test-cl", Namespace: "default"},
		Spec:       infrav1.OTCClusterSpec{Region: "eu-de"},
		Status: infrav1.OTCClusterStatus{
			Network: infrav1.NetworkStatus{
				VPCID:   "vpc-1",
				Subnets: []infrav1.SubnetSpec{{ID: "vpc-subnet-1", Name: "test-cl-subnet", CIDR: "192.168.1.0/24"}},
			},
		},
	}
	if withIdentity {
		otcCluster.Spec.IdentityRef = &infrav1.OTCIdentityReference{Name: "otc-credentials"}
	}
	credsSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "otc-credentials", Namespace: "default"},
		Data: map[string][]byte{
			"accessKey":   []byte("AKIA"),
			"secretKey":   []byte("S3CR3T"),
			"domainName":  []byte("OTC-EU-DE-000000000010000XXXXX"),
			"projectName": []byte("eu-de_capi-dev"),
		},
	}
	mgmt := ctrlfake.NewClientBuilder().WithScheme(scheme).WithObjects(cluster, otcCluster, credsSecret).
		WithStatusSubresource(otcCluster).Build()
	// The OTC client is injected (never used: every OTC lookup goes through
	// a reconciler seam), so no identityRef is needed to build the scope.
	return mustClusterScope(t, scope.ClusterScopeParams{
		Client: mgmt, Cluster: cluster, OTCCluster: otcCluster, OTCClient: &cloud.Client{},
	})
}

func findClusterCondition(otcCluster *infrav1.OTCCluster, condType string) *metav1.Condition {
	for i := range otcCluster.Status.Conditions {
		if otcCluster.Status.Conditions[i].Type == condType {
			return &otcCluster.Status.Conditions[i]
		}
	}
	return nil
}

func TestReconcileCCMConfigSkipsUnlabeled(t *testing.T) {
	cs := ccmTestScope(t, false, true)
	called := false
	r := &OTCClusterReconciler{
		Recorder: record.NewFakeRecorder(24),
		workloadClientFor: func(context.Context, *scope.ClusterScope) (client.Client, error) {
			called = true
			return nil, nil
		},
	}
	requeue, err := r.reconcileAddonConfig(context.Background(), cs, r.ccmAddon())
	if err != nil || requeue {
		t.Fatalf("unlabeled: requeue=%v err=%v, want false/nil", requeue, err)
	}
	if called {
		t.Error("workload client must not be built for unlabeled clusters")
	}
}

func TestReconcileCCMConfigWritesSecret(t *testing.T) {
	cs := ccmTestScope(t, true, true)
	workload := ctrlfake.NewClientBuilder().WithScheme(ccmConfigScheme(t)).Build()
	r := &OTCClusterReconciler{
		Recorder: record.NewFakeRecorder(24),
		workloadClientFor: func(context.Context, *scope.ClusterScope) (client.Client, error) {
			return workload, nil
		},
		neutronIDsFor: func(_ *scope.ClusterScope, vpcID, subnetID string) (string, string, error) {
			if vpcID != "vpc-1" || subnetID != "vpc-subnet-1" {
				t.Errorf("neutron lookup got vpc=%q subnet=%q", vpcID, subnetID)
			}
			return testNeutronNetworkID, testNeutronSubnetID, nil
		},
	}
	requeue, err := r.reconcileAddonConfig(context.Background(), cs, r.ccmAddon())
	if err != nil || requeue {
		t.Fatalf("write: requeue=%v err=%v, want false/nil", requeue, err)
	}
	sec := &corev1.Secret{}
	if err := workload.Get(context.Background(),
		client.ObjectKey{Namespace: ccmConfigSecretNamespace, Name: ccmConfigSecretName}, sec); err != nil {
		t.Fatalf("workload secret missing: %v", err)
	}
	conf := string(sec.Data["cloud.conf"])
	for _, want := range []string{
		"access-key   = AKIA",
		"project-name = eu-de_capi-dev",
		"subnet-id      = " + testNeutronSubnetID,
		"network-id     = " + testNeutronNetworkID,
		"cluster-name   = test-cl",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("cloud.conf missing %q; got:\n%s", want, conf)
		}
	}
	cond := findClusterCondition(cs.OTCCluster, infrav1.ConditionCCMConfigReady)
	if cond == nil || cond.Status != metav1.ConditionTrue {
		t.Errorf("CCMConfigReady condition = %+v, want True", cond)
	}
}

func TestReconcileCCMConfigRequeuesWhileUnreachable(t *testing.T) {
	cs := ccmTestScope(t, true, true)
	r := &OTCClusterReconciler{
		Recorder: record.NewFakeRecorder(24),
		workloadClientFor: func(context.Context, *scope.ClusterScope) (client.Client, error) {
			return nil, fmt.Errorf("connection refused")
		},
		neutronIDsFor: func(*scope.ClusterScope, string, string) (string, string, error) {
			return testNeutronNetworkID, testNeutronSubnetID, nil
		},
	}
	requeue, err := r.reconcileAddonConfig(context.Background(), cs, r.ccmAddon())
	if err != nil {
		t.Fatalf("unreachable workload must not be an error, got %v", err)
	}
	if !requeue {
		t.Fatal("unreachable workload must request a requeue")
	}
	cond := findClusterCondition(cs.OTCCluster, infrav1.ConditionCCMConfigReady)
	if cond == nil || cond.Status != metav1.ConditionFalse {
		t.Errorf("condition = %+v, want False while waiting", cond)
	}
	if strings.Contains(cond.Message, "S3CR3T") || strings.Contains(cond.Message, "AKIA") {
		t.Error("condition message leaks credentials")
	}
}

func TestReconcileCCMConfigMissingIdentityRefErrors(t *testing.T) {
	cs := ccmTestScope(t, true, false)
	r := &OTCClusterReconciler{Recorder: record.NewFakeRecorder(24)}
	_, err := r.reconcileAddonConfig(context.Background(), cs, r.ccmAddon())
	if err == nil {
		t.Fatal("expected an error when the OTCCluster has no identityRef")
	}
}

// credentialsRevision reads the otc-credentials Secret back from the fake
// management client and returns its resourceVersion.
func credentialsRevision(t *testing.T, cs *scope.ClusterScope) string {
	t.Helper()
	creds := &corev1.Secret{}
	if err := cs.Get(context.Background(),
		client.ObjectKey{Namespace: "default", Name: "otc-credentials"}, creds); err != nil {
		t.Fatalf("reading credentials secret: %v", err)
	}
	return creds.ResourceVersion
}

// rotateCredentials updates the otc-credentials Secret's accessKey (bumping
// its resourceVersion, as a real rotation would).
func rotateCredentials(t *testing.T, cs *scope.ClusterScope, newAccessKey string) {
	t.Helper()
	creds := &corev1.Secret{}
	if err := cs.Get(context.Background(),
		client.ObjectKey{Namespace: "default", Name: "otc-credentials"}, creds); err != nil {
		t.Fatalf("reading credentials secret: %v", err)
	}
	creds.Data["accessKey"] = []byte(newAccessKey)
	if err := cs.Update(context.Background(), creds); err != nil {
		t.Fatalf("rotating credentials secret: %v", err)
	}
}

func TestReconcileCCMConfigSkipsWhenConditionTrue(t *testing.T) {
	cs := ccmTestScope(t, true, true)
	setClusterCondition(cs.OTCCluster, infrav1.ConditionCCMConfigReady, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
	cs.OTCCluster.Status.CCMConfigCredentialsRevision = credentialsRevision(t, cs)
	called := false
	r := &OTCClusterReconciler{
		Recorder: record.NewFakeRecorder(24),
		workloadClientFor: func(context.Context, *scope.ClusterScope) (client.Client, error) {
			called = true
			return nil, nil
		},
	}
	requeue, err := r.reconcileAddonConfig(context.Background(), cs, r.ccmAddon())
	if err != nil || requeue {
		t.Fatalf("already-done: requeue=%v err=%v, want false/nil", requeue, err)
	}
	if called {
		t.Error("workload client must not be built once CCMConfigReady is True and credentials are unchanged")
	}
}

func TestReconcileCCMConfigRerendersOnCredentialRotation(t *testing.T) {
	cs := ccmTestScope(t, true, true)
	workload := ctrlfake.NewClientBuilder().WithScheme(ccmConfigScheme(t)).Build()
	r := &OTCClusterReconciler{
		Recorder: record.NewFakeRecorder(24),
		workloadClientFor: func(context.Context, *scope.ClusterScope) (client.Client, error) {
			return workload, nil
		},
		neutronIDsFor: func(*scope.ClusterScope, string, string) (string, string, error) {
			return testNeutronNetworkID, testNeutronSubnetID, nil
		},
	}
	if _, err := r.reconcileAddonConfig(context.Background(), cs, r.ccmAddon()); err != nil {
		t.Fatalf("initial write: %v", err)
	}
	firstRevision := cs.OTCCluster.Status.CCMConfigCredentialsRevision
	if firstRevision == "" {
		t.Fatal("initial write must record the credentials Secret revision")
	}

	rotateCredentials(t, cs, "AKIA-ROTATED")
	requeue, err := r.reconcileAddonConfig(context.Background(), cs, r.ccmAddon())
	if err != nil || requeue {
		t.Fatalf("post-rotation: requeue=%v err=%v, want false/nil", requeue, err)
	}
	sec := &corev1.Secret{}
	if err := workload.Get(context.Background(),
		client.ObjectKey{Namespace: ccmConfigSecretNamespace, Name: ccmConfigSecretName}, sec); err != nil {
		t.Fatalf("workload secret missing: %v", err)
	}
	if !strings.Contains(string(sec.Data["cloud.conf"]), "access-key   = AKIA-ROTATED") {
		t.Error("rotated accessKey did not propagate into the workload cloud.conf")
	}
	if cs.OTCCluster.Status.CCMConfigCredentialsRevision == firstRevision {
		t.Error("credentials revision must advance after a rotation re-render")
	}
}
