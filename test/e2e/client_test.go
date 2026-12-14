package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"

	keycloakv1beta1 "github.com/Hostzero-GmbH/keycloak-operator/api/v1beta1"
	"github.com/Hostzero-GmbH/keycloak-operator/internal/keycloak"
)

func TestKeycloakClientE2E(t *testing.T) {
	skipIfNoCluster(t)

	instanceName, _ := getOrCreateInstance(t)
	realmName := createTestRealm(t, instanceName, "client")

	t.Run("ConfidentialClient", func(t *testing.T) {
		// Create confidential client with service account
		clientName := fmt.Sprintf("confidential-client-%d", time.Now().UnixNano())
		clientDef := rawJSON(`{
			"name": "Confidential Client",
			"enabled": true,
			"publicClient": false,
			"standardFlowEnabled": true,
			"serviceAccountsEnabled": true,
			"directAccessGrantsEnabled": true
		}`)
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clientName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:   strPtr(clientName),
				Definition: &clientDef,
				ClientSecretRef: &keycloakv1beta1.ClientSecretRefSpec{
					Name: clientName + "-secret",
				},
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, kcClient)
		})

		// Wait for client to be ready
		err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			updated := &keycloakv1beta1.KeycloakClient{}
			if err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      kcClient.Name,
				Namespace: kcClient.Namespace,
			}, updated); err != nil {
				return false, nil
			}
			return updated.Status.Ready, nil
		})
		require.NoError(t, err, "Confidential client did not become ready")
		t.Logf("Confidential client %s is ready", clientName)

		// Verify secret was created with credentials
		secret := &corev1.Secret{}
		err = wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			if err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      clientName + "-secret",
				Namespace: testNamespace,
			}, secret); err != nil {
				return false, nil
			}
			return true, nil
		})
		require.NoError(t, err, "Client secret was not created")
		require.Contains(t, secret.Data, "client-id", "Secret should contain client-id")
		require.Contains(t, secret.Data, "client-secret", "Secret should contain client-secret")
		require.NotEmpty(t, secret.Data["client-secret"], "client-secret should not be empty")
		t.Logf("Confidential client secret created with keys: %v", getSecretKeys(secret))
	})

	t.Run("PublicClient", func(t *testing.T) {
		// Create public client (no secret should be generated)
		clientName := fmt.Sprintf("public-client-%d", time.Now().UnixNano())
		clientDef := rawJSON(`{
			"name": "Public Client",
			"enabled": true,
			"publicClient": true,
			"standardFlowEnabled": true,
			"directAccessGrantsEnabled": true,
			"redirectUris": ["http://localhost:8080/*"]
		}`)
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clientName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:   strPtr(clientName),
				Definition: &clientDef,
				// No ClientSecretRef specified - public clients don't have secrets
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, kcClient)
		})

		// Wait for client to be ready
		err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			updated := &keycloakv1beta1.KeycloakClient{}
			if err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      kcClient.Name,
				Namespace: kcClient.Namespace,
			}, updated); err != nil {
				return false, nil
			}
			return updated.Status.Ready, nil
		})
		require.NoError(t, err, "Public client did not become ready")
		t.Logf("Public client %s is ready", clientName)

		// Verify NO secret was created for public client
		secret := &corev1.Secret{}
		err = k8sClient.Get(ctx, types.NamespacedName{
			Name:      clientName + "-secret",
			Namespace: testNamespace,
		}, secret)
		require.True(t, errors.IsNotFound(err), "Public client should NOT have a secret created")
		t.Log("Verified: No secret created for public client")
	})

	t.Run("PublicClientWithSecretRef", func(t *testing.T) {
		// Public client that opts in to a Secret via ClientSecretRef. The
		// Secret should be materialised but only carry the client-id key —
		// public clients have no client_secret. Matches the legacy operator
		// behaviour relied on by consumers using envFrom: secretRef for the
		// client-id.
		clientName := fmt.Sprintf("public-client-secref-%d", time.Now().UnixNano())
		clientDef := rawJSON(`{
			"name": "Public Client With Secret Ref",
			"enabled": true,
			"publicClient": true,
			"standardFlowEnabled": true,
			"redirectUris": ["http://localhost:8080/*"]
		}`)
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clientName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:   strPtr(clientName),
				Definition: &clientDef,
				ClientSecretRef: &keycloakv1beta1.ClientSecretRefSpec{
					Name: clientName + "-secret",
				},
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, kcClient)
		})

		// Wait for client to be ready
		err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			updated := &keycloakv1beta1.KeycloakClient{}
			if err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      kcClient.Name,
				Namespace: kcClient.Namespace,
			}, updated); err != nil {
				return false, nil
			}
			return updated.Status.Ready, nil
		})
		require.NoError(t, err, "Public client with SecretRef did not become ready")

		// Verify secret was created with client-id only
		secret := &corev1.Secret{}
		err = wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			if err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      clientName + "-secret",
				Namespace: testNamespace,
			}, secret); err != nil {
				return false, nil
			}
			return true, nil
		})
		require.NoError(t, err, "Secret was not created for public client with ClientSecretRef")
		require.Contains(t, secret.Data, "client-id", "Secret should contain client-id")
		require.Equal(t, clientName, string(secret.Data["client-id"]), "client-id value should match clientId")
		require.NotContains(t, secret.Data, "client-secret", "Public client Secret must not contain client-secret key")
		t.Logf("Public client Secret created with keys: %v", getSecretKeys(secret))
	})

	t.Run("BearerOnlyClient", func(t *testing.T) {
		// Create bearer-only client (for backend services)
		clientName := fmt.Sprintf("bearer-client-%d", time.Now().UnixNano())
		clientDef := rawJSON(`{
			"name": "Bearer Only Client",
			"enabled": true,
			"publicClient": false,
			"bearerOnly": true
		}`)
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clientName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:   strPtr(clientName),
				Definition: &clientDef,
				// Bearer-only clients don't need secrets stored
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, kcClient)
		})

		// Wait for client to be ready
		err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			updated := &keycloakv1beta1.KeycloakClient{}
			if err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      kcClient.Name,
				Namespace: kcClient.Namespace,
			}, updated); err != nil {
				return false, nil
			}
			return updated.Status.Ready, nil
		})
		require.NoError(t, err, "Bearer-only client did not become ready")
		t.Logf("Bearer-only client %s is ready", clientName)
	})

	t.Run("ClientWithCustomSecretKeys", func(t *testing.T) {
		// Create client with custom secret key names
		clientName := fmt.Sprintf("custom-keys-client-%d", time.Now().UnixNano())
		clientDef := rawJSON(`{
			"name": "Custom Keys Client",
			"enabled": true,
			"publicClient": false,
			"serviceAccountsEnabled": true
		}`)
		customIdKey := "OIDC_CLIENT_ID"
		customSecretKey := "OIDC_CLIENT_SECRET"
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clientName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:   strPtr(clientName),
				Definition: &clientDef,
				ClientSecretRef: &keycloakv1beta1.ClientSecretRefSpec{
					Name:            clientName + "-secret",
					ClientIdKey:     &customIdKey,
					ClientSecretKey: &customSecretKey,
				},
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, kcClient)
		})

		// Wait for client to be ready
		err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			updated := &keycloakv1beta1.KeycloakClient{}
			if err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      kcClient.Name,
				Namespace: kcClient.Namespace,
			}, updated); err != nil {
				return false, nil
			}
			return updated.Status.Ready, nil
		})
		require.NoError(t, err, "Client with custom keys did not become ready")

		// Verify secret has custom key names
		secret := &corev1.Secret{}
		err = wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			if err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      clientName + "-secret",
				Namespace: testNamespace,
			}, secret); err != nil {
				return false, nil
			}
			return true, nil
		})
		require.NoError(t, err, "Client secret was not created")
		require.Contains(t, secret.Data, "OIDC_CLIENT_ID", "Secret should contain custom client-id key")
		require.Contains(t, secret.Data, "OIDC_CLIENT_SECRET", "Secret should contain custom client-secret key")
		t.Logf("Custom keys client secret created with keys: %v", getSecretKeys(secret))
	})

	t.Run("InvalidRealmRef", func(t *testing.T) {
		clientName := fmt.Sprintf("invalid-realm-client-%d", time.Now().UnixNano())
		clientDef := rawJSON(`{
			"enabled": true
		}`)
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clientName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: "non-existent-realm"},
				ClientId:   strPtr(clientName),
				Definition: &clientDef,
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, kcClient)
		})

		// Wait and verify the client is NOT ready
		time.Sleep(5 * time.Second)
		updated := &keycloakv1beta1.KeycloakClient{}
		err := k8sClient.Get(ctx, types.NamespacedName{
			Name:      clientName,
			Namespace: testNamespace,
		}, updated)
		require.NoError(t, err)
		require.False(t, updated.Status.Ready, "Client with invalid realm ref should not be ready")
		t.Logf("Client correctly failed with invalid realm ref, message: %s", updated.Status.Message)
	})

	t.Run("MissingClientIdRejected", func(t *testing.T) {
		// No spec.clientId: it is required, so the apiserver must reject this.
		clientName := fmt.Sprintf("no-clientid-client-%d", time.Now().UnixNano())
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clientName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef: &keycloakv1beta1.ResourceRef{Name: realmName},
				// No clientId and no definition.
			},
		}
		err := k8sClient.Create(ctx, kcClient)
		require.Error(t, err, "creating a client without spec.clientId must be rejected")
		if err == nil {
			t.Cleanup(func() { k8sClient.Delete(ctx, kcClient) })
		}
		t.Logf("Client without clientId correctly rejected: %v", err)
	})

	t.Run("ClientWithPreExistingSecret", func(t *testing.T) {
		// Create a pre-existing secret with known values
		clientName := fmt.Sprintf("preexisting-secret-client-%d", time.Now().UnixNano())
		secretName := clientName + "-secret"
		knownSecret := "my-predefined-secret-value"

		// Create the secret first
		preExistingSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      secretName,
				Namespace: testNamespace,
			},
			Data: map[string][]byte{
				"client-id":     []byte(clientName),
				"client-secret": []byte(knownSecret),
			},
		}
		require.NoError(t, k8sClient.Create(ctx, preExistingSecret))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, preExistingSecret)
		})

		// Create KeycloakClient with create=false (strict mode)
		clientDef := rawJSON(`{
			"name": "Pre-existing Secret Client",
			"enabled": true,
			"publicClient": false,
			"serviceAccountsEnabled": true
		}`)
		createFalse := false
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clientName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:   strPtr(clientName),
				Definition: &clientDef,
				ClientSecretRef: &keycloakv1beta1.ClientSecretRefSpec{
					Name:   secretName,
					Create: &createFalse,
				},
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, kcClient)
		})

		// Wait for client to be ready
		err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			updated := &keycloakv1beta1.KeycloakClient{}
			if err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      kcClient.Name,
				Namespace: kcClient.Namespace,
			}, updated); err != nil {
				return false, nil
			}
			return updated.Status.Ready, nil
		})
		require.NoError(t, err, "Client with pre-existing secret did not become ready")
		t.Logf("Client with pre-existing secret %s is ready", clientName)

		// Verify the secret still has the original value (not overwritten)
		secret := &corev1.Secret{}
		err = k8sClient.Get(ctx, types.NamespacedName{
			Name:      secretName,
			Namespace: testNamespace,
		}, secret)
		require.NoError(t, err)
		require.Equal(t, knownSecret, string(secret.Data["client-secret"]), "Pre-existing secret should not be overwritten")
		t.Log("Verified: Pre-existing secret value was preserved")
	})

	t.Run("ClientWithPreExistingSecretCustomKeys", func(t *testing.T) {
		// Create a pre-existing secret with custom key names
		clientName := fmt.Sprintf("preexisting-customkeys-client-%d", time.Now().UnixNano())
		secretName := clientName + "-secret"
		knownSecret := "my-custom-key-secret-value"
		customIdKey := "MY_CLIENT_ID"
		customSecretKey := "MY_CLIENT_SECRET"

		// Create the secret first with custom keys
		preExistingSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      secretName,
				Namespace: testNamespace,
			},
			Data: map[string][]byte{
				customIdKey:     []byte(clientName),
				customSecretKey: []byte(knownSecret),
			},
		}
		require.NoError(t, k8sClient.Create(ctx, preExistingSecret))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, preExistingSecret)
		})

		// Create KeycloakClient with create=false and custom keys
		clientDef := rawJSON(`{
			"name": "Pre-existing Secret Custom Keys Client",
			"enabled": true,
			"publicClient": false,
			"serviceAccountsEnabled": true
		}`)
		createFalse := false
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clientName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:   strPtr(clientName),
				Definition: &clientDef,
				ClientSecretRef: &keycloakv1beta1.ClientSecretRefSpec{
					Name:            secretName,
					ClientIdKey:     &customIdKey,
					ClientSecretKey: &customSecretKey,
					Create:          &createFalse,
				},
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, kcClient)
		})

		// Wait for client to be ready
		err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			updated := &keycloakv1beta1.KeycloakClient{}
			if err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      kcClient.Name,
				Namespace: kcClient.Namespace,
			}, updated); err != nil {
				return false, nil
			}
			return updated.Status.Ready, nil
		})
		require.NoError(t, err, "Client with pre-existing secret (custom keys) did not become ready")
		t.Logf("Client with pre-existing secret (custom keys) %s is ready", clientName)
	})

	t.Run("ClientWithMissingSecretStrictMode", func(t *testing.T) {
		// Create KeycloakClient with create=false but no pre-existing secret
		clientName := fmt.Sprintf("missing-secret-strict-client-%d", time.Now().UnixNano())
		secretName := clientName + "-nonexistent-secret"

		clientDef := rawJSON(`{
			"name": "Missing Secret Strict Mode Client",
			"enabled": true,
			"publicClient": false
		}`)
		createFalse := false
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clientName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:   strPtr(clientName),
				Definition: &clientDef,
				ClientSecretRef: &keycloakv1beta1.ClientSecretRefSpec{
					Name:   secretName,
					Create: &createFalse,
				},
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, kcClient)
		})

		// Wait and verify the client is NOT ready with SecretError
		time.Sleep(5 * time.Second)
		updated := &keycloakv1beta1.KeycloakClient{}
		err := k8sClient.Get(ctx, types.NamespacedName{
			Name:      clientName,
			Namespace: testNamespace,
		}, updated)
		require.NoError(t, err)
		require.False(t, updated.Status.Ready, "Client with missing secret (strict mode) should not be ready")
		require.Equal(t, "SecretError", updated.Status.Status, "Status should be SecretError")
		t.Logf("Client correctly failed with missing secret in strict mode, message: %s", updated.Status.Message)
	})

	t.Run("ClientSecretAutoCreate", func(t *testing.T) {
		// Create KeycloakClient with create=true (default) - secret should be auto-created
		clientName := fmt.Sprintf("autocreate-secret-client-%d", time.Now().UnixNano())
		secretName := clientName + "-secret"

		clientDef := rawJSON(`{
			"name": "Auto Create Secret Client",
			"enabled": true,
			"publicClient": false,
			"serviceAccountsEnabled": true
		}`)
		// create is true by default, so we don't need to set it
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clientName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:   strPtr(clientName),
				Definition: &clientDef,
				ClientSecretRef: &keycloakv1beta1.ClientSecretRefSpec{
					Name: secretName,
					// Create defaults to true
				},
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, kcClient)
		})

		// Wait for client to be ready
		err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			updated := &keycloakv1beta1.KeycloakClient{}
			if err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      kcClient.Name,
				Namespace: kcClient.Namespace,
			}, updated); err != nil {
				return false, nil
			}
			return updated.Status.Ready, nil
		})
		require.NoError(t, err, "Client with auto-create secret did not become ready")

		// Verify secret was automatically created
		secret := &corev1.Secret{}
		err = wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			if err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      secretName,
				Namespace: testNamespace,
			}, secret); err != nil {
				return false, nil
			}
			return true, nil
		})
		require.NoError(t, err, "Auto-created secret was not found")
		require.Contains(t, secret.Data, "client-id", "Secret should contain client-id")
		require.Contains(t, secret.Data, "client-secret", "Secret should contain client-secret")
		require.NotEmpty(t, secret.Data["client-secret"], "client-secret should not be empty")
		t.Logf("Auto-created secret %s with keys: %v", secretName, getSecretKeys(secret))
	})

	t.Run("ClientSecretMissingKey", func(t *testing.T) {
		// Create a secret without the expected key
		clientName := fmt.Sprintf("missing-key-client-%d", time.Now().UnixNano())
		secretName := clientName + "-secret"

		// Create secret with wrong key name
		preExistingSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      secretName,
				Namespace: testNamespace,
			},
			Data: map[string][]byte{
				"wrong-key": []byte("some-value"),
			},
		}
		require.NoError(t, k8sClient.Create(ctx, preExistingSecret))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, preExistingSecret)
		})

		// Create KeycloakClient expecting default key "client-secret"
		clientDef := rawJSON(`{
			"name": "Missing Key Client",
			"enabled": true,
			"publicClient": false
		}`)
		createFalse := false
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clientName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:   strPtr(clientName),
				Definition: &clientDef,
				ClientSecretRef: &keycloakv1beta1.ClientSecretRefSpec{
					Name:   secretName,
					Create: &createFalse,
				},
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, kcClient)
		})

		// Wait and verify the client is NOT ready
		time.Sleep(5 * time.Second)
		updated := &keycloakv1beta1.KeycloakClient{}
		err := k8sClient.Get(ctx, types.NamespacedName{
			Name:      clientName,
			Namespace: testNamespace,
		}, updated)
		require.NoError(t, err)
		require.False(t, updated.Status.Ready, "Client with missing key should not be ready")
		require.Equal(t, "SecretError", updated.Status.Status, "Status should be SecretError")
		require.Contains(t, updated.Status.Message, "not found in secret", "Message should mention missing key")
		t.Logf("Client correctly failed with missing key, message: %s", updated.Status.Message)
	})

	t.Run("ReconcileAfterManualDeletion", func(t *testing.T) {
		// Skip if not running in-cluster or without port-forward
		if !canConnectToKeycloak() {
			t.Skip("Skipping reconcile test - cannot connect to Keycloak from test environment")
		}

		// Create a client
		clientName := fmt.Sprintf("reconcile-client-%d", time.Now().UnixNano())
		clientDef := rawJSON(`{
			"name": "Reconcile Test Client",
			"enabled": true,
			"publicClient": false
		}`)
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clientName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:   strPtr(clientName),
				Definition: &clientDef,
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, kcClient)
		})

		// Wait for client to be ready
		var clientUUID string
		err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			updated := &keycloakv1beta1.KeycloakClient{}
			if err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      kcClient.Name,
				Namespace: kcClient.Namespace,
			}, updated); err != nil {
				return false, nil
			}
			if updated.Status.Ready {
				clientUUID = updated.Status.ClientUUID
				return true, nil
			}
			return false, nil
		})
		require.NoError(t, err, "Client did not become ready")
		require.NotEmpty(t, clientUUID, "Client should have a UUID")
		t.Log("Client is ready, now deleting it directly from Keycloak")

		// Delete the client directly from Keycloak using its internal ID
		kc := getInternalKeycloakClient(t)
		err = kc.DeleteClient(ctx, realmName, clientUUID)
		require.NoError(t, err, "Failed to delete client from Keycloak")
		t.Log("Client deleted from Keycloak, waiting for reconciliation")

		// Trigger reconciliation by updating the CR
		updated := &keycloakv1beta1.KeycloakClient{}
		err = k8sClient.Get(ctx, types.NamespacedName{
			Name:      kcClient.Name,
			Namespace: kcClient.Namespace,
		}, updated)
		require.NoError(t, err)

		// Add an annotation to trigger reconciliation
		if updated.Annotations == nil {
			updated.Annotations = make(map[string]string)
		}
		updated.Annotations["test/reconcile-trigger"] = fmt.Sprintf("%d", time.Now().UnixNano())
		err = k8sClient.Update(ctx, updated)
		require.NoError(t, err)

		// Wait for the client to be recreated
		err = wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			// Check if client exists in Keycloak by searching for it
			clients, err := kc.GetClients(ctx, realmName, map[string]string{
				"clientId": clientName,
			})
			if err != nil {
				return false, nil
			}
			return len(clients) > 0, nil
		})
		require.NoError(t, err, "Client was not recreated in Keycloak after deletion")
		t.Log("Client was successfully reconciled (recreated) after manual deletion")
	})

	t.Run("ClientWithCustomScopes", func(t *testing.T) {
		skipIfNoKeycloakAccess(t)

		clientName := fmt.Sprintf("custom-scopes-client-%d", time.Now().UnixNano())
		clientDef := rawJSON(`{
			"name": "Custom Scopes Client",
			"enabled": true,
			"publicClient": true,
			"standardFlowEnabled": true
		}`)
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clientName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:             &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:             strPtr(clientName),
				Definition:           &clientDef,
				DefaultClientScopes:  &[]string{"profile"},
				OptionalClientScopes: &[]string{"phone"},
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, kcClient)
		})

		// Wait for client to be ready
		var clientUUID string
		err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			updated := &keycloakv1beta1.KeycloakClient{}
			if err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      kcClient.Name,
				Namespace: kcClient.Namespace,
			}, updated); err != nil {
				return false, nil
			}
			if updated.Status.Ready {
				clientUUID = updated.Status.ClientUUID
				return true, nil
			}
			return false, nil
		})
		require.NoError(t, err, "Client with custom scopes did not become ready")

		// Verify scopes via the Keycloak API
		kc := getInternalKeycloakClient(t)

		defaultScopes, err := kc.GetClientDefaultScopes(ctx, realmName, clientUUID)
		require.NoError(t, err)
		defaultNames := scopeNames(defaultScopes)
		require.Equal(t, []string{"profile"}, defaultNames,
			"default scopes should be exactly [profile]")

		optionalScopes, err := kc.GetClientOptionalScopes(ctx, realmName, clientUUID)
		require.NoError(t, err)
		optionalNames := scopeNames(optionalScopes)
		require.Equal(t, []string{"phone"}, optionalNames,
			"optional scopes should be exactly [phone]")

		t.Logf("Client %s has correct scopes: default=%v, optional=%v", clientName, defaultNames, optionalNames)
	})

	// The scope keys inside spec.definition are deprecated but keep working
	// when the spec fields are not set, so manifests written before the spec
	// fields existed reconcile unchanged.
	t.Run("ClientWithScopesInDefinition", func(t *testing.T) {
		skipIfNoKeycloakAccess(t)

		clientName := fmt.Sprintf("definition-scopes-client-%d", time.Now().UnixNano())
		clientDef := rawJSON(`{
			"enabled": true,
			"publicClient": true,
			"defaultClientScopes": ["profile"],
			"optionalClientScopes": ["phone"]
		}`)
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{Name: clientName, Namespace: testNamespace},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:   strPtr(clientName),
				Definition: &clientDef,
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() { k8sClient.Delete(ctx, kcClient) })

		ready := waitForClientStatus(t, kcClient, "Ready")
		kc := getInternalKeycloakClient(t)
		requireClientScopes(t, kc, realmName, ready.Status.ClientUUID, []string{"profile"}, []string{"phone"})

		// Migrating: the spec field takes over. The definition key may stay
		// while it names the same scopes, in any order.
		clientDef = rawJSON(`{
			"enabled": true,
			"publicClient": true,
			"defaultClientScopes": ["profile", "email"],
			"optionalClientScopes": ["phone"]
		}`)
		ready.Spec.Definition = &clientDef
		ready.Spec.DefaultClientScopes = &[]string{"email", "profile"}
		require.NoError(t, k8sClient.Update(ctx, ready))
		requireClientScopes(t, kc, realmName, ready.Status.ClientUUID, []string{"email", "profile"}, []string{"phone"})
	})

	// A spec field and a definition key that name different scopes leave no
	// single answer; the client reports the conflict and nothing is written.
	t.Run("ClientWithConflictingScopes", func(t *testing.T) {
		skipIfNoKeycloakAccess(t)

		clientName := fmt.Sprintf("conflicting-scopes-client-%d", time.Now().UnixNano())
		clientDef := rawJSON(`{
			"enabled": true,
			"publicClient": true,
			"defaultClientScopes": ["profile"]
		}`)
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{Name: clientName, Namespace: testNamespace},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:            &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:            strPtr(clientName),
				Definition:          &clientDef,
				DefaultClientScopes: &[]string{"email"},
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() { k8sClient.Delete(ctx, kcClient) })

		conflicting := waitForClientStatus(t, kcClient, "ConflictingClientScopes")
		require.False(t, conflicting.Status.Ready)
		require.Contains(t, conflicting.Status.Message, "spec.defaultClientScopes")

		// Removing the key from the definition resolves it.
		clientDef = rawJSON(`{"enabled": true, "publicClient": true}`)
		conflicting.Spec.Definition = &clientDef
		require.NoError(t, k8sClient.Update(ctx, conflicting))
		ready := waitForClientStatus(t, kcClient, "Ready")
		kc := getInternalKeycloakClient(t)
		defaultScopes, err := kc.GetClientDefaultScopes(ctx, realmName, ready.Status.ClientUUID)
		require.NoError(t, err)
		require.Equal(t, []string{"email"}, scopeNames(defaultScopes))
	})

	t.Run("ClientWithEmptyScopes", func(t *testing.T) {
		skipIfNoKeycloakAccess(t)

		clientName := fmt.Sprintf("empty-scopes-client-%d", time.Now().UnixNano())
		clientDef := rawJSON(`{
			"name": "Empty Scopes Client",
			"enabled": true,
			"publicClient": true
		}`)
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clientName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:             &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:             strPtr(clientName),
				Definition:           &clientDef,
				DefaultClientScopes:  &[]string{},
				OptionalClientScopes: &[]string{},
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, kcClient)
		})

		// Wait for client to be ready
		var clientUUID string
		err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			updated := &keycloakv1beta1.KeycloakClient{}
			if err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      kcClient.Name,
				Namespace: kcClient.Namespace,
			}, updated); err != nil {
				return false, nil
			}
			if updated.Status.Ready {
				clientUUID = updated.Status.ClientUUID
				return true, nil
			}
			return false, nil
		})
		require.NoError(t, err, "Client with empty scopes did not become ready")

		// Verify all scopes were removed
		kc := getInternalKeycloakClient(t)

		defaultScopes, err := kc.GetClientDefaultScopes(ctx, realmName, clientUUID)
		require.NoError(t, err)
		require.Empty(t, defaultScopes, "default scopes should be empty")

		optionalScopes, err := kc.GetClientOptionalScopes(ctx, realmName, clientUUID)
		require.NoError(t, err)
		require.Empty(t, optionalScopes, "optional scopes should be empty")

		t.Logf("Client %s correctly has no scopes assigned", clientName)
	})

	t.Run("ClientWithFlowBindingAlias", func(t *testing.T) {
		// Create a client using browserFlowAlias instead of a UUID.
		// "browser" is the default authentication flow alias in every Keycloak realm.
		clientName := fmt.Sprintf("flow-alias-client-%d", time.Now().UnixNano())
		clientDef := rawJSON(`{
			"name": "Flow Alias Client",
			"enabled": true,
			"publicClient": true,
			"standardFlowEnabled": true,
			"authenticationFlowBindingOverrides": {
				"browserFlowAlias": "browser"
			}
		}`)
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{
				Name:      clientName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:   strPtr(clientName),
				Definition: &clientDef,
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() {
			k8sClient.Delete(ctx, kcClient)
		})

		// Wait for client to be ready — this proves the alias was resolved
		err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			updated := &keycloakv1beta1.KeycloakClient{}
			if err := k8sClient.Get(ctx, types.NamespacedName{
				Name:      kcClient.Name,
				Namespace: kcClient.Namespace,
			}, updated); err != nil {
				return false, nil
			}
			return updated.Status.Ready, nil
		})
		require.NoError(t, err, "Client with browserFlowAlias did not become ready")
		t.Logf("Client %s with browserFlowAlias is ready", clientName)
	})

	// SAML clients are not modelled by any typed field — spec.definition is the
	// verbatim ClientRepresentation, so the protocol and its saml.* attributes
	// reach Keycloak untouched. These cases pin that pass-through down.
	t.Run("SamlClient", func(t *testing.T) {
		skipIfNoKeycloakAccess(t)
		kc := getInternalKeycloakClient(t)

		clientName := fmt.Sprintf("saml-client-%d", time.Now().UnixNano())
		clientDef := rawJSON(`{
			"name": "SAML Client",
			"enabled": true,
			"protocol": "saml",
			"redirectUris": ["https://app.example.com/saml/*"],
			"attributes": {
				"saml_name_id_format": "username",
				"saml.assertion.signature": "true"
			}
		}`)
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{Name: clientName, Namespace: testNamespace},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:   strPtr(clientName),
				Definition: &clientDef,
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() { k8sClient.Delete(ctx, kcClient) })

		clientUUID := waitClientReadyAndGetUUID(t, kcClient)

		current := getSamlClientState(t, kc, realmName, clientUUID)
		require.Equal(t, "saml", current.Protocol, "protocol must reach Keycloak unchanged")
		require.Equal(t, "username", current.Attributes["saml_name_id_format"])
		require.Equal(t, "true", current.Attributes["saml.assertion.signature"])
		require.Equal(t, []string{"https://app.example.com/saml/*"}, current.RedirectUris)
		t.Logf("SAML client %s created with %d attributes", clientName, len(current.Attributes))
	})

	// Keycloak generates signing material of its own for a SAML client. The CR
	// never mentions it, so an update that carried only the declared attributes
	// would drop it if Keycloak replaced rather than merged the map.
	t.Run("SamlClientReReconcile", func(t *testing.T) {
		skipIfNoKeycloakAccess(t)
		kc := getInternalKeycloakClient(t)

		clientName := fmt.Sprintf("saml-rereconcile-%d", time.Now().UnixNano())
		clientDef := rawJSON(`{
			"enabled": true,
			"protocol": "saml",
			"attributes": {"saml_name_id_format": "username"}
		}`)
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{Name: clientName, Namespace: testNamespace},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:   strPtr(clientName),
				Definition: &clientDef,
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() { k8sClient.Delete(ctx, kcClient) })

		clientUUID := waitClientReadyAndGetUUID(t, kcClient)

		initial := getSamlClientState(t, kc, realmName, clientUUID)
		signingCert := initial.Attributes["saml.signing.certificate"]
		require.NotEmpty(t, signingCert, "Keycloak should have generated a signing certificate")

		// Change the definition so the operator issues a real update.
		updated := &keycloakv1beta1.KeycloakClient{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: clientName, Namespace: testNamespace}, updated))
		newDef := rawJSON(`{
			"enabled": true,
			"protocol": "saml",
			"description": "updated",
			"attributes": {"saml_name_id_format": "username"}
		}`)
		updated.Spec.Definition = &newDef
		require.NoError(t, k8sClient.Update(ctx, updated))

		require.NoError(t, wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			return getSamlClientState(t, kc, realmName, clientUUID).Description == "updated", nil
		}), "description change did not reach Keycloak")

		after := getSamlClientState(t, kc, realmName, clientUUID)
		require.Equal(t, "saml", after.Protocol, "protocol must survive an update")
		require.Equal(t, "username", after.Attributes["saml_name_id_format"])
		require.Equal(t, signingCert, after.Attributes["saml.signing.certificate"],
			"Keycloak's generated signing certificate must survive an update that does not mention it")

		final := &keycloakv1beta1.KeycloakClient{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: clientName, Namespace: testNamespace}, final))
		require.True(t, final.Status.Ready, "client should settle back to Ready")
	})

	// A SAML client is confidential as far as Keycloak is concerned, so it does
	// have a client secret and clientSecretRef behaves as it does for OIDC.
	t.Run("SamlClientWithSecretRef", func(t *testing.T) {
		clientName := fmt.Sprintf("saml-secretref-%d", time.Now().UnixNano())
		clientDef := rawJSON(`{
			"enabled": true,
			"protocol": "saml",
			"attributes": {"saml_name_id_format": "username"}
		}`)
		kcClient := &keycloakv1beta1.KeycloakClient{
			ObjectMeta: metav1.ObjectMeta{Name: clientName, Namespace: testNamespace},
			Spec: keycloakv1beta1.KeycloakClientSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				ClientId:   strPtr(clientName),
				Definition: &clientDef,
				ClientSecretRef: &keycloakv1beta1.ClientSecretRefSpec{
					Name: clientName + "-secret",
				},
			},
		}
		require.NoError(t, k8sClient.Create(ctx, kcClient))
		t.Cleanup(func() { k8sClient.Delete(ctx, kcClient) })

		waitClientReadyAndGetUUID(t, kcClient)

		secret := &corev1.Secret{}
		require.NoError(t, wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			err := k8sClient.Get(ctx, types.NamespacedName{Name: clientName + "-secret", Namespace: testNamespace}, secret)
			return err == nil, nil
		}), "Secret was not created for the SAML client")
		require.Contains(t, secret.Data, "client-id")
		require.Contains(t, secret.Data, "client-secret")

		// The second pass reads the Secret back. It must not trip over the
		// client-secret key the way a genuinely secretless client would.
		trigger := &keycloakv1beta1.KeycloakClient{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: clientName, Namespace: testNamespace}, trigger))
		if trigger.Annotations == nil {
			trigger.Annotations = map[string]string{}
		}
		trigger.Annotations["test/reconcile-trigger"] = fmt.Sprintf("%d", time.Now().UnixNano())
		require.NoError(t, k8sClient.Update(ctx, trigger))

		require.Never(t, func() bool {
			check := &keycloakv1beta1.KeycloakClient{}
			if err := k8sClient.Get(ctx, types.NamespacedName{Name: clientName, Namespace: testNamespace}, check); err != nil {
				return false
			}
			return !check.Status.Ready
		}, 10*time.Second, time.Second, "SAML client with clientSecretRef must stay Ready across reconciles")
	})
}

