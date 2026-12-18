package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	keycloakv1beta1 "github.com/Hostzero-GmbH/keycloak-operator/api/v1beta1"
	"github.com/Hostzero-GmbH/keycloak-operator/internal/keycloak"
)

// Default timing constants
const (
	// DefaultSyncPeriod is the default interval for re-checking successfully reconciled resources.
	// This allows detecting drift in Keycloak and ensuring resources stay in sync.
	DefaultSyncPeriod = 5 * time.Minute
)

// Global controller configuration (set once at startup)
var (
	globalSyncPeriod     = DefaultSyncPeriod
	globalSyncPeriodOnce sync.Once
)

// SetSyncPeriod sets the global sync period for all controllers.
// This should only be called once during initialization, before any controllers start.
func SetSyncPeriod(d time.Duration) {
	globalSyncPeriodOnce.Do(func() {
		globalSyncPeriod = d
	})
}

// GetSyncPeriod returns the configured sync period for controllers.
func GetSyncPeriod() time.Duration {
	return globalSyncPeriod
}

// GetKeycloakConfigFromInstance builds the Keycloak client configuration from a KeycloakInstance
func GetKeycloakConfigFromInstance(ctx context.Context, c client.Client, instance *keycloakv1beta1.KeycloakInstance) (keycloak.Config, error) {
	cfg := keycloak.Config{
		BaseURL: instance.Spec.BaseUrl,
	}

	if instance.Spec.Realm != nil {
		cfg.Realm = *instance.Spec.Realm
	}

	auth := instance.Spec.Auth
	switch {
	case auth.ClientCredentials != nil:
		clientID, clientSecret, err := resolveClientCredentials(ctx, c, auth.ClientCredentials, instance.Namespace)
		if err != nil {
			return cfg, err
		}
		cfg.ClientID = clientID
		cfg.ClientSecret = clientSecret
	case auth.PasswordGrant != nil:
		username, password, err := resolvePasswordGrant(ctx, c, auth.PasswordGrant, instance.Namespace)
		if err != nil {
			return cfg, err
		}
		cfg.Username = username
		cfg.Password = password
	default:
		return cfg, fmt.Errorf("auth.passwordGrant or auth.clientCredentials must be set")
	}

	if instance.Spec.TLS != nil {
		cfg.InsecureSkipVerify = instance.Spec.TLS.InsecureSkipVerify
		if instance.Spec.TLS.CACert != nil {
			pem, err := resolveCACert(ctx, c, instance.Spec.TLS.CACert, instance.Namespace)
			if err != nil {
				return cfg, err
			}
			cfg.CACert = pem
		}
	}

	return cfg, nil
}

// GetKeycloakConfigFromClusterInstance builds the Keycloak client configuration from a ClusterKeycloakInstance
func GetKeycloakConfigFromClusterInstance(ctx context.Context, c client.Client, instance *keycloakv1beta1.ClusterKeycloakInstance) (keycloak.Config, error) {
	cfg := keycloak.Config{
		BaseURL: instance.Spec.BaseUrl,
	}

	if instance.Spec.Realm != nil {
		cfg.Realm = *instance.Spec.Realm
	}

	auth := instance.Spec.Auth
	switch {
	case auth.ClientCredentials != nil:
		clientID, clientSecret, err := resolveClusterClientCredentials(ctx, c, auth.ClientCredentials)
		if err != nil {
			return cfg, err
		}
		cfg.ClientID = clientID
		cfg.ClientSecret = clientSecret
	case auth.PasswordGrant != nil:
		username, password, err := resolveClusterPasswordGrant(ctx, c, auth.PasswordGrant)
		if err != nil {
			return cfg, err
		}
		cfg.Username = username
		cfg.Password = password
	default:
		return cfg, fmt.Errorf("auth.passwordGrant or auth.clientCredentials must be set")
	}

	if instance.Spec.TLS != nil {
		cfg.InsecureSkipVerify = instance.Spec.TLS.InsecureSkipVerify
		if instance.Spec.TLS.CACert != nil {
			pem, err := resolveClusterCACert(ctx, c, instance.Spec.TLS.CACert)
			if err != nil {
				return cfg, err
			}
			cfg.CACert = pem
		}
	}

	return cfg, nil
}

// resolvePasswordGrant loads the admin credentials Secret referenced by spec
// from the instance namespace and returns (username, password). The inline
// Username takes precedence over the value stored under SecretRef.UsernameKey.
//
// Secrets are never read from another namespace: a namespaced KeycloakInstance
// is created with namespace-scoped RBAC, and combined with an attacker-chosen
// baseUrl a cross-namespace ref would let its creator exfiltrate any Secret in
// the cluster.
func resolvePasswordGrant(ctx context.Context, c client.Client, spec *keycloakv1beta1.PasswordGrantSpec, namespace string) (string, string, error) {
	return passwordGrantFromSecret(ctx, c, namespace, spec.SecretRef.Name, spec.SecretRef.UsernameKey, spec.SecretRef.PasswordKey, spec.Username)
}

// resolveClientCredentials loads the client-credentials Secret referenced by
// spec from the instance namespace and returns (clientID, clientSecret). The
// inline ClientID takes precedence over the value stored under
// SecretRef.ClientIdKey. See resolvePasswordGrant on why the namespace is fixed.
func resolveClientCredentials(ctx context.Context, c client.Client, spec *keycloakv1beta1.ClientCredentialsSpec, namespace string) (string, string, error) {
	return clientCredentialsFromSecret(ctx, c, namespace, spec.SecretRef.Name, spec.SecretRef.ClientIdKey, spec.SecretRef.ClientSecretKey, spec.ClientID)
}

