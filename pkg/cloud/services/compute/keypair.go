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
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"

	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud"
	"github.com/d-velop/cluster-api-provider-otc/pkg/cloud/scope"
	"github.com/opentelekomcloud/gophertelekomcloud/openstack/compute/v2/extensions/keypairs"
	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterctlv1 "sigs.k8s.io/cluster-api/cmd/clusterctl/api/v1alpha3"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// KeyPairName returns the OTC keypair name for a cluster. Namespace-qualified:
// two same-named clusters in different namespaces of one OTC project would
// otherwise share one keypair name, and either cluster's stale-pair
// regeneration would destroy the other's key.
func KeyPairName(namespace, clusterName string) string {
	return fmt.Sprintf("%s-%s-keypair", namespace, clusterName)
}

// PrivateKeySecretName returns the name of the Kubernetes Secret storing the
// generated SSH private key. Single owner of the "-ssh-private-key" literal —
// create (storePrivateKey) and delete (DeleteKeyPairAndSecret) both derive
// from here.
func PrivateKeySecretName(clusterName string) string {
	return clusterName + "-ssh-private-key"
}

// ReconcileKeyPair ensures an SSH keypair exists for the cluster, in both OTC
// and a Kubernetes Secret. The two must be in sync — if either is missing the
// pair is considered stale and both are regenerated, since the private key is
// unrecoverable once the OTC-side record is gone.
func ReconcileKeyPair(ctx context.Context, clusterScope *scope.ClusterScope) (string, error) {
	if clusterScope.OTCClient == nil {
		return "", fmt.Errorf("OTC client not initialized")
	}

	keyName := KeyPairName(clusterScope.Namespace(), clusterScope.Cluster.Name)
	secretName := PrivateKeySecretName(clusterScope.Cluster.Name)
	namespace := clusterScope.Namespace()

	secretExists, err := privateKeySecretExists(ctx, clusterScope.Client, namespace, secretName)
	if err != nil {
		return "", err
	}

	otcKeyName, err := findKeyPairByName(clusterScope.OTCClient, keyName)
	if err != nil {
		return "", err
	}

	if secretExists && otcKeyName != "" {
		return keyName, nil
	}

	// At least one side is missing. Clear any residue on the other so we
	// generate a fresh, matched pair.
	if otcKeyName != "" {
		if err := DeleteKeyPair(clusterScope.OTCClient, keyName); err != nil {
			return "", fmt.Errorf("failed to remove stale keypair %q: %w", keyName, err)
		}
	}
	if secretExists {
		if err := deletePrivateKeySecret(ctx, clusterScope.Client, namespace, secretName); err != nil {
			return "", fmt.Errorf("failed to remove stale SSH secret %q: %w", secretName, err)
		}
	}

	privateKey, publicKey, err := generateSSHKeyPair()
	if err != nil {
		return "", fmt.Errorf("failed to generate SSH keypair: %w", err)
	}

	createOpts := keypairs.CreateOpts{
		Name:      keyName,
		PublicKey: publicKey,
	}
	if _, err := keypairs.Create(clusterScope.OTCClient.Compute, createOpts).Extract(); err != nil {
		return "", fmt.Errorf("failed to create keypair: %w", err)
	}

	if err := storePrivateKey(ctx, clusterScope.Client, namespace, clusterScope.Cluster.Name, privateKey); err != nil {
		return "", fmt.Errorf("failed to store SSH private key: %w", err)
	}

	return keyName, nil
}

// DeleteKeyPairAndSecret tears down the generated per-cluster keypair: the
// OTC-side keypair record and the private-key Secret. Both halves are
// 404-tolerant, so re-running after a partial failure is safe.
func DeleteKeyPairAndSecret(ctx context.Context, clusterScope *scope.ClusterScope) error {
	keyName := KeyPairName(clusterScope.Namespace(), clusterScope.Cluster.Name)
	if err := DeleteKeyPair(clusterScope.OTCClient, keyName); err != nil {
		return fmt.Errorf("delete keypair %q: %w", keyName, err)
	}
	secretName := PrivateKeySecretName(clusterScope.Cluster.Name)
	if err := deletePrivateKeySecret(ctx, clusterScope.Client, clusterScope.Namespace(), secretName); err != nil {
		return fmt.Errorf("delete SSH private key secret %q: %w", secretName, err)
	}
	return nil
}