// waitClientReadyAndGetUUID waits for a KeycloakClient to be Ready and returns the
// Keycloak-side UUID recorded in its status.
func waitClientReadyAndGetUUID(t *testing.T, kcClient *keycloakv1beta1.KeycloakClient) string {
	t.Helper()
	var uuid string
	err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		updated := &keycloakv1beta1.KeycloakClient{}
		if err := k8sClient.Get(ctx, types.NamespacedName{
			Name:      kcClient.Name,
			Namespace: kcClient.Namespace,
		}, updated); err != nil {
			return false, nil
		}
		if !updated.Status.Ready || updated.Status.ClientUUID == "" {
			return false, nil
		}
		uuid = updated.Status.ClientUUID
		return true, nil
	})
	require.NoError(t, err, "client %s did not become ready", kcClient.Name)
	return uuid
}

// samlClientState is the part of the Keycloak ClientRepresentation these tests
// assert on. It is read from the raw representation because the operator's
// ClientRepresentation is a narrow projection that omits protocol and attributes.
type samlClientState struct {
	Protocol     string            `json:"protocol"`
	Description  string            `json:"description"`
	RedirectUris []string          `json:"redirectUris"`
	Attributes   map[string]string `json:"attributes"`
}

func getSamlClientState(t *testing.T, kc *keycloak.Client, realmName, clientUUID string) samlClientState {
	t.Helper()
	raw, err := kc.GetClientRaw(ctx, realmName, clientUUID)
	require.NoError(t, err, "failed to read client %s from Keycloak", clientUUID)
	var state samlClientState
	require.NoError(t, json.Unmarshal(raw, &state), "failed to parse client representation")
	return state
}