// resolveClusterPasswordGrant is the cluster-scoped variant of
// resolvePasswordGrant; namespace is required on the SecretRef.
func resolveClusterPasswordGrant(ctx context.Context, c client.Client, spec *keycloakv1beta1.ClusterPasswordGrantSpec) (string, string, error) {
	return passwordGrantFromSecret(ctx, c, spec.SecretRef.Namespace, spec.SecretRef.Name, spec.SecretRef.UsernameKey, spec.SecretRef.PasswordKey, spec.Username)
}

// resolveCACert loads a PEM-encoded CA bundle from the referenced Secret or
// ConfigMap in the instance namespace. The CEL XValidation on CACertSource
// guarantees exactly one of secretRef / configMapRef is set. See
// resolvePasswordGrant on why the namespace is fixed.
func resolveCACert(ctx context.Context, c client.Client, src *keycloakv1beta1.CACertSource, namespace string) (string, error) {
	switch {
	case src.SecretRef != nil:
		return readSecretKey(ctx, c, namespace, src.SecretRef.Name, src.SecretRef.Key, "ca.crt", "caCert secret")
	case src.ConfigMapRef != nil:
		key := src.ConfigMapRef.Key
		if key == "" {
			key = "ca.crt"
		}
		cm := &corev1.ConfigMap{}
		if err := c.Get(ctx, types.NamespacedName{Name: src.ConfigMapRef.Name, Namespace: namespace}, cm); err != nil {
			return "", fmt.Errorf("failed to get caCert configmap: %w", err)
		}
		data, ok := cm.Data[key]
		if !ok {
			return "", fmt.Errorf("caCert key %q not found in configmap %s/%s", key, namespace, src.ConfigMapRef.Name)
		}
		return data, nil
	default:
		return "", fmt.Errorf("caCert source must set secretRef or configMapRef")
	}
}

// resolveClusterCACert is the cluster-scoped variant of resolveCACert.
func resolveClusterCACert(ctx context.Context, c client.Client, src *keycloakv1beta1.ClusterCACertSource) (string, error) {
	switch {
	case src.SecretRef != nil:
		return readSecretKey(ctx, c, src.SecretRef.Namespace, src.SecretRef.Name, src.SecretRef.Key, "ca.crt", "caCert secret")
	case src.ConfigMapRef != nil:
		key := src.ConfigMapRef.Key
		if key == "" {
			key = "ca.crt"
		}
		cm := &corev1.ConfigMap{}
		if err := c.Get(ctx, types.NamespacedName{Name: src.ConfigMapRef.Name, Namespace: src.ConfigMapRef.Namespace}, cm); err != nil {
			return "", fmt.Errorf("failed to get caCert configmap: %w", err)
		}
		data, ok := cm.Data[key]
		if !ok {
			return "", fmt.Errorf("caCert key %q not found in configmap %s/%s", key, src.ConfigMapRef.Namespace, src.ConfigMapRef.Name)
		}
		return data, nil
	default:
		return "", fmt.Errorf("caCert source must set secretRef or configMapRef")
	}
}

// resolveClusterClientCredentials is the cluster-scoped variant of
// resolveClientCredentials; namespace is required on the SecretRef.
func resolveClusterClientCredentials(ctx context.Context, c client.Client, spec *keycloakv1beta1.ClusterClientCredentialsSpec) (string, string, error) {
	return clientCredentialsFromSecret(ctx, c, spec.SecretRef.Namespace, spec.SecretRef.Name, spec.SecretRef.ClientIdKey, spec.SecretRef.ClientSecretKey, spec.ClientID)
}

// passwordGrantFromSecret reads admin credentials from a Secret. A non-empty
// inlineUsername takes precedence over the value stored under usernameKey.
func passwordGrantFromSecret(ctx context.Context, c client.Client, namespace, name, usernameKey, passwordKey string, inlineUsername *string) (string, string, error) {
	const what = "credentials secret"
	secret, err := getReferencedSecret(ctx, c, namespace, name, what)
	if err != nil {
		return "", "", err
	}

	var username string
	if inlineUsername != nil && *inlineUsername != "" {
		username = *inlineUsername
	} else if username, err = secretValue(secret, usernameKey, "username", what); err != nil {
		return "", "", err
	}

	password, err := secretValue(secret, passwordKey, "password", what)
	if err != nil {
		return "", "", err
	}
	return username, password, nil
}

// clientCredentialsFromSecret reads client credentials from a Secret. A
// non-empty inlineClientID takes precedence over the value stored under
// clientIdKey.
func clientCredentialsFromSecret(ctx context.Context, c client.Client, namespace, name, clientIdKey, clientSecretKey string, inlineClientID *string) (string, string, error) {
	const what = "client credentials secret"
	secret, err := getReferencedSecret(ctx, c, namespace, name, what)
	if err != nil {
		return "", "", err
	}

	var clientID string
	if inlineClientID != nil && *inlineClientID != "" {
		clientID = *inlineClientID
	} else if clientID, err = secretValue(secret, clientIdKey, "client-id", what); err != nil {
		return "", "", err
	}

	clientSecret, err := secretValue(secret, clientSecretKey, "client-secret", what)
	if err != nil {
		return "", "", err
	}
	return clientID, clientSecret, nil
}

// mergeIDIntoDefinition merges an ID field into a JSON definition
func mergeIDIntoDefinition(definition json.RawMessage, id *string) json.RawMessage {
	if id == nil || *id == "" {
		return definition
	}

	// Parse the definition as a map
	var defMap map[string]interface{}
	if err := json.Unmarshal(definition, &defMap); err != nil {
		// If we can't parse, return original
		return definition
	}

	// Add or update the id field
	defMap["id"] = *id

	// Marshal back to JSON
	result, err := json.Marshal(defMap)
	if err != nil {
		return definition
	}

	return result
}