// deletePrivateKeySecret removes the stored SSH private key Secret.
func deletePrivateKeySecret(ctx context.Context, k8sClient client.Client, namespace, name string) error {
	err := k8sClient.Delete(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
	})
	if k8serrors.IsNotFound(err) {
		return nil
	}
	return err
}

// privateKeySecretExists reports whether the SSH private key Secret is already present.
func privateKeySecretExists(ctx context.Context, k8sClient client.Client, namespace, name string) (bool, error) {
	existing := &corev1.Secret{}
	err := k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, existing)
	if err == nil {
		return true, nil
	}
	if k8serrors.IsNotFound(err) {
		return false, nil
	}
	return false, fmt.Errorf("failed to check for SSH secret: %w", err)
}

// findKeyPairByName searches for a keypair by name
func findKeyPairByName(otcClient *cloud.Client, name string) (string, error) {
	allPages, err := keypairs.List(otcClient.Compute).AllPages()
	if err != nil {
		return "", fmt.Errorf("failed to list keypairs: %w", err)
	}

	keyList, err := keypairs.ExtractKeyPairs(allPages)
	if err != nil {
		return "", fmt.Errorf("failed to extract keypairs: %w", err)
	}

	for _, key := range keyList {
		if key.Name == name {
			return key.Name, nil
		}
	}

	return "", nil
}

// DeleteKeyPair deletes a keypair. 404-tolerant.
func DeleteKeyPair(otcClient *cloud.Client, keyName string) error {
	if otcClient == nil {
		return fmt.Errorf("OTC client not initialized")
	}

	if keyName == "" {
		return nil
	}

	err := keypairs.Delete(otcClient.Compute, keyName).ExtractErr()
	if IsNotFoundError(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to delete keypair: %w", err)
	}
	return nil
}

// generateSSHKeyPair generates a new RSA SSH keypair
func generateSSHKeyPair() (privateKey string, publicKey string, err error) {
	// Generate RSA private key
	rsaKey, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		return "", "", fmt.Errorf("failed to generate RSA key: %w", err)
	}

	// Encode private key to PEM
	privateKeyPEM := &pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(rsaKey),
	}
	privateKeyBytes := pem.EncodeToMemory(privateKeyPEM)

	// Generate public key in SSH format
	sshPublicKey, err := ssh.NewPublicKey(&rsaKey.PublicKey)
	if err != nil {
		return "", "", fmt.Errorf("failed to generate SSH public key: %w", err)
	}

	publicKeyBytes := ssh.MarshalAuthorizedKey(sshPublicKey)

	return string(privateKeyBytes), string(publicKeyBytes), nil
}

// storePrivateKey saves the SSH private key to a Kubernetes Secret.
// Named "<clusterName>-ssh-private-key" in the cluster's namespace.
// Idempotent: if the Secret already exists, it is left unchanged.
func storePrivateKey(ctx context.Context, k8sClient client.Client, namespace, clusterName, privateKey string) error {
	secretName := clusterName + "-ssh-private-key"
	existing := &corev1.Secret{}
	err := k8sClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: secretName}, existing)
	if err == nil {
		return nil
	}
	if !k8serrors.IsNotFound(err) {
		return fmt.Errorf("failed to check for SSH secret: %w", err)
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: namespace,
			// The Secret sits outside the CAPI ownership graph, so clusterctl
			// move only pivots it when labeled. Without it the new management
			// cluster hits the stale-pair rule (Secret missing, OTC key
			// present) and regenerates the keypair.
			Labels: map[string]string{clusterctlv1.ClusterctlMoveLabel: ""},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"private-key": []byte(privateKey),
		},
	}
	if err := k8sClient.Create(ctx, secret); err != nil {
		return fmt.Errorf("failed to create SSH private key secret: %w", err)
	}
	return nil
}
