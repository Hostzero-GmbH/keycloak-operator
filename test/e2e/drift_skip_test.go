package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	keycloakv1beta1 "github.com/Hostzero-GmbH/keycloak-operator/api/v1beta1"
)

// TestDriftSkip verifies that controllers gated by definitionsMatch skip the
// PUT to Keycloak when the desired state already matches what's stored. The
// sub-tests cover the comparator paths most likely to silently regress:
//
//   - Unordered string-array equality on a real KeycloakClient with reordered
//     redirectUris (set-equality path of valuesMatch).
//
//   - The IdP clientSecret mask wrapper (idpDefinitionsMatch). This is the
//     scenario the original drift loop hit hardest: every reconcile pushes
//     the secret, Keycloak masks it on GET, so naive byte-compare always
//     fires drift.
//
//   - The realm smtpServer.password mask wrapper (realmDefinitionsMatch),
//     same shape as the IdP case but on KeycloakRealm.
//
//   - The component config mask wrapper (componentDefinitionsMatch), which
//     strips any masked config value instead of a hardcoded field name
//     because secret fields vary by provider (#140).
//
//   - Group, client scope and protocol mapper, which used to PUT
//     unconditionally (#209), including the two removals a subset comparison
//     cannot see: a dropped group attribute and a dropped mapper config key.
//
//   - Organization, whose definition used to be cut down to the typed
//     representation (#210): redirectUrl reaches Keycloak, the keys Keycloak
//     ignores are named instead of keeping the object out of sync, a field the
//     CR does not declare survives an update, a field declared empty is
//     cleared without looping, and attributes are compared exactly so a dropped
//     attribute or an empty map reaches Keycloak.
//
// All assertions rely on the operator's V(1) "already in sync, skipping
// update" log line as direct evidence the comparator returned true and the
// PUT was bypassed. The chart's dev values run zap with development:true, so
// debug-level controller-runtime logs reach the pod stdout.
func TestDriftSkip(t *testing.T) {
	skipIfNoCluster(t)
	skipIfNoKeycloakAccess(t)

	instanceName, _ := getOrCreateInstance(t)

	t.Run("KeycloakClient_UnorderedRedirectUrisSkipsUpdate", func(t *testing.T) {
		realmName := createTestRealm(t, instanceName, "drift-client")

		clientName := fmt.Sprintf("drift-client-%d", time.Now().UnixNano())
		clientDef := rawJSON(`{
			"enabled": true,
			"publicClient": true,
			"redirectUris": ["https://a.example.com/*", "https://b.example.com/*", "https://c.example.com/*"],
			"webOrigins": ["https://a.example.com", "https://b.example.com"]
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
		t.Cleanup(func() { k8sClient.Delete(ctx, kcClient) })

		waitForKCClientReady(t, kcClient.Name, kcClient.Namespace)

		updated := &keycloakv1beta1.KeycloakClient{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: kcClient.Name, Namespace: kcClient.Namespace}, updated))
		require.NotEmpty(t, updated.Status.ClientUUID)

		// Trigger a forced reconcile by patching an annotation. The CR spec
		// hasn't changed and Keycloak still has the same redirectUris the
		// controller pushed at create time, so definitionsMatch must report
		// equality and the controller must skip UpdateClient.
		since := time.Now().UTC()
		bumpReconcile(t, updated)

		assertOperatorLogged(t, since, "client already in sync, skipping update", "clientId", clientName)

		// Sanity check: status stayed Ready, ObservedGeneration tracks Generation.
		final := &keycloakv1beta1.KeycloakClient{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: kcClient.Name, Namespace: kcClient.Namespace}, final))
		require.True(t, final.Status.Ready, "client should remain Ready after skipped reconcile")
		require.Equal(t, final.Generation, final.Status.ObservedGeneration, "ObservedGeneration should track Generation")
	})

	// Keycloak 26.0 moved config.hideOnLoginPage to the top-level hideOnLogin
	// and no longer returns the config key, while Keycloak 25 keeps it in
	// config and rejects the top-level field. A definition that sets the
	// config key must settle on every version instead of being PUT on each
	// reconcile (#242).
	t.Run("KeycloakIdentityProvider_HideOnLoginPageNoLoop", func(t *testing.T) {
		realmName := createTestRealm(t, instanceName, "drift-idp-hide")
		idpName := fmt.Sprintf("drift-idp-hide-%d", time.Now().UnixNano())

		idp := &keycloakv1beta1.KeycloakIdentityProvider{
			ObjectMeta: metav1.ObjectMeta{Name: idpName, Namespace: testNamespace},
			Spec: keycloakv1beta1.KeycloakIdentityProviderSpec{
				RealmRef: &keycloakv1beta1.ResourceRef{Name: realmName},
				Alias:    strPtr(idpName),
				Definition: rawJSON(`{
					"providerId": "oidc",
					"enabled": true,
					"config": {
						"clientId": "drift-client-id",
						"authorizationUrl": "https://idp.example.com/auth",
						"tokenUrl": "https://idp.example.com/token",
						"hideOnLoginPage": "true"
					}
				}`),
			},
		}
		require.NoError(t, k8sClient.Create(ctx, idp))
		t.Cleanup(func() { k8sClient.Delete(ctx, idp) })
		waitForIDPReady(t, idp.Name, idp.Namespace)

		// The setting took effect, wherever this Keycloak version stores it.
		hidden := func() bool {
			raw, err := getInternalKeycloakClient(t).GetIdentityProviderRaw(ctx, realmName, idpName)
			require.NoError(t, err)
			var idpMap map[string]interface{}
			require.NoError(t, json.Unmarshal(raw, &idpMap))
			if top, ok := idpMap["hideOnLogin"].(bool); ok {
				return top
			}
			cfg, _ := idpMap["config"].(map[string]interface{})
			return cfg["hideOnLoginPage"] == "true"
		}
		require.True(t, hidden(), "the identity provider should be hidden on the login page")

		updated := &keycloakv1beta1.KeycloakIdentityProvider{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: idp.Name, Namespace: idp.Namespace}, updated))
		since := time.Now().UTC()
		bumpReconcile(t, updated)
		assertOperatorLogged(t, since, "identity provider already in sync, skipping update", "alias", idpName)

		// Changing the value still reaches Keycloak.
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: idp.Name, Namespace: idp.Namespace}, updated))
		updated.Spec.Definition = rawJSON(`{
			"providerId": "oidc",
			"enabled": true,
			"config": {
				"clientId": "drift-client-id",
				"authorizationUrl": "https://idp.example.com/auth",
				"tokenUrl": "https://idp.example.com/token",
				"hideOnLoginPage": "false"
			}
		}`)
		require.NoError(t, k8sClient.Update(ctx, updated))
		require.Eventually(t, func() bool { return !hidden() }, timeout, interval,
			"hideOnLoginPage=false should show the identity provider again")
	})

	t.Run("KeycloakIdentityProvider_SecretMaskNoLoop", func(t *testing.T) {
		realmName := createTestRealm(t, instanceName, "drift-idp")

		idpName := fmt.Sprintf("drift-idp-%d", time.Now().UnixNano())

		// configSecretRef supplies the real clientSecret. Keycloak masks it
		// on GET as "**********", which is the exact case idpDefinitionsMatch
		// strips from both sides.
		idpSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      idpName + "-cfg",
				Namespace: testNamespace,
			},
			StringData: map[string]string{
				"clientId":     "drift-client-id",
				"clientSecret": "drift-client-secret-value",
			},
		}
		require.NoError(t, k8sClient.Create(ctx, idpSecret))
		t.Cleanup(func() { k8sClient.Delete(ctx, idpSecret) })

		idpDef := rawJSON(`{
			"providerId": "oidc",
			"enabled": true,
			"config": {
				"authorizationUrl": "https://idp.example.com/auth",
				"tokenUrl": "https://idp.example.com/token",
				"defaultScope": "openid"
			}
		}`)

		idp := &keycloakv1beta1.KeycloakIdentityProvider{
			ObjectMeta: metav1.ObjectMeta{
				Name:      idpName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakIdentityProviderSpec{
				RealmRef:        &keycloakv1beta1.ResourceRef{Name: realmName},
				Alias:           strPtr(idpName),
				ConfigSecretRef: &keycloakv1beta1.ConfigSecretRef{Name: idpSecret.Name},
				Definition:      idpDef,
			},
		}
		require.NoError(t, k8sClient.Create(ctx, idp))
		t.Cleanup(func() { k8sClient.Delete(ctx, idp) })

		waitForIDPReady(t, idp.Name, idp.Namespace)

		// Confirm Keycloak is masking clientSecret as expected — that's what
		// drives the masking branch in idpDefinitionsMatch. If Keycloak ever
		// changes the mask string, this assertion fails fast and tells us.
		kc := getInternalKeycloakClient(t)
		raw, err := kc.GetIdentityProviderRaw(ctx, realmName, idpName)
		require.NoError(t, err)
		var idpMap map[string]interface{}
		require.NoError(t, json.Unmarshal(raw, &idpMap))
		cfg, _ := idpMap["config"].(map[string]interface{})
		require.NotNil(t, cfg, "config map missing on IdP read-back")
		require.Equal(t, "**********", cfg["clientSecret"],
			"Keycloak no longer masks IdP clientSecret as **********; idpDefinitionsMatch needs revisiting")

		// Force a reconcile and assert the controller logs the skip line.
		// Without idpDefinitionsMatch, current would carry "**********" while
		// desired carries the real secret, so naive comparison would fire
		// drift and PUT every reconcile (the original bug).
		updated := &keycloakv1beta1.KeycloakIdentityProvider{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: idp.Name, Namespace: idp.Namespace}, updated))

		since := time.Now().UTC()
		bumpReconcile(t, updated)

		assertOperatorLogged(t, since, "identity provider already in sync, skipping update", "alias", idpName)

		// Rotate the clientSecret. Same #143 mechanism as for components:
		// the mask comparison is blind, the hash forces the PUT.
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: idpSecret.Name, Namespace: testNamespace}, idpSecret))
		idpSecret.Data = map[string][]byte{
			"clientId":     []byte("drift-client-id"),
			"clientSecret": []byte("rotated-client-secret-value"),
		}
		since = time.Now().UTC()
		require.NoError(t, k8sClient.Update(ctx, idpSecret))

		assertOperatorLogged(t, since, "identity provider updated successfully", "alias", idpName)

		final := &keycloakv1beta1.KeycloakIdentityProvider{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: idp.Name, Namespace: idp.Namespace}, final))
		require.True(t, final.Status.Ready, "IdP should remain Ready after rotation")

		since = time.Now().UTC()
		bumpReconcile(t, final)
		assertOperatorLogged(t, since, "identity provider already in sync, skipping update", "alias", idpName)
	})

	t.Run("KeycloakRealm_SmtpSecretMaskNoLoop", func(t *testing.T) {
		realmName := fmt.Sprintf("drift-smtp-realm-%d", time.Now().UnixNano())

		smtpSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      realmName + "-smtp",
				Namespace: testNamespace,
			},
			StringData: map[string]string{
				"user":     "drift-smtp@example.com",
				"password": "drift-smtp-password",
			},
		}
		require.NoError(t, k8sClient.Create(ctx, smtpSecret))
		t.Cleanup(func() { k8sClient.Delete(ctx, smtpSecret) })

		realm := &keycloakv1beta1.KeycloakRealm{
			ObjectMeta: metav1.ObjectMeta{
				Name:      realmName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakRealmSpec{
				InstanceRef:   &keycloakv1beta1.ResourceRef{Name: instanceName},
				RealmName:     strPtr(realmName),
				SmtpSecretRef: &keycloakv1beta1.SmtpSecretRefSpec{Name: smtpSecret.Name},
				Definition: rawJSON(`{
					"enabled": true,
					"smtpServer": {
						"from": "noreply@example.com",
						"host": "smtp.example.com",
						"port": "587",
						"auth": "true"
					}
				}`),
			},
		}
		require.NoError(t, k8sClient.Create(ctx, realm))
		t.Cleanup(func() { k8sClient.Delete(ctx, realm) })

		waitForRealmReady(t, realm.Name, realm.Namespace)

		// Verify Keycloak is masking smtpServer.password (what realmDefinitionsMatch
		// keys off). Same fail-fast intent as the IdP test.
		kc := getInternalKeycloakClient(t)
		raw, err := kc.GetRealmRaw(ctx, realmName)
		require.NoError(t, err)
		var realmMap map[string]interface{}
		require.NoError(t, json.Unmarshal(raw, &realmMap))
		smtp, _ := realmMap["smtpServer"].(map[string]interface{})
		require.NotNil(t, smtp, "smtpServer map missing on realm read-back")
		require.Equal(t, "**********", smtp["password"],
			"Keycloak no longer masks smtpServer.password as **********; realmDefinitionsMatch needs revisiting")

		updated := &keycloakv1beta1.KeycloakRealm{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: realm.Name, Namespace: realm.Namespace}, updated))

		since := time.Now().UTC()
		bumpReconcile(t, updated)

		assertOperatorLogged(t, since, "realm already in sync, skipping update", "realm", realmName)

		// Rotate the SMTP password. Same #143 mechanism: the mask comparison
		// is blind, the hash forces the PUT.
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: smtpSecret.Name, Namespace: testNamespace}, smtpSecret))
		smtpSecret.Data = map[string][]byte{
			"user":     []byte("drift-smtp@example.com"),
			"password": []byte("rotated-smtp-password"),
		}
		since = time.Now().UTC()
		require.NoError(t, k8sClient.Update(ctx, smtpSecret))

		assertOperatorLogged(t, since, "realm updated successfully", "realm", realmName)

		final := &keycloakv1beta1.KeycloakRealm{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: realm.Name, Namespace: realm.Namespace}, final))
		require.True(t, final.Status.Ready, "realm should remain Ready after rotation")

		since = time.Now().UTC()
		bumpReconcile(t, final)
		assertOperatorLogged(t, since, "realm already in sync, skipping update", "realm", realmName)
	})

	t.Run("KeycloakComponent_SecretMaskNoLoop", func(t *testing.T) {
		realmName := createTestRealm(t, instanceName, "drift-component")

		componentName := fmt.Sprintf("drift-ldap-%d", time.Now().UnixNano())

		// configSecretRef supplies the real bindCredential. Keycloak masks it
		// on GET as ["**********"], which is the exact case
		// componentDefinitionsMatch strips from both sides.
		componentSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      componentName + "-cfg",
				Namespace: testNamespace,
			},
			StringData: map[string]string{
				"bindCredential": "drift-ldap-bind-password",
			},
		}
		require.NoError(t, k8sClient.Create(ctx, componentSecret))
		t.Cleanup(func() { k8sClient.Delete(ctx, componentSecret) })

		component := &keycloakv1beta1.KeycloakComponent{
			ObjectMeta: metav1.ObjectMeta{
				Name:      componentName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakComponentSpec{
				RealmRef:        &keycloakv1beta1.ResourceRef{Name: realmName},
				Name:            strPtr(componentName),
				ConfigSecretRef: &keycloakv1beta1.ConfigSecretRef{Name: componentSecret.Name},
				Definition: rawJSON(`{
					"providerId": "ldap",
					"providerType": "org.keycloak.storage.UserStorageProvider",
					"config": {
						"enabled": ["true"],
						"vendor": ["other"],
						"connectionUrl": ["ldap://ldap.example.com:389"],
						"bindDn": ["cn=admin,dc=example,dc=com"],
						"usersDn": ["ou=users,dc=example,dc=com"],
						"usernameLDAPAttribute": ["uid"],
						"rdnLDAPAttribute": ["uid"],
						"uuidLDAPAttribute": ["entryUUID"],
						"userObjectClasses": ["inetOrgPerson"],
						"editMode": ["READ_ONLY"]
					}
				}`),
			},
		}
		require.NoError(t, k8sClient.Create(ctx, component))
		t.Cleanup(func() { k8sClient.Delete(ctx, component) })

		waitForComponentReady(t, component.Name, component.Namespace)

		updated := &keycloakv1beta1.KeycloakComponent{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: component.Name, Namespace: component.Namespace}, updated))
		require.NotEmpty(t, updated.Status.ComponentID)

		// Confirm Keycloak is masking bindCredential as expected — that's what
		// drives the masking branch in componentDefinitionsMatch. If Keycloak
		// ever changes the mask string, this assertion fails fast.
		kc := getInternalKeycloakClient(t)
		raw, err := kc.GetComponentRaw(ctx, realmName, updated.Status.ComponentID)
		require.NoError(t, err)
		var componentMap map[string]interface{}
		require.NoError(t, json.Unmarshal(raw, &componentMap))
		cfg, _ := componentMap["config"].(map[string]interface{})
		require.NotNil(t, cfg, "config map missing on component read-back")
		require.Equal(t, []interface{}{"**********"}, cfg["bindCredential"],
			"Keycloak no longer masks component bindCredential as [**********]; componentDefinitionsMatch needs revisiting")

		// Force a reconcile and assert the controller logs the skip line.
		// Without componentDefinitionsMatch, current would carry ["**********"]
		// while desired carries the real secret, so naive comparison would
		// fire drift and PUT every reconcile (#140).
		since := time.Now().UTC()
		bumpReconcile(t, updated)

		assertOperatorLogged(t, since, "component already in sync, skipping update", "name", componentName)

		// Rotate the secret. The mask comparison cannot see the change
		// (Keycloak keeps returning ["**********"]), so the PUT must be
		// forced by the last-applied definition hash (#143).
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: componentSecret.Name, Namespace: testNamespace}, componentSecret))
		componentSecret.Data = map[string][]byte{"bindCredential": []byte("rotated-bind-password")}
		since = time.Now().UTC()
		require.NoError(t, k8sClient.Update(ctx, componentSecret))

		assertOperatorLogged(t, since, "component updated successfully", "name", componentName)

		// Steady state after rotation: hash stored, mask comparison in sync.
		final := &keycloakv1beta1.KeycloakComponent{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: component.Name, Namespace: component.Namespace}, final))
		require.True(t, final.Status.Ready, "component should remain Ready after rotation")

		since = time.Now().UTC()
		bumpReconcile(t, final)
		assertOperatorLogged(t, since, "component already in sync, skipping update", "name", componentName)
	})

	t.Run("KeycloakRequiredAction_InSyncSkipsUpdate", func(t *testing.T) {
		realmName := createTestRealm(t, instanceName, "drift-reqaction")

		raName := fmt.Sprintf("drift-reqaction-%d", time.Now().UnixNano())
		ra := &keycloakv1beta1.KeycloakRequiredAction{
			ObjectMeta: metav1.ObjectMeta{
				Name:      raName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakRequiredActionSpec{
				RealmRef: &keycloakv1beta1.ResourceRef{Name: realmName},
				Alias:    strPtr("UPDATE_PASSWORD"),
				Definition: rawJSON(`{
					"name": "Update Password",
					"providerId": "UPDATE_PASSWORD",
					"enabled": true,
					"defaultAction": true,
					"priority": 20
				}`),
			},
		}
		require.NoError(t, k8sClient.Create(ctx, ra))
		t.Cleanup(func() { k8sClient.Delete(ctx, ra) })

		waitForRequiredActionReady(t, ra.Name, ra.Namespace)

		// Without drift detection the controller PUTs on every pass, and each
		// PUT produces a Keycloak admin event — the flood reported in #121.
		updated := &keycloakv1beta1.KeycloakRequiredAction{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: ra.Name, Namespace: ra.Namespace}, updated))

		since := time.Now().UTC()
		bumpReconcile(t, updated)

		assertOperatorLogged(t, since, "required action already in sync, skipping update", "alias", "UPDATE_PASSWORD")

		final := &keycloakv1beta1.KeycloakRequiredAction{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: ra.Name, Namespace: ra.Namespace}, final))
		require.True(t, final.Status.Ready, "required action should remain Ready after skipped reconcile")
	})

	t.Run("KeycloakOrganization_DomainsVerifiedNoLoop", func(t *testing.T) {
		// Organizations require Keycloak 26+; skip on older instances.
		instance := &keycloakv1beta1.KeycloakInstance{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: instanceName, Namespace: testNamespace}, instance))
		if instance.Status.Version == "" || instance.Status.Version[0:2] < "26" {
			t.Skip("Organizations require Keycloak 26.0.0 or later")
		}

		realmName := createTestRealmWithOrganizations(t, instanceName, "drift-org")

		orgName := fmt.Sprintf("drift-org-%d", time.Now().UnixNano())
		// The spec omits domains[].verified. Keycloak sets it on read, which is
		// the exact case organizationDefinitionsMatch strips so a naive
		// byte-compare doesn't fire drift and PUT every reconcile.
		orgDef := rawJSON(fmt.Sprintf(`{
			"alias": "%s",
			"enabled": true,
			"domains": [{"name": "%s.example.com"}]
		}`, orgName, orgName))

		org := &keycloakv1beta1.KeycloakOrganization{
			ObjectMeta: metav1.ObjectMeta{
				Name:      orgName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakOrganizationSpec{
				Name:       strPtr(orgName),
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				Definition: orgDef,
			},
		}
		require.NoError(t, k8sClient.Create(ctx, org))
		t.Cleanup(func() { k8sClient.Delete(ctx, org) })

		waitForOrganizationReady(t, org.Name, org.Namespace)

		// Confirm Keycloak echoes domains[].verified on read — that's what
		// drives the stripping branch in organizationDefinitionsMatch. If
		// Keycloak stops doing this, fail fast rather than silently.
		ready := &keycloakv1beta1.KeycloakOrganization{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: org.Name, Namespace: org.Namespace}, ready))
		kc := getInternalKeycloakClient(t)
		raw, err := kc.GetOrganizationRaw(ctx, realmName, ready.Status.OrganizationID)
		require.NoError(t, err)
		var orgMap map[string]interface{}
		require.NoError(t, json.Unmarshal(raw, &orgMap))
		domains, _ := orgMap["domains"].([]interface{})
		require.NotEmpty(t, domains, "domains missing on organization read-back")
		firstDomain, _ := domains[0].(map[string]interface{})
		require.NotNil(t, firstDomain, "domain entry not an object on read-back")
		require.Contains(t, firstDomain, "verified",
			"Keycloak no longer echoes domains[].verified; organizationDefinitionsMatch may need revisiting")

		// Force a reconcile and assert the controller logs the skip line.
		since := time.Now().UTC()
		bumpReconcile(t, ready)

		assertOperatorLogged(t, since, "organization already in sync, skipping update", "name", orgName)

		final := &keycloakv1beta1.KeycloakOrganization{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: org.Name, Namespace: org.Namespace}, final))
		require.True(t, final.Status.Ready, "organization should remain Ready after skipped reconcile")
	})

	t.Run("KeycloakOrganization_SendsRedirectUrlAndNamesIgnoredKeys", func(t *testing.T) {
		instance := &keycloakv1beta1.KeycloakInstance{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: instanceName, Namespace: testNamespace}, instance))
		if instance.Status.Version == "" || instance.Status.Version[0:2] < "26" {
			t.Skip("Organizations require Keycloak 26.0.0 or later")
		}

		realmName := createTestRealmWithOrganizations(t, instanceName, "drift-org-url")

		orgName := fmt.Sprintf("drift-org-url-%d", time.Now().UnixNano())
		const unusedID = "00000000-0000-0000-0000-000000000000"
		// Keycloak accepts id and identityProviders and discards them, and
		// never returns them, so left in the comparison they would make the
		// operator PUT on every reconcile.
		org := &keycloakv1beta1.KeycloakOrganization{
			ObjectMeta: metav1.ObjectMeta{
				Name:      orgName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakOrganizationSpec{
				Name:     strPtr(orgName),
				RealmRef: &keycloakv1beta1.ResourceRef{Name: realmName},
				Definition: rawJSON(fmt.Sprintf(`{
					"alias": "%s",
					"enabled": true,
					"redirectUrl": "https://app.example.com/after-login",
					"domains": [{"name": "%s.example.com"}],
					"id": "%s",
					"identityProviders": [{"alias": "not-linked-here"}]
				}`, orgName, orgName, unusedID)),
			},
		}
		require.NoError(t, k8sClient.Create(ctx, org))
		t.Cleanup(func() { k8sClient.Delete(ctx, org) })

		waitForOrganizationReady(t, org.Name, org.Namespace)

		ready := &keycloakv1beta1.KeycloakOrganization{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: org.Name, Namespace: org.Namespace}, ready))
		require.Contains(t, ready.Status.Message, "ignored definition keys: id, identityProviders",
			"the keys Keycloak ignores should be named in the status")

		kc := getInternalKeycloakClient(t)
		raw, err := kc.GetOrganizationRaw(ctx, realmName, ready.Status.OrganizationID)
		require.NoError(t, err)
		var orgMap map[string]interface{}
		require.NoError(t, json.Unmarshal(raw, &orgMap))
		require.Equal(t, "https://app.example.com/after-login", orgMap["redirectUrl"], "redirectUrl should reach Keycloak")
		require.NotEqual(t, unusedID, orgMap["id"], "Keycloak generates the organization id")

		since := time.Now().UTC()
		bumpReconcile(t, ready)
		assertOperatorLogged(t, since, "organization already in sync, skipping update", "name", orgName)

		final := &keycloakv1beta1.KeycloakOrganization{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: org.Name, Namespace: org.Namespace}, final))
		require.True(t, final.Status.Ready, "organization should remain Ready after skipped reconcile")
	})

	t.Run("KeycloakOrganization_KeepsUndeclaredFieldsAndClearsEmptiedOnes", func(t *testing.T) {
		instance := &keycloakv1beta1.KeycloakInstance{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: instanceName, Namespace: testNamespace}, instance))
		if instance.Status.Version == "" || instance.Status.Version[0:2] < "26" {
			t.Skip("Organizations require Keycloak 26.0.0 or later")
		}

		realmName := createTestRealmWithOrganizations(t, instanceName, "drift-org-keep")

		orgName := fmt.Sprintf("drift-org-keep-%d", time.Now().UnixNano())
		org := &keycloakv1beta1.KeycloakOrganization{
			ObjectMeta: metav1.ObjectMeta{
				Name:      orgName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakOrganizationSpec{
				Name:       strPtr(orgName),
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				Definition: rawJSON(fmt.Sprintf(`{"alias": "%s", "description": "first"}`, orgName)),
			},
		}
		require.NoError(t, k8sClient.Create(ctx, org))
		t.Cleanup(func() { k8sClient.Delete(ctx, org) })

		waitForOrganizationReady(t, org.Name, org.Namespace)

		key := types.NamespacedName{Name: org.Name, Namespace: org.Namespace}
		updated := &keycloakv1beta1.KeycloakOrganization{}
		require.NoError(t, k8sClient.Get(ctx, key, updated))
		orgID := updated.Status.OrganizationID

		kc := getInternalKeycloakClient(t)
		orgMap := func() map[string]interface{} {
			t.Helper()
			raw, err := kc.GetOrganizationRaw(ctx, realmName, orgID)
			require.NoError(t, err)
			var m map[string]interface{}
			require.NoError(t, json.Unmarshal(raw, &m))
			return m
		}

		// A redirect URL and a disabled flag set in the Admin Console: the
		// resource declares neither.
		require.NoError(t, kc.UpdateOrganization(ctx, realmName, orgID, json.RawMessage(fmt.Sprintf(
			`{"id": "%s", "name": "%s", "alias": "%s", "enabled": false, "description": "first", "redirectUrl": "https://admin.example.com/console"}`,
			orgID, orgName, orgName))))
		require.Equal(t, "https://admin.example.com/console", orgMap()["redirectUrl"])
		require.Equal(t, false, orgMap()["enabled"])

		// Keycloak's PUT replaces redirectUrl and sets enabled back to true, so
		// a changed description must be written on top of what Keycloak has
		// instead of clearing them.
		require.NoError(t, k8sClient.Get(ctx, key, updated))
		updated.Spec.Definition = rawJSON(fmt.Sprintf(`{"alias": "%s", "description": "second"}`, orgName))
		require.NoError(t, k8sClient.Update(ctx, updated))
		require.Eventually(t, func() bool {
			return orgMap()["description"] == "second"
		}, 30*time.Second, time.Second, "changed description should reach Keycloak")
		require.Equal(t, "https://admin.example.com/console", orgMap()["redirectUrl"],
			"a field the resource does not declare should survive the update")
		require.Equal(t, false, orgMap()["enabled"],
			"an enabled flag the resource does not declare should survive the update")

		// Declaring the field empty clears it. Keycloak then leaves the key out
		// of its answer, which must not look like drift.
		require.NoError(t, k8sClient.Get(ctx, key, updated))
		updated.Spec.Definition = rawJSON(fmt.Sprintf(`{"alias": "%s", "description": "second", "redirectUrl": ""}`, orgName))
		require.NoError(t, k8sClient.Update(ctx, updated))
		require.Eventually(t, func() bool {
			_, present := orgMap()["redirectUrl"]
			return !present
		}, 30*time.Second, time.Second, "redirectUrl declared empty should be cleared in Keycloak")

		final := &keycloakv1beta1.KeycloakOrganization{}
		require.NoError(t, k8sClient.Get(ctx, key, final))
		require.True(t, final.Status.Ready, "organization should remain Ready after the update")

		since := time.Now().UTC()
		bumpReconcile(t, final)
		assertOperatorLogged(t, since, "organization already in sync, skipping update", "name", orgName)
	})

	t.Run("KeycloakOrganization_PropagatesRemovedAttributes", func(t *testing.T) {
		instance := &keycloakv1beta1.KeycloakInstance{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: instanceName, Namespace: testNamespace}, instance))
		if instance.Status.Version == "" || instance.Status.Version[0:2] < "26" {
			t.Skip("Organizations require Keycloak 26.0.0 or later")
		}

		realmName := createTestRealmWithOrganizations(t, instanceName, "drift-org-attrs")

		orgName := fmt.Sprintf("drift-org-attrs-%d", time.Now().UnixNano())
		org := &keycloakv1beta1.KeycloakOrganization{
			ObjectMeta: metav1.ObjectMeta{
				Name:      orgName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakOrganizationSpec{
				Name:     strPtr(orgName),
				RealmRef: &keycloakv1beta1.ResourceRef{Name: realmName},
				Definition: rawJSON(fmt.Sprintf(
					`{"alias": "%s", "attributes": {"team": ["a", "b"], "tier": ["1"]}}`, orgName)),
			},
		}
		require.NoError(t, k8sClient.Create(ctx, org))
		t.Cleanup(func() { k8sClient.Delete(ctx, org) })

		waitForOrganizationReady(t, org.Name, org.Namespace)

		key := types.NamespacedName{Name: org.Name, Namespace: org.Namespace}
		updated := &keycloakv1beta1.KeycloakOrganization{}
		require.NoError(t, k8sClient.Get(ctx, key, updated))

		kc := getInternalKeycloakClient(t)
		attributes := func() map[string]interface{} {
			t.Helper()
			raw, err := kc.GetOrganizationRaw(ctx, realmName, updated.Status.OrganizationID)
			require.NoError(t, err)
			var m map[string]interface{}
			require.NoError(t, json.Unmarshal(raw, &m))
			attrs, _ := m["attributes"].(map[string]interface{})
			return attrs
		}
		require.Contains(t, attributes(), "tier")

		since := time.Now().UTC()
		bumpReconcile(t, updated)
		assertOperatorLogged(t, since, "organization already in sync, skipping update", "name", orgName)

		// The PUT replaces attributes as a whole, so an attribute dropped from
		// the CR must reach Keycloak although the remaining ones match.
		require.NoError(t, k8sClient.Get(ctx, key, updated))
		updated.Spec.Definition = rawJSON(fmt.Sprintf(`{"alias": "%s", "attributes": {"team": ["a", "b"]}}`, orgName))
		require.NoError(t, k8sClient.Update(ctx, updated))
		require.Eventually(t, func() bool {
			_, present := attributes()["tier"]
			return !present
		}, 30*time.Second, time.Second, "attribute removed from the CR should be removed in Keycloak")
		require.Contains(t, attributes(), "team")

		// An empty map clears the attributes.
		require.NoError(t, k8sClient.Get(ctx, key, updated))
		updated.Spec.Definition = rawJSON(fmt.Sprintf(`{"alias": "%s", "attributes": {}}`, orgName))
		require.NoError(t, k8sClient.Update(ctx, updated))
		require.Eventually(t, func() bool {
			return len(attributes()) == 0
		}, 30*time.Second, time.Second, "an empty attributes map should clear the attributes in Keycloak")

		final := &keycloakv1beta1.KeycloakOrganization{}
		require.NoError(t, k8sClient.Get(ctx, key, final))
		require.True(t, final.Status.Ready, "organization should remain Ready after the update")

		since = time.Now().UTC()
		bumpReconcile(t, final)
		assertOperatorLogged(t, since, "organization already in sync, skipping update", "name", orgName)
	})

	t.Run("KeycloakRole_SkipsUpdate", func(t *testing.T) {
		realmName := createTestRealm(t, instanceName, "drift-role")

		roleName := fmt.Sprintf("drift-role-%d", time.Now().UnixNano())
		// attributes is not part of keycloak.RoleRepresentation, so the
		// controller must diff against the raw GET for this to stay in sync.
		role := &keycloakv1beta1.KeycloakRole{
			ObjectMeta: metav1.ObjectMeta{
				Name:      roleName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakRoleSpec{
				RealmRef: &keycloakv1beta1.ResourceRef{Name: realmName},
				Name:     strPtr(roleName),
				Definition: rawJSON(`{
					"description": "drift role",
					"attributes": {"permission": ["read", "write"]}
				}`),
			},
		}
		require.NoError(t, k8sClient.Create(ctx, role))
		t.Cleanup(func() { k8sClient.Delete(ctx, role) })

		waitForRoleReady(t, role.Name, role.Namespace)

		updated := &keycloakv1beta1.KeycloakRole{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: role.Name, Namespace: role.Namespace}, updated))

		since := time.Now().UTC()
		bumpReconcile(t, updated)

		assertOperatorLogged(t, since, "role already in sync, skipping update", "name", roleName)

		final := &keycloakv1beta1.KeycloakRole{}
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: role.Name, Namespace: role.Namespace}, final))
		require.True(t, final.Status.Ready, "role should remain Ready after skipped reconcile")
	})

	t.Run("KeycloakGroup_SkipsUpdateAndPropagatesRemovedAttribute", func(t *testing.T) {
		realmName := createTestRealm(t, instanceName, "drift-group")

		groupName := fmt.Sprintf("drift-group-%d", time.Now().UnixNano())
		group := &keycloakv1beta1.KeycloakGroup{
			ObjectMeta: metav1.ObjectMeta{
				Name:      groupName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakGroupSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				Name:       strPtr(groupName),
				Definition: rawJSON(`{"attributes": {"team": ["a", "b"], "tier": ["1"]}}`),
			},
		}
		require.NoError(t, k8sClient.Create(ctx, group))
		t.Cleanup(func() { k8sClient.Delete(ctx, group) })

		key := types.NamespacedName{Name: group.Name, Namespace: group.Namespace}
		gvk := keycloakv1beta1.GroupVersion.WithKind("KeycloakGroup")
		waitForUnstructuredReady(t, gvk, key)

		// Before #209 the controller sent a PUT on every pass.
		updated := &keycloakv1beta1.KeycloakGroup{}
		require.NoError(t, k8sClient.Get(ctx, key, updated))
		require.NotEmpty(t, updated.Status.GroupID)

		since := time.Now().UTC()
		bumpReconcile(t, updated)
		assertOperatorLogged(t, since, "group already in sync, skipping update", "name", groupName)

		// A group PUT replaces attributes, so an attribute dropped from the
		// CR must still reach Keycloak although the remaining ones match.
		require.NoError(t, k8sClient.Get(ctx, key, updated))
		updated.Spec.Definition = rawJSON(`{"attributes": {"team": ["a", "b"]}}`)
		since = time.Now().UTC()
		require.NoError(t, k8sClient.Update(ctx, updated))
		assertOperatorLogged(t, since, "group updated successfully", "name", groupName)

		kc := getInternalKeycloakClient(t)
		raw, err := kc.GetGroupRaw(ctx, realmName, updated.Status.GroupID)
		require.NoError(t, err)
		var groupMap map[string]interface{}
		require.NoError(t, json.Unmarshal(raw, &groupMap))
		attributes, _ := groupMap["attributes"].(map[string]interface{})
		require.Contains(t, attributes, "team")
		require.NotContains(t, attributes, "tier", "attribute removed from the CR should be removed in Keycloak")

		final := &keycloakv1beta1.KeycloakGroup{}
		require.NoError(t, k8sClient.Get(ctx, key, final))
		require.True(t, final.Status.Ready, "group should remain Ready after the update")

		since = time.Now().UTC()
		bumpReconcile(t, final)
		assertOperatorLogged(t, since, "group already in sync, skipping update", "name", groupName)
	})

	t.Run("KeycloakClientScope_SkipsUpdate", func(t *testing.T) {
		realmName := createTestRealm(t, instanceName, "drift-scope")

		scopeName := fmt.Sprintf("drift-scope-%d", time.Now().UnixNano())
		scope := &keycloakv1beta1.KeycloakClientScope{
			ObjectMeta: metav1.ObjectMeta{
				Name:      scopeName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientScopeSpec{
				RealmRef: &keycloakv1beta1.ResourceRef{Name: realmName},
				Name:     strPtr(scopeName),
				Definition: rawJSON(`{
					"description": "drift scope",
					"protocol": "openid-connect",
					"attributes": {"include.in.token.scope": "true"}
				}`),
			},
		}
		require.NoError(t, k8sClient.Create(ctx, scope))
		t.Cleanup(func() { k8sClient.Delete(ctx, scope) })

		key := types.NamespacedName{Name: scope.Name, Namespace: scope.Namespace}
		gvk := keycloakv1beta1.GroupVersion.WithKind("KeycloakClientScope")
		waitForUnstructuredReady(t, gvk, key)

		updated := &keycloakv1beta1.KeycloakClientScope{}
		require.NoError(t, k8sClient.Get(ctx, key, updated))

		since := time.Now().UTC()
		bumpReconcile(t, updated)
		assertOperatorLogged(t, since, "client scope already in sync, skipping update", "name", scopeName)

		// A real change is still written, once.
		require.NoError(t, k8sClient.Get(ctx, key, updated))
		updated.Spec.Definition = rawJSON(`{
			"description": "drift scope",
			"protocol": "openid-connect",
			"attributes": {"include.in.token.scope": "false"}
		}`)
		since = time.Now().UTC()
		require.NoError(t, k8sClient.Update(ctx, updated))
		assertOperatorLogged(t, since, "client scope updated successfully", "name", scopeName)

		final := &keycloakv1beta1.KeycloakClientScope{}
		require.NoError(t, k8sClient.Get(ctx, key, final))
		require.True(t, final.Status.Ready, "client scope should remain Ready after the update")

		since = time.Now().UTC()
		bumpReconcile(t, final)
		assertOperatorLogged(t, since, "client scope already in sync, skipping update", "name", scopeName)
	})

	t.Run("KeycloakProtocolMapper_SkipsUpdateAndPropagatesRemovedConfigKey", func(t *testing.T) {
		realmName := createTestRealm(t, instanceName, "drift-mapper")

		scopeName := fmt.Sprintf("drift-mapper-scope-%d", time.Now().UnixNano())
		scope := &keycloakv1beta1.KeycloakClientScope{
			ObjectMeta: metav1.ObjectMeta{
				Name:      scopeName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakClientScopeSpec{
				RealmRef:   &keycloakv1beta1.ResourceRef{Name: realmName},
				Name:       strPtr(scopeName),
				Definition: rawJSON(`{"protocol": "openid-connect"}`),
			},
		}
		require.NoError(t, k8sClient.Create(ctx, scope))
		t.Cleanup(func() { k8sClient.Delete(ctx, scope) })
		waitForUnstructuredReady(t, keycloakv1beta1.GroupVersion.WithKind("KeycloakClientScope"),
			types.NamespacedName{Name: scope.Name, Namespace: scope.Namespace})

		// The definition lists fewer config keys than Keycloak stores: it
		// adds defaults such as introspection.token.claim on create and on
		// every PUT, so an exact comparison would never settle.
		mapperName := fmt.Sprintf("drift-mapper-%d", time.Now().UnixNano())
		mapper := &keycloakv1beta1.KeycloakProtocolMapper{
			ObjectMeta: metav1.ObjectMeta{
				Name:      mapperName,
				Namespace: testNamespace,
			},
			Spec: keycloakv1beta1.KeycloakProtocolMapperSpec{
				ClientScopeRef: &keycloakv1beta1.ResourceRef{Name: scopeName},
				Name:           strPtr(mapperName),
				Definition: rawJSON(`{
					"protocol": "openid-connect",
					"protocolMapper": "oidc-usermodel-attribute-mapper",
					"config": {
						"user.attribute": "department",
						"claim.name": "department",
						"jsonType.label": "String",
						"multivalued": "true",
						"id.token.claim": "true",
						"access.token.claim": "true"
					}
				}`),
			},
		}
		require.NoError(t, k8sClient.Create(ctx, mapper))
		t.Cleanup(func() { k8sClient.Delete(ctx, mapper) })

		key := types.NamespacedName{Name: mapper.Name, Namespace: mapper.Namespace}
		gvk := keycloakv1beta1.GroupVersion.WithKind("KeycloakProtocolMapper")
		waitForUnstructuredReady(t, gvk, key)

		updated := &keycloakv1beta1.KeycloakProtocolMapper{}
		require.NoError(t, k8sClient.Get(ctx, key, updated))
		require.NotEmpty(t, updated.Status.ParentID)
		require.NotEmpty(t, updated.Status.LastAppliedDefinitionHash)

		kc := getInternalKeycloakClient(t)
		mapperConfig := func() map[string]interface{} {
			t.Helper()
			mappers, err := kc.GetClientScopeProtocolMappersRaw(ctx, realmName, updated.Status.ParentID)
			require.NoError(t, err)
			for _, raw := range mappers {
				var m map[string]interface{}
				require.NoError(t, json.Unmarshal(raw, &m))
				if m["name"] == mapperName {
					cfg, _ := m["config"].(map[string]interface{})
					return cfg
				}
			}
			t.Fatalf("protocol mapper %s not found in Keycloak", mapperName)
			return nil
		}
		require.Equal(t, "true", mapperConfig()["multivalued"])

		since := time.Now().UTC()
		bumpReconcile(t, updated)
		assertOperatorLogged(t, since, "protocol mapper already in sync, skipping update", "name", mapperName)

		// Changing a config value is written.
		require.NoError(t, k8sClient.Get(ctx, key, updated))
		updated.Spec.Definition = rawJSON(`{
			"protocol": "openid-connect",
			"protocolMapper": "oidc-usermodel-attribute-mapper",
			"config": {
				"user.attribute": "department",
				"claim.name": "dept",
				"jsonType.label": "String",
				"multivalued": "true",
				"id.token.claim": "true",
				"access.token.claim": "true"
			}
		}`)
		since = time.Now().UTC()
		require.NoError(t, k8sClient.Update(ctx, updated))
		assertOperatorLogged(t, since, "protocol mapper updated successfully", "name", mapperName)
		require.Equal(t, "dept", mapperConfig()["claim.name"])

		// Removing a config key is invisible to the subset comparison of
		// config; the last-applied definition hash must force the PUT.
		require.NoError(t, k8sClient.Get(ctx, key, updated))
		updated.Spec.Definition = rawJSON(`{
			"protocol": "openid-connect",
			"protocolMapper": "oidc-usermodel-attribute-mapper",
			"config": {
				"user.attribute": "department",
				"claim.name": "dept",
				"jsonType.label": "String",
				"id.token.claim": "true",
				"access.token.claim": "true"
			}
		}`)
		require.NoError(t, k8sClient.Update(ctx, updated))
		// Poll Keycloak instead of the log: the "updated successfully" line
		// of the previous step is still inside the log window.
		require.Eventually(t, func() bool {
			_, present := mapperConfig()["multivalued"]
			return !present
		}, 30*time.Second, time.Second, "config key removed from the CR should be removed in Keycloak")

		final := &keycloakv1beta1.KeycloakProtocolMapper{}
		require.NoError(t, k8sClient.Get(ctx, key, final))
		require.True(t, final.Status.Ready, "protocol mapper should remain Ready after the update")

		since = time.Now().UTC()
		bumpReconcile(t, final)
		assertOperatorLogged(t, since, "protocol mapper already in sync, skipping update", "name", mapperName)
	})
}

func waitForRoleReady(t *testing.T, name, namespace string) {
	t.Helper()
	err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		role := &keycloakv1beta1.KeycloakRole{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, role); err != nil {
			return false, nil
		}
		return role.Status.Ready, nil
	})
	require.NoError(t, err, "KeycloakRole %s did not become ready", name)
}

// bumpReconcile patches an annotation onto the given object to force the
// controller's For() watch to fire a reconcile event. Spec generation is
// unchanged because annotations live on metadata, so observed-generation
// tracking is unaffected. Returns once the watch event has had a chance
// to fire (caller is expected to assert behaviour afterwards).
func bumpReconcile(t *testing.T, obj client.Object) {
	t.Helper()
	annos := obj.GetAnnotations()
	if annos == nil {
		annos = map[string]string{}
	}
	annos["test/drift-skip-trigger"] = fmt.Sprintf("%d", time.Now().UnixNano())
	obj.SetAnnotations(annos)
	require.NoError(t, k8sClient.Update(ctx, obj))
	// Give the controller-runtime workqueue a moment to process the event.
	// 3s comfortably covers a no-op reconcile (Get+definitionsMatch+log+
	// status update with no Keycloak PUT) on the kind cluster.
	time.Sleep(3 * time.Second)
}

// assertOperatorLogged tails the operator pod logs since `since` and asserts
// the expected log line was emitted with the expected structured field (e.g.
// clientId="foo", alias="bar"). Polls for up to 30s because the operator's
// stdout buffering plus kubectl's --since-time rounding can briefly hide a
// log line that's already been written.
func assertOperatorLogged(t *testing.T, since time.Time, msg, kvKey, kvValue string) {
	t.Helper()
	operatorNS := os.Getenv("OPERATOR_NAMESPACE")
	if operatorNS == "" {
		operatorNS = "keycloak-operator"
	}
	// kubectl logs --since-time is RFC3339 with second precision; round down
	// one second so we don't accidentally crop the line we're looking for.
	sinceFlag := since.Add(-1 * time.Second).Format(time.RFC3339)

	deadline := time.Now().Add(30 * time.Second)
	var lastOut string
	for time.Now().Before(deadline) {
		out, err := exec.Command(
			"kubectl", "logs",
			"-n", operatorNS,
			"-l", "app.kubernetes.io/name=keycloak-operator",
			"--since-time="+sinceFlag,
			"--tail=2000",
		).CombinedOutput()
		if err == nil {
			lastOut = string(out)
			if logsContainSkip(lastOut, msg, kvKey, kvValue) {
				t.Logf("Drift-skip log observed: %q with %s=%q", msg, kvKey, kvValue)
				return
			}
		}
		time.Sleep(1 * time.Second)
	}

	// Dump the captured tail to make a failure debuggable without re-running.
	t.Fatalf(
		"expected operator log line %q with %s=%q since %s, but no matching line found.\n--- last operator log tail ---\n%s",
		msg, kvKey, kvValue, sinceFlag, truncateForLog(lastOut, 4000),
	)
}

// logsContainSkip walks the operator log line-by-line looking for one that
// contains both the message and the structured kv pair. zap dev format emits
// the message as plain text and the structured fields as a trailing JSON
// object, e.g.:
//
//	2026-...  DEBUG  ... client already in sync, skipping update {"clientId": "foo", ...}
//
// so a substring check is sufficient and resilient to field reordering.
func logsContainSkip(logs, msg, kvKey, kvValue string) bool {
	kvNeedle := fmt.Sprintf(`"%s": "%s"`, kvKey, kvValue)
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, msg) && strings.Contains(line, kvNeedle) {
			return true
		}
	}
	return false
}

func truncateForLog(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "...[truncated " + fmt.Sprint(len(s)-n) + " bytes]...\n" + s[len(s)-n:]
}

// waitForKCClientReady waits for a KeycloakClient to reach Ready status.
func waitForKCClientReady(t *testing.T, name, namespace string) {
	t.Helper()
	err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		updated := &keycloakv1beta1.KeycloakClient{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, updated); err != nil {
			return false, nil
		}
		return updated.Status.Ready, nil
	})
	require.NoError(t, err, "KeycloakClient %s/%s did not become ready", namespace, name)
}

// waitForIDPReady waits for a KeycloakIdentityProvider to reach Ready status.
func waitForIDPReady(t *testing.T, name, namespace string) {
	t.Helper()
	err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		updated := &keycloakv1beta1.KeycloakIdentityProvider{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, updated); err != nil {
			return false, nil
		}
		return updated.Status.Ready, nil
	})
	require.NoError(t, err, "KeycloakIdentityProvider %s/%s did not become ready", namespace, name)
}

// waitForRealmReady waits for a KeycloakRealm to reach Ready status.
func waitForRealmReady(t *testing.T, name, namespace string) {
	t.Helper()
	err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		updated := &keycloakv1beta1.KeycloakRealm{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, updated); err != nil {
			return false, nil
		}
		return updated.Status.Ready, nil
	})
	require.NoError(t, err, "KeycloakRealm %s/%s did not become ready", namespace, name)
}

// waitForComponentReady waits for a KeycloakComponent to reach Ready status.
func waitForComponentReady(t *testing.T, name, namespace string) {
	t.Helper()
	err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		updated := &keycloakv1beta1.KeycloakComponent{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, updated); err != nil {
			return false, nil
		}
		return updated.Status.Ready, nil
	})
	require.NoError(t, err, "KeycloakComponent %s/%s did not become ready", namespace, name)
}

// waitForRequiredActionReady waits for a KeycloakRequiredAction to reach Ready status.
func waitForRequiredActionReady(t *testing.T, name, namespace string) {
	t.Helper()
	err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		updated := &keycloakv1beta1.KeycloakRequiredAction{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, updated); err != nil {
			return false, nil
		}
		return updated.Status.Ready, nil
	})
	require.NoError(t, err, "KeycloakRequiredAction %s/%s did not become ready", namespace, name)
}

// waitForOrganizationReady waits for a KeycloakOrganization to reach Ready status.
func waitForOrganizationReady(t *testing.T, name, namespace string) {
	t.Helper()
	err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		updated := &keycloakv1beta1.KeycloakOrganization{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, updated); err != nil {
			return false, nil
		}
		return updated.Status.Ready, nil
	})
	require.NoError(t, err, "KeycloakOrganization %s/%s did not become ready", namespace, name)
}