// withDriftKeys appends the names of the keys in which the desired definition
// differs from Keycloak to the values of an "updating ..." log line. Nothing is
// appended when no key could be named, for instance because the current state
// could not be fetched.
func withDriftKeys(keys []string, keysAndValues ...interface{}) []interface{} {
	if len(keys) > 0 {
		keysAndValues = append(keysAndValues, "driftKeys", keys)
	}
	return keysAndValues
}

// findRawByName returns the id and the raw representation of the first item of a
// raw Keycloak listing whose "name" equals name. An empty id and a nil raw mean
// that no such item exists, or that it carries no id.
func findRawByName(items []json.RawMessage, name string) (string, json.RawMessage) {
	for _, item := range items {
		var head struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(item, &head); err != nil {
			continue
		}
		if head.Name == name && head.ID != "" {
			return head.ID, item
		}
	}
	return "", nil
}

// ptrString is a helper to create a pointer to a string
func ptrString(s string) *string {
	return &s
}

// mergeSmtpCredentials injects SMTP user/password into the definition's smtpServer map.
// If smtpServer doesn't exist yet, it is created.
func mergeSmtpCredentials(definition json.RawMessage, user, password string) json.RawMessage {
	var defMap map[string]interface{}
	if err := json.Unmarshal(definition, &defMap); err != nil {
		return definition
	}

	smtp, ok := defMap["smtpServer"].(map[string]interface{})
	if !ok {
		smtp = make(map[string]interface{})
	}
	smtp["user"] = user
	smtp["password"] = password
	defMap["smtpServer"] = smtp

	result, err := json.Marshal(defMap)
	if err != nil {
		return definition
	}
	return result
}

// getKeycloakClientForInstance resolves a ready namespaced KeycloakInstance to
// an admin client. Also returns the server version from the instance status.
func getKeycloakClientForInstance(ctx context.Context, c client.Client, clientManager *keycloak.ClientManager, key types.NamespacedName) (*keycloak.Client, string, error) {
	instance := &keycloakv1beta1.KeycloakInstance{}
	if err := c.Get(ctx, key, instance); err != nil {
		return nil, "", fmt.Errorf("failed to get KeycloakInstance %s: %w", key, err)
	}
	if !instance.Status.Ready {
		return nil, "", fmt.Errorf("KeycloakInstance %s is not ready", key)
	}
	cfg, err := GetKeycloakConfigFromInstance(ctx, c, instance)
	if err != nil {
		return nil, "", fmt.Errorf("failed to get Keycloak config from KeycloakInstance %s: %w", key, err)
	}
	kc := clientManager.GetOrCreateClient(key.String(), cfg)
	if kc == nil {
		return nil, "", fmt.Errorf("Keycloak client not available for instance %s", key)
	}
	return kc, instance.Status.Version, nil
}

// namespaceAllowed reports whether a resource in namespace may reference a
// cluster-scoped resource carrying the given spec.allowedNamespaces. A nil list
// allows every namespace; an empty one allows none.
func namespaceAllowed(allowed *[]string, namespace string) bool {
	return allowed == nil || slices.Contains(*allowed, namespace)
}

// checkClusterInstanceAccess rejects a reference from namespace to a
// ClusterKeycloakInstance whose spec.allowedNamespaces does not list it.
func checkClusterInstanceAccess(instance *keycloakv1beta1.ClusterKeycloakInstance, namespace string) error {
	if !namespaceAllowed(instance.Spec.AllowedNamespaces, namespace) {
		return fmt.Errorf("namespace %s is not allowed to reference ClusterKeycloakInstance %s (spec.allowedNamespaces)", namespace, instance.Name)
	}
	return nil
}

// getKeycloakClientForClusterInstance is the ClusterKeycloakInstance variant of
// getKeycloakClientForInstance. namespace is the namespace of the KeycloakRealm
// carrying the clusterInstanceRef and is checked against the instance's
// spec.allowedNamespaces; pass "" for a cluster-scoped referrer, which is not
// restricted.
func getKeycloakClientForClusterInstance(ctx context.Context, c client.Client, clientManager *keycloak.ClientManager, name, namespace string) (*keycloak.Client, string, error) {
	instance := &keycloakv1beta1.ClusterKeycloakInstance{}
	if err := c.Get(ctx, types.NamespacedName{Name: name}, instance); err != nil {
		return nil, "", fmt.Errorf("failed to get ClusterKeycloakInstance %s: %w", name, err)
	}
	if namespace != "" {
		if err := checkClusterInstanceAccess(instance, namespace); err != nil {
			return nil, "", err
		}
	}
	if !instance.Status.Ready {
		return nil, "", fmt.Errorf("ClusterKeycloakInstance %s is not ready", name)
	}
	cfg, err := GetKeycloakConfigFromClusterInstance(ctx, c, instance)
	if err != nil {
		return nil, "", fmt.Errorf("failed to get Keycloak config from ClusterKeycloakInstance %s: %w", name, err)
	}
	kc := clientManager.GetOrCreateClient(clusterInstanceKey(name), cfg)
	if kc == nil {
		return nil, "", fmt.Errorf("Keycloak client not available for cluster instance %s", name)
	}
	return kc, instance.Status.Version, nil
}

// RealmResolution is the result of resolving a realmRef/clusterRealmRef pair.
type RealmResolution struct {
	Client *keycloak.Client
	// RealmName is the realm's resolved identifier (spec.realmName, surfaced
	// via status); it is never read from the realm's definition.
	RealmName string
	// Version is the Keycloak server version reported by the resolved instance,
	// usable for version-gated features (organizations, etc.).
	Version string
	// Exactly one of Realm / ClusterRealm is set, matching the reference kind.
	Realm        *keycloakv1beta1.KeycloakRealm
	ClusterRealm *keycloakv1beta1.ClusterKeycloakRealm
}

