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
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrav1 "github.com/d-velop/cluster-api-provider-otc/api/v1beta1"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	"k8s.io/client-go/tools/record"
)

func TestRenderCSICloudConf(t *testing.T) {
	got := renderCSICloudConf(cloud.Credentials{
		AccessKey:   "AKIA",
		SecretKey:   "S3CR3T",
		DomainName:  "OTC-EU-DE-000000000010000XXXXX",
		Region:      "eu-de",
		ProjectName: "eu-de_capi-dev",
	})
	want := `[Global]
access-key   = AKIA
secret-key   = S3CR3T
domain-name  = OTC-EU-DE-000000000010000XXXXX
region       = eu-de
project-name = eu-de_capi-dev
`
	if got != want {
		t.Errorf("renderCSICloudConf mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

// csiTestScope mirrors ccmTestScope but labels on csi: otc and needs no
// network status (the CSI cloud.conf carries no VPC/subnet data).
func csiTestScope(t *testing.T, labeled bool, withIdentity bool) *scope.ClusterScope {
	t.Helper()
	scheme := ccmConfigScheme(t) // shared scheme builder; no CSI-specific types
	labels := map[string]string{}
	if labeled {
		labels[csiLabelKey] = csiLabelValue
	}
	cluster := &clusterv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test-cl", Namespace: "default", Labels: labels},
	}
	otcCluster := &infrav1.OTCCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test-cl", Namespace: "default"},
		Spec:       infrav1.OTCClusterSpec{Region: "eu-de"},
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

func TestReconcileCSIConfigSkipsUnlabeled(t *testing.T) {
	cs := csiTestScope(t, false, true)
	called := false
	r := &OTCClusterReconciler{
		Recorder: record.NewFakeRecorder(24),
		workloadClientFor: func(context.Context, *scope.ClusterScope) (client.Client, error) {
			called = true
			return nil, nil
		},
	}
	requeue, err := r.reconcileAddonConfig(context.Background(), cs, r.csiAddon())
	if err != nil || requeue {
		t.Fatalf("unlabeled: requeue=%v err=%v, want false/nil", requeue, err)
	}
	if called {
		t.Error("workload client must not be built for unlabeled clusters")
	}
}

func TestReconcileCSIConfigWritesSecret(t *testing.T) {
	cs := csiTestScope(t, true, true)
	workload := ctrlfake.NewClientBuilder().WithScheme(ccmConfigScheme(t)).Build()
	r := &OTCClusterReconciler{
		Recorder: record.NewFakeRecorder(24),
		workloadClientFor: func(context.Context, *scope.ClusterScope) (client.Client, error) {
			return workload, nil
		},
	}
	requeue, err := r.reconcileAddonConfig(context.Background(), cs, r.csiAddon())
	if err != nil || requeue {
		t.Fatalf("write: requeue=%v err=%v, want false/nil", requeue, err)
	}
	sec := &corev1.Secret{}
	if err := workload.Get(context.Background(),
		client.ObjectKey{Namespace: csiConfigSecretNamespace, Name: csiConfigSecretName}, sec); err != nil {
		t.Fatalf("workload secret missing: %v", err)
	}
	conf := string(sec.Data["cloud.conf"])
	for _, want := range []string{
		"access-key   = AKIA",
		"project-name = eu-de_capi-dev",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("cloud.conf missing %q; got:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "[LoadBalancer]") {
		t.Error("CSI cloud.conf must not carry a [LoadBalancer] section")
	}
	cond := findClusterCondition(cs.OTCCluster, infrav1.ConditionCSIConfigReady)
	if cond == nil || cond.Status != metav1.ConditionTrue {
		t.Errorf("CSIConfigReady condition = %+v, want True", cond)
	}
}

func TestReconcileCSIConfigRequeuesWhileUnreachable(t *testing.T) {
	cs := csiTestScope(t, true, true)
	r := &OTCClusterReconciler{
		Recorder: record.NewFakeRecorder(24),
		workloadClientFor: func(context.Context, *scope.ClusterScope) (client.Client, error) {
			return nil, fmt.Errorf("connection refused")
		},
	}
	requeue, err := r.reconcileAddonConfig(context.Background(), cs, r.csiAddon())
	if err != nil {
		t.Fatalf("unreachable workload must not be an error, got %v", err)
	}
	if !requeue {
		t.Fatal("unreachable workload must request a requeue")
	}
	cond := findClusterCondition(cs.OTCCluster, infrav1.ConditionCSIConfigReady)
	if cond == nil || cond.Status != metav1.ConditionFalse {
		t.Errorf("condition = %+v, want False while waiting", cond)
	}
	if strings.Contains(cond.Message, "S3CR3T") || strings.Contains(cond.Message, "AKIA") {
		t.Error("condition message leaks credentials")
	}
}

func TestReconcileCSIConfigMissingIdentityRefErrors(t *testing.T) {
	cs := csiTestScope(t, true, false)
	r := &OTCClusterReconciler{Recorder: record.NewFakeRecorder(24)}
	_, err := r.reconcileAddonConfig(context.Background(), cs, r.csiAddon())
	if err == nil {
		t.Fatal("expected an error when the OTCCluster has no identityRef")
	}
}

func TestReconcileCSIConfigSkipsWhenConditionTrue(t *testing.T) {
	cs := csiTestScope(t, true, true)
	setClusterCondition(cs.OTCCluster, infrav1.ConditionCSIConfigReady, metav1.ConditionTrue, infrav1.ReasonReconciled, "")
	cs.OTCCluster.Status.CSIConfigCredentialsRevision = credentialsRevision(t, cs)
	called := false
	r := &OTCClusterReconciler{
		Recorder: record.NewFakeRecorder(24),
		workloadClientFor: func(context.Context, *scope.ClusterScope) (client.Client, error) {
			called = true
			return nil, nil
		},
	}
	requeue, err := r.reconcileAddonConfig(context.Background(), cs, r.csiAddon())
	if err != nil || requeue {
		t.Fatalf("already-done: requeue=%v err=%v, want false/nil", requeue, err)
	}
	if called {
		t.Error("workload client must not be built once CSIConfigReady is True and credentials are unchanged")
	}
}

func TestReconcileCSIConfigRerendersOnCredentialRotation(t *testing.T) {
	cs := csiTestScope(t, true, true)
	workload := ctrlfake.NewClientBuilder().WithScheme(ccmConfigScheme(t)).Build()
	r := &OTCClusterReconciler{
		Recorder: record.NewFakeRecorder(24),
		workloadClientFor: func(context.Context, *scope.ClusterScope) (client.Client, error) {
			return workload, nil
		},
	}
	if _, err := r.reconcileAddonConfig(context.Background(), cs, r.csiAddon()); err != nil {
		t.Fatalf("initial write: %v", err)
	}
	firstRevision := cs.OTCCluster.Status.CSIConfigCredentialsRevision
	if firstRevision == "" {
		t.Fatal("initial write must record the credentials Secret revision")
	}

	rotateCredentials(t, cs, "AKIA-ROTATED")
	requeue, err := r.reconcileAddonConfig(context.Background(), cs, r.csiAddon())
	if err != nil || requeue {
		t.Fatalf("post-rotation: requeue=%v err=%v, want false/nil", requeue, err)
	}
	sec := &corev1.Secret{}
	if err := workload.Get(context.Background(),
		client.ObjectKey{Namespace: csiConfigSecretNamespace, Name: csiConfigSecretName}, sec); err != nil {
		t.Fatalf("workload secret missing: %v", err)
	}
	if !strings.Contains(string(sec.Data["cloud.conf"]), "access-key   = AKIA-ROTATED") {
		t.Error("rotated accessKey did not propagate into the workload cloud.conf")
	}
	if cs.OTCCluster.Status.CSIConfigCredentialsRevision == firstRevision {
		t.Error("credentials revision must advance after a rotation re-render")
	}
}

// TestAddonConfigTailCCMErrorDoesNotSkipCSI proves the two config writers are
// decoupled: with both labels set but no network status, the CCM writer
// errors (its cloud.conf needs VPC/subnet) while the CSI writer — which has
// no network dependency — must still write its Secret in the same reconcile.
func TestAddonConfigTailCCMErrorDoesNotSkipCSI(t *testing.T) {
	cs := csiTestScope(t, true, true)
	cs.Cluster.Labels[ccmLabelKey] = ccmLabelValue
	workload := ctrlfake.NewClientBuilder().WithScheme(ccmConfigScheme(t)).Build()
	r := &OTCClusterReconciler{
		Recorder: record.NewFakeRecorder(24),
		workloadClientFor: func(context.Context, *scope.ClusterScope) (client.Client, error) {
			return workload, nil
		},
	}
	_, err := r.addonConfigTail(context.Background(), cs)
	if err == nil {
		t.Fatal("expected the CCM network-not-reconciled error to propagate")
	}
	sec := &corev1.Secret{}
	if err := workload.Get(context.Background(),
		client.ObjectKey{Namespace: csiConfigSecretNamespace, Name: csiConfigSecretName}, sec); err != nil {
		t.Fatalf("CSI secret must be written despite the CCM error: %v", err)
	}
	ccmCond := findClusterCondition(cs.OTCCluster, infrav1.ConditionCCMConfigReady)
	if ccmCond == nil || ccmCond.Status != metav1.ConditionFalse {
		t.Errorf("CCMConfigReady = %+v, want False", ccmCond)
	}
	csiCond := findClusterCondition(cs.OTCCluster, infrav1.ConditionCSIConfigReady)
	if csiCond == nil || csiCond.Status != metav1.ConditionTrue {
		t.Errorf("CSIConfigReady = %+v, want True", csiCond)
	}
}