func scopeNames(scopes []keycloak.ClientScopeRepresentation) []string {
	names := make([]string, 0, len(scopes))
	for _, s := range scopes {
		if s.Name != nil {
			names = append(names, *s.Name)
		}
	}
	sort.Strings(names)
	return names
}

// waitForClientStatus waits until the client reports the given status for its
// current generation and returns it.
func waitForClientStatus(t *testing.T, kcClient *keycloakv1beta1.KeycloakClient, status string) *keycloakv1beta1.KeycloakClient {
	t.Helper()
	updated := &keycloakv1beta1.KeycloakClient{}
	err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: kcClient.Name, Namespace: kcClient.Namespace}, updated); err != nil {
			return false, nil
		}
		if updated.Status.Status != status {
			return false, nil
		}
		// A Ready status only counts once it covers the latest spec.
		return status != "Ready" || updated.Status.ObservedGeneration == updated.Generation, nil
	})
	require.NoError(t, err, "KeycloakClient %s did not reach status %s (is %q: %s)", kcClient.Name, status, updated.Status.Status, updated.Status.Message)
	return updated
}

// requireClientScopes polls Keycloak until the client's default and optional
// scope assignments are exactly the given names (sorted).
func requireClientScopes(t *testing.T, kc *keycloak.Client, realmName, clientUUID string, wantDefault, wantOptional []string) {
	t.Helper()
	var gotDefault, gotOptional []string
	err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		defaultScopes, err := kc.GetClientDefaultScopes(ctx, realmName, clientUUID)
		if err != nil {
			return false, nil
		}
		optionalScopes, err := kc.GetClientOptionalScopes(ctx, realmName, clientUUID)
		if err != nil {
			return false, nil
		}
		gotDefault, gotOptional = scopeNames(defaultScopes), scopeNames(optionalScopes)
		return reflect.DeepEqual(gotDefault, wantDefault) && reflect.DeepEqual(gotOptional, wantOptional), nil
	})
	require.NoError(t, err, "client scopes: default %v (want %v), optional %v (want %v)", gotDefault, wantDefault, gotOptional, wantOptional)
}