// StatusRealm returns the resolved realm in the form reported in a resource's
// status.realm: "<namespace>/<name>" for a KeycloakRealm, the bare name for a
// ClusterKeycloakRealm.
func (res *RealmResolution) StatusRealm() *keycloakv1beta1.RealmRef {
	ref := &keycloakv1beta1.RealmRef{}
	switch {
	case res.ClusterRealm != nil:
		ref.ClusterRealmRef = res.ClusterRealm.Name
	case res.Realm != nil:
		ref.RealmRef = fmt.Sprintf("%s/%s", res.Realm.Namespace, res.Realm.Name)
	}
	return ref
}

// StatusInstance returns the instance the resolved realm lives on, in the form
// reported in a resource's status.instance: "<namespace>/<name>" for a
// KeycloakInstance, the bare name for a ClusterKeycloakInstance.
func (res *RealmResolution) StatusInstance() *keycloakv1beta1.InstanceRef {
	ref := &keycloakv1beta1.InstanceRef{}
	switch {
	case res.ClusterRealm != nil && res.ClusterRealm.Spec.ClusterInstanceRef != nil:
		ref.ClusterInstanceRef = res.ClusterRealm.Spec.ClusterInstanceRef.Name
	case res.ClusterRealm != nil && res.ClusterRealm.Spec.InstanceRef != nil:
		ref.InstanceRef = fmt.Sprintf("%s/%s", res.ClusterRealm.Spec.InstanceRef.Namespace, res.ClusterRealm.Spec.InstanceRef.Name)
	case res.Realm != nil && res.Realm.Spec.ClusterInstanceRef != nil:
		ref.ClusterInstanceRef = res.Realm.Spec.ClusterInstanceRef.Name
	case res.Realm != nil && res.Realm.Spec.InstanceRef != nil:
		ref.InstanceRef = fmt.Sprintf("%s/%s", res.Realm.Namespace, res.Realm.Spec.InstanceRef.Name)
	}
	return ref
}

// RecordIn stores the resolved references in a resource's status.instance and
// status.realm fields. Every controller of a realm-scoped kind calls it after
// ResolveRealm succeeds; the next status write persists the values. When
// resolution fails nothing is recorded, so the status keeps the references
// that were resolved last.
func (res *RealmResolution) RecordIn(instance **keycloakv1beta1.InstanceRef, realm **keycloakv1beta1.RealmRef) {
	*instance = res.StatusInstance()
	*realm = res.StatusRealm()
}

// ResolveRealm resolves a resource's realmRef or clusterRealmRef to a ready
// Keycloak admin client, following the realm's instanceRef or
// clusterInstanceRef. It is the single source of truth for realm reference
// resolution: controllers must not re-implement it, so that every valid
// reference combination is supported everywhere, and so that
// spec.allowedNamespaces of a ClusterKeycloakRealm or ClusterKeycloakInstance
// is enforced for every kind. namespace is the namespace of the resource
// carrying the reference.
func ResolveRealm(ctx context.Context, c client.Client, clientManager *keycloak.ClientManager, namespace string, realmRef *keycloakv1beta1.ResourceRef, clusterRealmRef *keycloakv1beta1.ClusterResourceRef) (*RealmResolution, error) {
	if clusterRealmRef != nil {
		clusterRealm := &keycloakv1beta1.ClusterKeycloakRealm{}
		if err := c.Get(ctx, types.NamespacedName{Name: clusterRealmRef.Name}, clusterRealm); err != nil {
			if apierrors.IsNotFound(err) {
				return nil, fmt.Errorf("ClusterKeycloakRealm %s not found", clusterRealmRef.Name)
			}
			return nil, fmt.Errorf("failed to get ClusterKeycloakRealm %s: %w", clusterRealmRef.Name, err)
		}
		if !namespaceAllowed(clusterRealm.Spec.AllowedNamespaces, namespace) {
			return nil, fmt.Errorf("namespace %s is not allowed to reference ClusterKeycloakRealm %s (spec.allowedNamespaces)", namespace, clusterRealmRef.Name)
		}
		if !clusterRealm.Status.Ready || clusterRealm.Status.RealmName == "" {
			return nil, fmt.Errorf("ClusterKeycloakRealm %s is not ready", clusterRealmRef.Name)
		}

		var kc *keycloak.Client
		var version string
		var err error
		switch {
		case clusterRealm.Spec.ClusterInstanceRef != nil:
			kc, version, err = getKeycloakClientForClusterInstance(ctx, c, clientManager, clusterRealm.Spec.ClusterInstanceRef.Name, "")
		case clusterRealm.Spec.InstanceRef != nil:
			kc, version, err = getKeycloakClientForInstance(ctx, c, clientManager, types.NamespacedName{
				Name:      clusterRealm.Spec.InstanceRef.Name,
				Namespace: clusterRealm.Spec.InstanceRef.Namespace,
			})
		default:
			err = fmt.Errorf("cluster realm %s has no instanceRef or clusterInstanceRef", clusterRealmRef.Name)
		}
		if err != nil {
			return nil, err
		}
		return &RealmResolution{Client: kc, RealmName: clusterRealm.Status.RealmName, Version: version, ClusterRealm: clusterRealm}, nil
	}

	if realmRef == nil {
		return nil, fmt.Errorf("either realmRef or clusterRealmRef must be specified")
	}

	realmKey := types.NamespacedName{Name: realmRef.Name, Namespace: namespace}
	realm := &keycloakv1beta1.KeycloakRealm{}
	if err := c.Get(ctx, realmKey, realm); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("KeycloakRealm %s not found", realmKey)
		}
		return nil, fmt.Errorf("failed to get KeycloakRealm %s: %w", realmKey, err)
	}
	if !realm.Status.Ready || realm.Status.RealmName == "" {
		return nil, fmt.Errorf("KeycloakRealm %s is not ready", realmKey)
	}

	var kc *keycloak.Client
	var version string
	var err error
	switch {
	case realm.Spec.ClusterInstanceRef != nil:
		kc, version, err = getKeycloakClientForClusterInstance(ctx, c, clientManager, realm.Spec.ClusterInstanceRef.Name, realm.Namespace)
	case realm.Spec.InstanceRef != nil:
		kc, version, err = getKeycloakClientForInstance(ctx, c, clientManager, types.NamespacedName{
			Name:      realm.Spec.InstanceRef.Name,
			Namespace: realm.Namespace,
		})
	default:
		err = fmt.Errorf("realm %s has neither instanceRef nor clusterInstanceRef", realmKey)
	}
	if err != nil {
		return nil, err
	}
	return &RealmResolution{Client: kc, RealmName: realm.Status.RealmName, Version: version, Realm: realm}, nil
}

// ResolveRealmForIDP resolves the realm of a KeycloakIdentityProvider,
// following its realmRef or clusterRealmRef. This is the shared resolver used
// by both the KeycloakIdentityProvider and KeycloakIdentityProviderMapper
// controllers.
func ResolveRealmForIDP(ctx context.Context, c client.Client, clientManager *keycloak.ClientManager, idp *keycloakv1beta1.KeycloakIdentityProvider) (*RealmResolution, error) {
	return ResolveRealm(ctx, c, clientManager, idp.Namespace, idp.Spec.RealmRef, idp.Spec.ClusterRealmRef)
}

// mergeDefinitionConfig merges secretData into definition.config. If the
// config map doesn't exist yet, it is created. Values in secretData take
// precedence over existing entries. When wrapAsList is true (Component
// representations), each value is stored as a single-element string array.
func mergeDefinitionConfig(definition json.RawMessage, secretData map[string]string, wrapAsList bool) json.RawMessage {
	if len(secretData) == 0 {
		return definition
	}

	var defMap map[string]interface{}
	if err := json.Unmarshal(definition, &defMap); err != nil {
		return definition
	}

	cfg, ok := defMap["config"].(map[string]interface{})
	if !ok {
		cfg = make(map[string]interface{})
	}
	for k, v := range secretData {
		if wrapAsList {
			cfg[k] = []string{v}
		} else {
			cfg[k] = v
		}
	}
	defMap["config"] = cfg

	result, err := json.Marshal(defMap)
	if err != nil {
		return definition
	}
	return result
}

// idpDefinitionsMatch compares two IdentityProviderRepresentations for drift-detection,
// stripping fields that Keycloak masks on GET so they don't cause false-positive drift
// (which would otherwise produce an endless update-loop with each reconcile).
//
// Keycloak's `GET /admin/realms/.../identity-provider/instances/{alias}` returns
// `config.clientSecret` as the literal string "**********" instead of the stored value
// — but ONLY when a secret is set. If the IdP has no secret, the field is null/absent.
//
// We strip clientSecret from BOTH sides ONLY when current shows the mask: that means
// Keycloak has *some* secret stored, we can't compare it against our desired value
// anyway, so treat them as equal on that field. If current is null/missing, the IdP
// genuinely has no secret yet and our PUT must push it — leave the field intact so
// the diff fires.
//
// Keycloak 26.0 moved config.hideOnLoginPage to the top-level hideOnLogin. It
// still accepts and applies the config key, but a GET no longer returns it,
// so a definition that sets it would differ forever and be PUT on every
// reconcile. When current has no config key, the desired config key is
// compared with current's hideOnLogin instead (absent means false). Keycloak
// 25 rejects the top-level field, so the config key is the only spelling that
// works on every supported version (#242).
func idpDefinitionsMatch(desired, current json.RawMessage) bool {
	keys, err := idpDriftKeys(desired, current)
	return err == nil && len(keys) == 0
}

// idpDriftKeys names the top-level keys in which the desired identity provider
// differs from the current one, after the rules documented on
// idpDefinitionsMatch have been applied.
func idpDriftKeys(desired, current json.RawMessage) ([]string, error) {
	var desiredMap, currentMap map[string]interface{}
	if err := json.Unmarshal(desired, &desiredMap); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(current, &currentMap); err != nil {
		return nil, err
	}

	dCfg, _ := desiredMap["config"].(map[string]interface{})
	cCfg, _ := currentMap["config"].(map[string]interface{})

	// If Keycloak masked clientSecret in the current state, drop it from both
	// sides so the unobservable value doesn't cause false drift.
	if cs, ok := cCfg["clientSecret"].(string); ok && cs == "**********" {
		delete(cCfg, "clientSecret")
		delete(dCfg, "clientSecret")
	}

	// config.hideOnLoginPage, stored by Keycloak 26+ as hideOnLogin.
	if want, declared := dCfg["hideOnLoginPage"]; declared {
		if _, returned := cCfg["hideOnLoginPage"]; !returned {
			stored, _ := currentMap["hideOnLogin"].(bool)
			if wantBool, ok := configBool(want); ok && wantBool == stored {
				delete(dCfg, "hideOnLoginPage")
			}
		}
	}

	desiredJSON, err := json.Marshal(desiredMap)
	if err != nil {
		return nil, err
	}
	currentJSON, err := json.Marshal(currentMap)
	if err != nil {
		return nil, err
	}
	return definitionDriftKeys(desiredJSON, currentJSON)
}

// configBool reads a boolean from an identity provider config value, which is
// a string in Keycloak's representation ("true"/"false") but may be written as
// a YAML boolean in a manifest.
func configBool(v interface{}) (bool, bool) {
	switch val := v.(type) {
	case bool:
		return val, true
	case string:
		switch strings.ToLower(val) {
		case "true":
			return true, true
		case "false", "":
			return false, true
		}
	}
	return false, false
}

// realmDefinitionsMatch compares two RealmRepresentations for drift-detection,
// stripping fields that Keycloak masks on GET so they don't cause false-positive drift.
//
// Keycloak masks `smtpServer.password` as "**********" on GET when an SMTP password
// is configured. If the operator merges a real password from smtpSecretRef into the
// desired definition, a naive comparison would always report drift and force an
// UpdateRealm every reconcile.
//
// We strip smtpServer.password from BOTH sides ONLY when current shows the mask:
// Keycloak has *some* password stored, we can't observe its value, so treat as equal
// on that field. If current is null/missing, the realm genuinely has no password
// stored and the PUT must push it — leave the field intact so the diff fires.
func realmDefinitionsMatch(desired, current json.RawMessage) bool {
	keys, err := realmDriftKeys(desired, current)
	return err == nil && len(keys) == 0
}

// realmDriftKeys names the top-level keys in which the desired realm differs
// from the current one, after the masking rules documented on
// realmDefinitionsMatch have been applied.
func realmDriftKeys(desired, current json.RawMessage) ([]string, error) {
	var desiredMap, currentMap map[string]interface{}
	if err := json.Unmarshal(desired, &desiredMap); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(current, &currentMap); err != nil {
		return nil, err
	}

	if cSmtp, ok := currentMap["smtpServer"].(map[string]interface{}); ok {
		if pw, ok := cSmtp["password"].(string); ok && pw == "**********" {
			delete(cSmtp, "password")
			if dSmtp, ok := desiredMap["smtpServer"].(map[string]interface{}); ok {
				delete(dSmtp, "password")
			}
		}
	}

	desiredJSON, err := json.Marshal(desiredMap)
	if err != nil {
		return nil, err
	}
	currentJSON, err := json.Marshal(currentMap)
	if err != nil {
		return nil, err
	}
	return definitionDriftKeys(desiredJSON, currentJSON)
}

// definitionHash returns a sha256 over the canonicalized (sorted-key) JSON
// definition. Controllers store the hash of the last successfully applied
// definition in status: the mask-aware comparators cannot see changes to
// secret values Keycloak masks on GET, so a hash mismatch is what forces the
// PUT when the desired secret changed (rotation via configSecretRef /
// smtpSecretRef or an inline edit).
func definitionHash(definition json.RawMessage) string {
	var m interface{}
	if err := json.Unmarshal(definition, &m); err == nil {
		if canonical, err := json.Marshal(m); err == nil {
			definition = canonical
		}
	}
	sum := sha256.Sum256(definition)
	return hex.EncodeToString(sum[:])
}

// componentDefinitionsMatch compares two ComponentRepresentations for drift-detection,
// stripping config values that Keycloak masks on GET so they don't cause false-positive
// drift.
//
// Keycloak returns secret component config values (e.g. an LDAP provider's
// bindCredential) as the literal mask "**********" — wrapped in a single-element
// list, since component config is map[string][]string. Which config fields are
// secret depends on the provider, so instead of hardcoding field names, ANY config
// key whose current value is the mask is stripped from both sides: Keycloak has
// *some* value stored, we can't observe it, so treat it as equal. If current has
// no value for the key, it is left intact so the initial PUT pushes the secret.
func componentDefinitionsMatch(desired, current json.RawMessage) bool {
	var desiredMap, currentMap map[string]interface{}
	if err := json.Unmarshal(desired, &desiredMap); err != nil {
		return false
	}
	if err := json.Unmarshal(current, &currentMap); err != nil {
		return false
	}

	if cCfg, ok := currentMap["config"].(map[string]interface{}); ok {
		dCfg, _ := desiredMap["config"].(map[string]interface{})
		for key, val := range cCfg {
			if !isMaskedConfigValue(val) {
				continue
			}
			delete(cCfg, key)
			if dCfg != nil {
				delete(dCfg, key)
			}
		}
	}

	desiredJSON, err := json.Marshal(desiredMap)
	if err != nil {
		return false
	}
	currentJSON, err := json.Marshal(currentMap)
	if err != nil {
		return false
	}
	return definitionsMatch(desiredJSON, currentJSON)
}

// isMaskedConfigValue reports whether a config value is Keycloak's secret mask,
// either as a bare string or as a single-element list.
func isMaskedConfigValue(val interface{}) bool {
	const mask = "**********"
	switch v := val.(type) {
	case string:
		return v == mask
	case []interface{}:
		return len(v) == 1 && v[0] == mask
	}
	return false
}

// organizationIgnoredKeys are the keys of an organization definition that
// Keycloak accepts on create and update and then discards, so they never come
// back on a read: the id is generated, and members, groups and identity
// providers are managed through their own endpoints. Sent or compared, they
// could only keep the organization permanently out of sync. The list is sorted.
var organizationIgnoredKeys = []string{"groups", "id", "identityProviders", "members"}

// stripIgnoredOrganizationKeys returns definition without the keys Keycloak
// ignores, and the sorted names of those it carried. A definition that cannot be
// parsed, or carries none of them, is returned unchanged.
func stripIgnoredOrganizationKeys(definition json.RawMessage) (json.RawMessage, []string) {
	var defMap map[string]json.RawMessage
	if err := json.Unmarshal(definition, &defMap); err != nil {
		return definition, nil
	}

	var ignored []string
	for _, key := range organizationIgnoredKeys {
		if _, ok := defMap[key]; ok {
			delete(defMap, key)
			ignored = append(ignored, key)
		}
	}
	if len(ignored) == 0 {
		return definition, nil
	}

	stripped, err := json.Marshal(defMap)
	if err != nil {
		return definition, nil
	}
	return stripped, ignored
}

// overlayOrganizationDefinition returns current with every key of desired set
// on top. Keycloak's organization PUT replaces description, redirectUrl and
// domains with what the request carries and sets enabled back to true, so
// sending only the declared keys would clear the ones the resource does not
// declare, such as a redirect URL set in the Admin Console. If either side
// cannot be parsed, desired is returned.
func overlayOrganizationDefinition(current, desired json.RawMessage) json.RawMessage {
	var currentMap, desiredMap map[string]json.RawMessage
	if err := json.Unmarshal(current, &currentMap); err != nil {
		return desired
	}
	if err := json.Unmarshal(desired, &desiredMap); err != nil {
		return desired
	}

	for _, key := range organizationIgnoredKeys {
		delete(currentMap, key)
	}
	for key, value := range desiredMap {
		currentMap[key] = value
	}

	merged, err := json.Marshal(currentMap)
	if err != nil {
		return desired
	}
	return merged
}

// organizationDefinitionsMatch reports whether desired matches current,
// ignoring domains[].verified which Keycloak sets on read.
func organizationDefinitionsMatch(desired, current json.RawMessage) bool {
	keys, err := organizationDriftKeys(desired, current)
	return err == nil && len(keys) == 0
}

// organizationDriftKeys names the top-level keys in which the desired
// organization differs from the current one, ignoring domains[].verified as
// organizationDefinitionsMatch does. A key declared empty is in sync with a
// current organization that does not have it: Keycloak stores an emptied
// redirectUrl, or an emptied domains list, as no value and leaves the key out
// of its answer, so without this the object would be written on every resync.
// An organization PUT replaces attributes as a whole and Keycloak adds none of
// its own, so an attribute the definition no longer lists, or an empty map
// while Keycloak still has attributes, counts as drift.
func organizationDriftKeys(desired, current json.RawMessage) ([]string, error) {
	var desiredMap, currentMap map[string]interface{}
	if err := json.Unmarshal(desired, &desiredMap); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(current, &currentMap); err != nil {
		return nil, err
	}

	stripDomainVerified := func(m map[string]interface{}) {
		domains, ok := m["domains"].([]interface{})
		if !ok {
			return
		}
		for _, d := range domains {
			if dm, ok := d.(map[string]interface{}); ok {
				delete(dm, "verified")
			}
		}
	}
	stripDomainVerified(desiredMap)
	stripDomainVerified(currentMap)

	for key, value := range desiredMap {
		if _, present := currentMap[key]; !present && isEmptyDefinitionValue(value) {
			delete(desiredMap, key)
		}
	}

	desiredJSON, err := json.Marshal(desiredMap)
	if err != nil {
		return nil, err
	}
	currentJSON, err := json.Marshal(currentMap)
	if err != nil {
		return nil, err
	}
	keys, err := definitionDriftKeys(desiredJSON, currentJSON)
	if err != nil {
		return nil, err
	}
	return withDroppedAttributes(keys, desiredJSON, currentJSON), nil
}

// isEmptyDefinitionValue reports whether a decoded JSON value is null, an empty
// string, an empty list or an empty object.
func isEmptyDefinitionValue(value interface{}) bool {
	switch v := value.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case []interface{}:
		return len(v) == 0
	case map[string]interface{}:
		return len(v) == 0
	}
	return false
}

// roleCompositesSpec mirrors the "composites" field of a Keycloak
// RoleRepresentation: realm roles by name and client roles keyed by clientId.
type roleCompositesSpec struct {
	Realm  []string            `json:"realm,omitempty"`
	Client map[string][]string `json:"client,omitempty"`
}

// extractRoleComposites returns the desired composite members and whether the
// definition opted into composite handling (via composite: true or a non-empty
// composites object).
func extractRoleComposites(definition json.RawMessage) (composites roleCompositesSpec, requested bool) {
	if len(definition) == 0 {
		return roleCompositesSpec{}, false
	}
	var raw struct {
		Composite  *bool               `json:"composite,omitempty"`
		Composites *roleCompositesSpec `json:"composites,omitempty"`
	}
	if err := json.Unmarshal(definition, &raw); err != nil {
		return roleCompositesSpec{}, false
	}
	if raw.Composites != nil {
		composites = *raw.Composites
	}
	hasMembers := len(composites.Realm) > 0 || len(composites.Client) > 0
	requested = hasMembers || (raw.Composite != nil && *raw.Composite)
	return composites, requested
}

// removeFieldFromDefinition removes a field from a JSON definition.
// If the field doesn't exist or the JSON is invalid, the original is returned unchanged.
func removeFieldFromDefinition(definition json.RawMessage, field string) json.RawMessage {
	var defMap map[string]interface{}
	if err := json.Unmarshal(definition, &defMap); err != nil {
		return definition
	}

	if _, ok := defMap[field]; !ok {
		return definition
	}

	delete(defMap, field)

	result, err := json.Marshal(defMap)
	if err != nil {
		return definition
	}
	return result
}

// setFieldInDefinition sets a field value in a JSON definition
func setFieldInDefinition(definition json.RawMessage, field string, value interface{}) json.RawMessage {
	// Parse the definition as a map
	var defMap map[string]interface{}
	if err := json.Unmarshal(definition, &defMap); err != nil {
		defMap = make(map[string]interface{})
	}

	// Set the field
	defMap[field] = value

	// Marshal back to JSON
	result, err := json.Marshal(defMap)
	if err != nil {
		return definition
	}

	return result
}

var realmFlowBindingFields = []string{
	"browserFlow",
	"registrationFlow",
	"directGrantFlow",
	"resetCredentialsFlow",
	"clientAuthenticationFlow",
	"dockerAuthenticationFlow",
	"firstBrokerLoginFlow",
}

// stripRealmFlowBindingsForCreate removes top-level realm flow bindings from an
// initial realm import. Custom flows managed by KeycloakAuthenticationFlow do
// not exist at realm creation time, so the bindings are applied on a later
// update once the realm is available.
func stripRealmFlowBindingsForCreate(definition json.RawMessage) (json.RawMessage, bool) {
	var defMap map[string]interface{}
	if err := json.Unmarshal(definition, &defMap); err != nil {
		return definition, false
	}

	changed := false
	for _, field := range realmFlowBindingFields {
		if _, ok := defMap[field]; ok {
			delete(defMap, field)
			changed = true
		}
	}
	if !changed {
		return definition, false
	}

	result, err := json.Marshal(defMap)
	if err != nil {
		return definition, false
	}
	return result, true
}

// Keycloak's PUT /admin/realms/{realm} applies most fields only when present,
// but rebuilds the OAuth2 device, CIBA and PAR configs unconditionally
// (DefaultExportImportManager.updateRealm), resetting them to defaults when
// the representation omits them. CIBA/PAR live in `attributes`, and a present
// `attributes` map replaces the realm's attributes wholesale, so the whole
// current map is carried over when the definition has none.
//
// browserSecurityHeaders is backed by `_browser_header.*` attributes that GET
// strips from `attributes`; Keycloak < 26.2 removes them when `attributes` is
// sent without them, so the headers are carried over as well.
var realmFieldsResetOnUpdate = []string{
	"oauth2DeviceCodeLifespan",
	"oauth2DevicePollingInterval",
	"attributes",
	"browserSecurityHeaders",
}

// idFromRaw extracts the id field of a raw Keycloak representation.
func idFromRaw(raw json.RawMessage) *string {
	var rep struct {
		ID *string `json:"id"`
	}
	if err := json.Unmarshal(raw, &rep); err != nil {
		return nil
	}
	return rep.ID
}

// preserveRealmFieldsResetOnUpdate copies realmFieldsResetOnUpdate from the
// current realm representation into definition where definition does not set
// them. Unparseable input returns definition unchanged.
func preserveRealmFieldsResetOnUpdate(definition, current json.RawMessage) json.RawMessage {
	var defMap, curMap map[string]interface{}
	if err := json.Unmarshal(definition, &defMap); err != nil {
		return definition
	}
	if err := json.Unmarshal(current, &curMap); err != nil {
		return definition
	}

	changed := false
	for _, field := range realmFieldsResetOnUpdate {
		if _, ok := defMap[field]; ok {
			continue
		}
		val, ok := curMap[field]
		if !ok || val == nil {
			continue
		}
		defMap[field] = val
		changed = true
	}
	if !changed {
		return definition
	}

	result, err := json.Marshal(defMap)
	if err != nil {
		return definition
	}
	return result
}

// flowAliasToKey maps alias-based keys in authenticationFlowBindingOverrides
// to their corresponding Keycloak API keys.
var flowAliasToKey = map[string]string{
	"browserFlowAlias":     "browser",
	"directGrantFlowAlias": "direct_grant",
}

// flowLookupFunc resolves a flow alias to its UUID.
type flowLookupFunc func(ctx context.Context, realmName, alias string) (string, error)

// resolveFlowBindingAliases inspects the definition JSON for
// authenticationFlowBindingOverrides entries that use alias-based keys
// (e.g. browserFlowAlias, directGrantFlowAlias) and resolves them to
// the corresponding Keycloak flow UUIDs via the Admin API.
// UUID-based keys are left untouched. If both an alias key and the
// corresponding UUID key are present, the alias takes precedence.
func resolveFlowBindingAliases(ctx context.Context, kc *keycloak.Client, realmName string, definition json.RawMessage) (json.RawMessage, error) {
	return resolveFlowBindingAliasesWithLookup(ctx, realmName, definition, func(ctx context.Context, realm, alias string) (string, error) {
		flow, err := kc.GetAuthenticationFlowByAlias(ctx, realm, alias)
		if err != nil {
			return "", err
		}
		if flow.ID == nil {
			return "", fmt.Errorf("authentication flow %q has no ID", alias)
		}
		return *flow.ID, nil
	})
}

// resolveFlowBindingAliasesWithLookup is the testable core of alias resolution.
func resolveFlowBindingAliasesWithLookup(ctx context.Context, realmName string, definition json.RawMessage, lookup flowLookupFunc) (json.RawMessage, error) {
	var defMap map[string]interface{}
	if err := json.Unmarshal(definition, &defMap); err != nil {
		return definition, nil
	}

	overridesRaw, ok := defMap["authenticationFlowBindingOverrides"]
	if !ok {
		return definition, nil
	}

	overrides, ok := overridesRaw.(map[string]interface{})
	if !ok {
		return definition, nil
	}

	changed := false
	for aliasKey, targetKey := range flowAliasToKey {
		aliasVal, exists := overrides[aliasKey]
		if !exists {
			continue
		}

		alias, ok := aliasVal.(string)
		if !ok || alias == "" {
			return nil, fmt.Errorf("authenticationFlowBindingOverrides.%s must be a non-empty string", aliasKey)
		}

		flowID, err := lookup(ctx, realmName, alias)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve %s %q: %w", aliasKey, alias, err)
		}

		overrides[targetKey] = flowID
		delete(overrides, aliasKey)
		changed = true
	}

	if !changed {
		return definition, nil
	}

	defMap["authenticationFlowBindingOverrides"] = overrides
	result, err := json.Marshal(defMap)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal definition after flow alias resolution: %w", err)
	}
	return result, nil
}
