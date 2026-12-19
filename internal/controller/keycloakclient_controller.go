package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	keycloakv1beta1 "github.com/Hostzero-GmbH/keycloak-operator/api/v1beta1"
	"github.com/Hostzero-GmbH/keycloak-operator/internal/keycloak"
	"github.com/Hostzero-GmbH/keycloak-operator/internal/telemetry"
)

// KeycloakClientReconciler reconciles a KeycloakClient object
type KeycloakClientReconciler struct {
	client.Client
	Scheme        *runtime.Scheme
	ClientManager *keycloak.ClientManager
}

// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakclients,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakclients/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakclients/finalizers,verbs=update
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakrealms,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch;delete

// Reconcile handles KeycloakClient reconciliation
func (r *KeycloakClientReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	startTime := time.Now()
	controllerName := "KeycloakClient"

	// Fetch the KeycloakClient
	kcClient := &keycloakv1beta1.KeycloakClient{}
	if err := r.Get(ctx, req.NamespacedName, kcClient); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		log.Error(err, "unable to fetch KeycloakClient")
		RecordReconcile(controllerName, false, time.Since(startTime).Seconds())
		RecordError(controllerName, "fetch_error")
		return ctrl.Result{}, err
	}

	// Defer metrics recording
	defer func() {
		RecordReconcile(controllerName, kcClient.Status.Ready, time.Since(startTime).Seconds())
	}()

	// Handle deletion
	if !kcClient.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(kcClient, FinalizerName) {
			// Delete client from Keycloak unless preserve annotation is set
			if ShouldPreserveResource(kcClient) {
				log.Info("preserving client in Keycloak due to annotation", "annotation", PreserveResourceAnnotation)
			} else if err := r.deleteClient(ctx, kcClient); !cleanupDone(ctx, controllerName, err) {
				return r.updateStatus(ctx, kcClient, false, DeleteFailedReason, fmt.Sprintf("Failed to delete client: %v", err), kcClient.Status.ClientUUID, kcClient.Status.Instance, kcClient.Status.Realm)
			}

			// Remove finalizer
			controllerutil.RemoveFinalizer(kcClient, FinalizerName)
			if err := r.Update(ctx, kcClient); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	// Add finalizer if not present
	if !controllerutil.ContainsFinalizer(kcClient, FinalizerName) {
		controllerutil.AddFinalizer(kcClient, FinalizerName)
		if err := r.Update(ctx, kcClient); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// Get Keycloak client and realm info
	kc, realmName, instanceRef, realmRef, err := r.getKeycloakClientAndRealm(ctx, kcClient)
	if err != nil {
		RecordError(controllerName, "realm_not_ready")
		return r.updateStatus(ctx, kcClient, false, "RealmNotReady", err.Error(), "", instanceRef, realmRef)
	}

	// Parse client definition to extract clientId
	var clientDef struct {
		ID       string `json:"id,omitempty"`
		ClientID string `json:"clientId,omitempty"`
	}
	if kcClient.Spec.Definition != nil {
		if err := json.Unmarshal(kcClient.Spec.Definition.Raw, &clientDef); err != nil {
			RecordError(controllerName, "invalid_definition")
			return r.updateStatus(ctx, kcClient, false, "InvalidDefinition", fmt.Sprintf("Failed to parse client definition: %v", err), "", instanceRef, realmRef)
		}
	}

	// Protocol mappers have their own CRD. Keycloak does honour them on the client
	// PUT, but allowing both homes would let a KeycloakProtocolMapper and this
	// definition key fight over the same mapper.
	if kcClient.Spec.Definition != nil {
		if err := rejectDefinitionKey(kcClient.Spec.Definition.Raw, "protocolMappers", "KeycloakProtocolMapper"); err != nil {
			RecordError(controllerName, "unsupported_definition_field")
			return r.updateStatus(ctx, kcClient, false, UnsupportedDefinitionFieldReason, err.Error(), "", instanceRef, realmRef)
		}
	}

	// Resolve the clientId from spec.clientId.
	resolvedClientID, err := resolveIdentifier("clientId", kcClient.Spec.ClientId, clientDef.ClientID)
	if err != nil {
		RecordError(controllerName, "invalid_identifier")
		return r.updateStatus(ctx, kcClient, false, InvalidIdentifierReason, err.Error(), "", instanceRef, realmRef)
	}
	clientDef.ClientID = resolvedClientID
	if err := persistResolvedIdentifier(ctx, r.Client, kcClient, &kcClient.Status.ClientID, resolvedClientID); err != nil {
		return ctrl.Result{}, err
	}

	// Prepare definition JSON with clientId set
	var definition []byte
	if kcClient.Spec.Definition != nil {
		definition = kcClient.Spec.Definition.Raw
	}
	if definition == nil {
		definition = []byte("{}")
	}
	definition = setFieldInDefinition(definition, "clientId", clientDef.ClientID)

	// Handle client secret - check if we should use a pre-existing secret
	var preExistingSecret string
	var secretNeedsCreation bool
	if kcClient.Spec.ClientSecretRef != nil {
		secret, needsCreation, err := r.ensureClientSecret(ctx, kcClient)
		if err != nil {
			RecordError(controllerName, "secret_error")
			return r.updateStatus(ctx, kcClient, false, "SecretError", err.Error(), "", instanceRef, realmRef)
		}
		preExistingSecret = secret
		secretNeedsCreation = needsCreation

		// If we have a pre-existing secret value, inject it into the definition
		if preExistingSecret != "" {
			definition = setFieldInDefinition(definition, "secret", preExistingSecret)
		}
	}

	// Resolve the client scope assignments from the typed spec fields, falling
	// back to the deprecated definition keys. Keycloak's client REST API
	// ignores these keys, so they are removed from the definition before it is
	// sent; the dedicated scope-assignment endpoints are called after
	// create/update.
	desiredDefaultScopes, hasDefaultScopes, err := resolveClientScopes(ctx, kcClient, kcClient.Spec.DefaultClientScopes, definition, "defaultClientScopes")
	if err != nil {
		RecordError(controllerName, "invalid_definition")
		return r.updateStatus(ctx, kcClient, false, ConflictingClientScopesReason, err.Error(), "", instanceRef, realmRef)
	}
	desiredOptionalScopes, hasOptionalScopes, err := resolveClientScopes(ctx, kcClient, kcClient.Spec.OptionalClientScopes, definition, "optionalClientScopes")
	if err != nil {
		RecordError(controllerName, "invalid_definition")
		return r.updateStatus(ctx, kcClient, false, ConflictingClientScopesReason, err.Error(), "", instanceRef, realmRef)
	}
	definition = removeFieldFromDefinition(definition, "defaultClientScopes")
	definition = removeFieldFromDefinition(definition, "optionalClientScopes")

	// Resolve authentication flow binding aliases to UUIDs
	definition, err = resolveFlowBindingAliases(ctx, kc, realmName, definition)
	if err != nil {
		RecordError(controllerName, "flow_alias_error")
		return r.updateStatus(ctx, kcClient, false, "FlowAliasResolutionFailed", fmt.Sprintf("Failed to resolve flow alias: %v", err), "", instanceRef, realmRef)
	}

	// Check if client exists. Only an empty listing says it does not; a failed
	// listing leaves that open, and the client is not created on a guess.
	existingClient, err := kc.GetClientByClientID(ctx, realmName, clientDef.ClientID)
	if err != nil && !keycloak.IsNotFound(err) {
		RecordError(controllerName, "lookup_error")
		return r.updateStatus(ctx, kcClient, false, LookupFailedReason, fmt.Sprintf("Failed to look up client: %v", err), "", instanceRef, realmRef)
	}

	var clientUUID string
	if err != nil {
		// Client doesn't exist, create it
		log.Info("creating client", "clientId", clientDef.ClientID, "realm", realmName)
		clientUUID, err = kc.CreateClient(ctx, realmName, definition)
		if err != nil {
			RecordError(controllerName, "keycloak_api_error")
			return r.updateStatus(ctx, kcClient, false, "CreateFailed", fmt.Sprintf("Failed to create client: %v", err), "", instanceRef, realmRef)
		}
		log.Info("client created successfully", "clientId", clientDef.ClientID, "uuid", clientUUID)
	} else {
		// Client exists — check if update is needed
		clientUUID = *existingClient.ID
		definition = mergeIDIntoDefinition(definition, existingClient.ID)

		// Fetch current state from Keycloak for drift detection
		currentRaw, fetchErr := kc.GetClientRaw(ctx, realmName, clientUUID)

		needsUpdate := true
		if fetchErr != nil {
			log.Error(fetchErr, "failed to fetch current client state, falling through to update")
		} else if currentRaw != nil {
			needsUpdate = !definitionsMatch(definition, currentRaw)
		}

		if needsUpdate {
			driftKeys, _ := definitionDriftKeys(definition, currentRaw)
			log.Info("updating client", withDriftKeys(driftKeys, "clientId", clientDef.ClientID, "realm", realmName)...)
			if err := kc.UpdateClient(ctx, realmName, clientUUID, definition); err != nil {
				RecordError(controllerName, "keycloak_api_error")
				return r.updateStatus(ctx, kcClient, false, "UpdateFailed", fmt.Sprintf("Failed to update client: %v", err), clientUUID, instanceRef, realmRef)
			}
			log.Info("client updated successfully", "clientId", clientDef.ClientID)
		} else {
			log.V(1).Info("client already in sync, skipping update", "clientId", clientDef.ClientID)
		}
	}

	// Sync default/optional client scope assignments
	if err := r.syncClientScopes(ctx, kc, realmName, clientUUID,
		desiredDefaultScopes, hasDefaultScopes,
		desiredOptionalScopes, hasOptionalScopes); err != nil {
		RecordError(controllerName, "scope_sync_error")
		return r.updateStatus(ctx, kcClient, false, "ScopeSyncFailed", fmt.Sprintf("Failed to sync client scopes: %v", err), clientUUID, instanceRef, realmRef)
	}

	// Handle client secret sync - only if secretNeedsCreation (no pre-existing secret)
	if kcClient.Spec.ClientSecretRef != nil && secretNeedsCreation {
		if err := r.syncClientSecret(ctx, kcClient, kc, realmName, clientUUID); err != nil {
			log.Error(err, "failed to sync client secret")
			RecordError(controllerName, "secret_sync_error")
			return r.updateStatus(ctx, kcClient, false, "SecretSyncFailed", err.Error(), clientUUID, instanceRef, realmRef)
		}
	}

	// Update status
	kcClient.Status.ResourcePath = fmt.Sprintf("/admin/realms/%s/clients/%s", realmName, clientUUID)
	return r.updateStatus(ctx, kcClient, true, "Ready", "Client synchronized", clientUUID, instanceRef, realmRef)
}

func (r *KeycloakClientReconciler) getKeycloakClientAndRealm(ctx context.Context, kcClient *keycloakv1beta1.KeycloakClient) (*keycloak.Client, string, *keycloakv1beta1.InstanceRef, *keycloakv1beta1.RealmRef, error) {
	instanceRef := &keycloakv1beta1.InstanceRef{}
	realmRef := &keycloakv1beta1.RealmRef{}

	if kcClient.Spec.ClusterRealmRef != nil {
		realmRef.ClusterRealmRef = kcClient.Spec.ClusterRealmRef.Name
	} else if kcClient.Spec.RealmRef != nil {
		realmRef.RealmRef = fmt.Sprintf("%s/%s", kcClient.Namespace, kcClient.Spec.RealmRef.Name)
	}

	res, err := ResolveRealm(ctx, r.Client, r.ClientManager, kcClient.Namespace, kcClient.Spec.RealmRef, kcClient.Spec.ClusterRealmRef)
	if err != nil {
		return nil, "", instanceRef, realmRef, err
	}

	// Surface the resolved references in status.
	return res.Client, res.RealmName, res.StatusInstance(), res.StatusRealm(), nil
}

// ensureClientSecret reads or creates the client secret.
// Returns: (secretValue, needsCreation, error)
// - If secret exists with the key: returns (value, false, nil)
// - If secret exists but key is missing and the client is public: returns ("", false, nil)
// - If secret exists but key is missing on a non-public client: returns ("", false, error)
// - If secret doesn't exist and create=true: returns ("", true, nil) - will be created after Keycloak generates
// - If secret doesn't exist and create=false: returns ("", false, error)
func (r *KeycloakClientReconciler) ensureClientSecret(ctx context.Context, kcClient *keycloakv1beta1.KeycloakClient) (string, bool, error) {
	ref := kcClient.Spec.ClientSecretRef
	secretName := ref.Name
	secretKey := "client-secret"
	if ref.ClientSecretKey != nil && *ref.ClientSecretKey != "" {
		secretKey = *ref.ClientSecretKey
	}

	// Try to read existing secret
	secret := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{
		Name:      secretName,
		Namespace: kcClient.Namespace,
	}, secret)

	if err == nil {
		// Secret exists - read the value
		value, ok := secret.Data[secretKey]
		if !ok {
			// Public clients legitimately have no client-secret key; the Secret
			// is only used as a holder for the client-id. Treat the missing key
			// as "no pre-existing secret to inject" rather than an error.
			if isPublicClient(kcClient) {
				return "", false, nil
			}
			return "", false, fmt.Errorf("key %q not found in secret %q", secretKey, secretName)
		}
		return string(value), false, nil
	}

	if !errors.IsNotFound(err) {
		return "", false, fmt.Errorf("failed to get secret %q: %w", secretName, err)
	}

	// Secret doesn't exist
	create := ref.Create == nil || *ref.Create // default true
	if !create {
		return "", false, fmt.Errorf("secret %q not found and create=false", secretName)
	}

	// Will be created after Keycloak generates the secret
	return "", true, nil
}

// isPublicClient reports whether the KeycloakClient spec marks the client as
// public. A public client has no OAuth client_secret, so the K8s Secret will
// only carry the client-id key.
func isPublicClient(kcClient *keycloakv1beta1.KeycloakClient) bool {
	if kcClient.Spec.Definition == nil || len(kcClient.Spec.Definition.Raw) == 0 {
		return false
	}
	var parsed struct {
		PublicClient *bool `json:"publicClient"`
	}
	if err := json.Unmarshal(kcClient.Spec.Definition.Raw, &parsed); err != nil {
		return false
	}
	return parsed.PublicClient != nil && *parsed.PublicClient
}

func (r *KeycloakClientReconciler) syncClientSecret(ctx context.Context, kcClient *keycloakv1beta1.KeycloakClient, kc *keycloak.Client, realmName, clientUUID string) error {
	// Get client secret from Keycloak. For public clients this returns an empty
	// string — we still want to materialise a Secret so consumers can pick up
	// the client-id via envFrom/secretKeyRef, matching the legacy operator's
	// behaviour.
	secretValue, err := kc.GetClientSecret(ctx, realmName, clientUUID)
	if err != nil {
		return fmt.Errorf("failed to get client secret: %w", err)
	}

	// Use the clientId from spec.clientId.
	clientId := identifierValue(kcClient.Spec.ClientId)

	// Determine secret keys
	clientIdKey := "client-id"
	clientSecretKey := "client-secret"
	if kcClient.Spec.ClientSecretRef.ClientIdKey != nil {
		clientIdKey = *kcClient.Spec.ClientSecretRef.ClientIdKey
	}
	if kcClient.Spec.ClientSecretRef.ClientSecretKey != nil {
		clientSecretKey = *kcClient.Spec.ClientSecretRef.ClientSecretKey
	}

	// Create or update the secret
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      kcClient.Spec.ClientSecretRef.Name,
			Namespace: kcClient.Namespace,
		},
	}

	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, secret, func() error {
		// Reset data to ensure only the specified keys exist
		secret.Data = make(map[string][]byte)
		secret.Data[clientIdKey] = []byte(clientId)
		// Only emit the client-secret key when Keycloak returned one (i.e. confidential client).
		if secretValue != "" {
			secret.Data[clientSecretKey] = []byte(secretValue)
		}
		secret.Type = corev1.SecretTypeOpaque
		return controllerutil.SetControllerReference(kcClient, secret, r.Scheme)
	})

	return err
}

// syncClientScopes reconciles the default and optional client scope assignments
// for a Keycloak client. It only acts when the corresponding field was explicitly
// present in the definition JSON (even an empty array means "remove all").
// If the field was absent, the operator leaves Keycloak's assignments untouched.
func (r *KeycloakClientReconciler) syncClientScopes(
	ctx context.Context, kc *keycloak.Client, realmName, clientUUID string,
	desiredDefault []string, hasDefault bool,
	desiredOptional []string, hasOptional bool,
) error {
	log := log.FromContext(ctx)

	if !hasDefault && !hasOptional {
		return nil
	}

	allScopes, err := kc.GetClientScopes(ctx, realmName)
	if err != nil {
		return fmt.Errorf("failed to list realm client scopes: %w", err)
	}
	scopeNameToID := make(map[string]string, len(allScopes))
	for _, s := range allScopes {
		if s.Name != nil && s.ID != nil {
			scopeNameToID[*s.Name] = *s.ID
		}
	}

	if hasDefault {
		if err := r.reconcileScopeAssignments(ctx, log, kc, realmName, clientUUID, "default", desiredDefault, scopeNameToID,
			kc.GetClientDefaultScopes, kc.AddClientDefaultScope, kc.RemoveClientDefaultScope); err != nil {
			return fmt.Errorf("failed to sync default client scopes: %w", err)
		}
	}

	if hasOptional {
		if err := r.reconcileScopeAssignments(ctx, log, kc, realmName, clientUUID, "optional", desiredOptional, scopeNameToID,
			kc.GetClientOptionalScopes, kc.AddClientOptionalScope, kc.RemoveClientOptionalScope); err != nil {
			return fmt.Errorf("failed to sync optional client scopes: %w", err)
		}
	}

	return nil
}

func (r *KeycloakClientReconciler) reconcileScopeAssignments(
	ctx context.Context,
	log logr.Logger,
	kc *keycloak.Client,
	realmName, clientUUID, scopeType string,
	desiredNames []string,
	scopeNameToID map[string]string,
	getCurrent func(ctx context.Context, realm, clientUUID string) ([]keycloak.ClientScopeRepresentation, error),
	addScope func(ctx context.Context, realm, clientUUID, scopeID string) error,
	removeScope func(ctx context.Context, realm, clientUUID, scopeID string) error,
) error {
	current, err := getCurrent(ctx, realmName, clientUUID)
	if err != nil {
		return fmt.Errorf("failed to get current %s scopes: %w", scopeType, err)
	}

	currentByName := make(map[string]string, len(current))
	for _, s := range current {
		if s.Name != nil && s.ID != nil {
			currentByName[*s.Name] = *s.ID
		}
	}

	desiredSet := make(map[string]struct{}, len(desiredNames))
	for _, name := range desiredNames {
		desiredSet[name] = struct{}{}
	}

	// Remove scopes not in the desired list
	for name, id := range currentByName {
		if _, wanted := desiredSet[name]; !wanted {
			log.Info("removing "+scopeType+" client scope", "scope", name, "clientUUID", clientUUID)
			if err := removeScope(ctx, realmName, clientUUID, id); err != nil {
				return fmt.Errorf("failed to remove %s scope %q: %w", scopeType, name, err)
			}
		}
	}

	// Add scopes that are desired but not yet assigned
	for _, name := range desiredNames {
		if _, exists := currentByName[name]; exists {
			continue
		}
		id, ok := scopeNameToID[name]
		if !ok {
			return fmt.Errorf("%s scope %q does not exist in realm %q", scopeType, name, realmName)
		}
		log.Info("adding "+scopeType+" client scope", "scope", name, "clientUUID", clientUUID)
		if err := addScope(ctx, realmName, clientUUID, id); err != nil {
			return fmt.Errorf("failed to add %s scope %q: %w", scopeType, name, err)
		}
	}

	return nil
}

// ConflictingClientScopesReason is the status/condition reason used when a
// client scope list is set both in its spec field and, with different scopes,
// in the deprecated definition key.
const ConflictingClientScopesReason = "ConflictingClientScopes"

// resolveClientScopes returns the desired scope names for one of the two
// assignment lists and whether the list is managed at all. field is both the
// spec field name and the deprecated key inside spec.definition.
//
// The spec field is used when set. Without it the definition key is used, as
// before the spec fields existed, and a deprecation warning is logged. With
// both set, the definition key is tolerated only when it names the same scopes
// (order ignored), so a manifest migrates by adding the spec field alone.
func resolveClientScopes(ctx context.Context, kcClient *keycloakv1beta1.KeycloakClient, typed *[]string, definition []byte, field string) ([]string, bool, error) {
	fromDefinition, inDefinition := extractStringSliceFromDefinition(definition, field)
	if typed == nil {
		if inDefinition {
			warnDeprecatedField(ctx, kcClient, "spec.definition."+field, "spec."+field)
		}
		return fromDefinition, inDefinition, nil
	}
	if inDefinition && !sameStringSet(*typed, fromDefinition) {
		return nil, false, fmt.Errorf("spec.%s %q conflicts with %s %q in spec.definition; remove the key from the definition", field, *typed, field, fromDefinition)
	}
	return *typed, true, nil
}

// sameStringSet reports whether a and b hold the same strings, ignoring order
// and duplicates.
func sameStringSet(a, b []string) bool {
	set := make(map[string]bool, len(a))
	for _, s := range a {
		set[s] = true
	}
	seen := make(map[string]bool, len(b))
	for _, s := range b {
		if !set[s] {
			return false
		}
		seen[s] = true
	}
	return len(seen) == len(set)
}

// extractStringSliceFromDefinition extracts a string slice field from the
// definition JSON. It returns the slice and a boolean indicating whether the
// field was present in the JSON (an explicit null or missing key → false).
func extractStringSliceFromDefinition(definition []byte, field string) ([]string, bool) {
	var defMap map[string]json.RawMessage
	if err := json.Unmarshal(definition, &defMap); err != nil {
		return nil, false
	}

	raw, exists := defMap[field]
	if !exists {
		return nil, false
	}

	// Explicit null in JSON
	if string(raw) == "null" {
		return nil, false
	}

	var values []string
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, false
	}
	return values, true
}

func (r *KeycloakClientReconciler) deleteClient(ctx context.Context, kcClient *keycloakv1beta1.KeycloakClient) error {
	kc, realmName, _, _, err := r.getKeycloakClientAndRealm(ctx, kcClient)
	if err != nil {
		return err
	}

	// Use the clientId from spec.clientId. Empty means never synchronized
	// (unmigrated object); an empty search term would match arbitrary clients.
	clientId := identifierValue(kcClient.Spec.ClientId)
	if clientId == "" {
		return nil
	}

	// Find client by clientId
	existingClient, err := kc.GetClientByClientID(ctx, realmName, clientId)
	if err != nil {
		return err
	}

	return kc.DeleteClient(ctx, realmName, *existingClient.ID)
}

func (r *KeycloakClientReconciler) updateStatus(ctx context.Context, kcClient *keycloakv1beta1.KeycloakClient, ready bool, status, message, clientUUID string, instanceRef *keycloakv1beta1.InstanceRef, realmRef *keycloakv1beta1.RealmRef) (ctrl.Result, error) {
	kcClient.Status.Ready = ready
	kcClient.Status.Status = status
	kcClient.Status.Message = message
	kcClient.Status.ClientUUID = clientUUID
	kcClient.Status.Instance = instanceRef
	kcClient.Status.Realm = realmRef

	// Track observed generation to detect spec changes
	if ready {
		kcClient.Status.ObservedGeneration = kcClient.Generation
	}

	kcClient.Status.Conditions = setReadyCondition(kcClient.Status.Conditions, ready, status, message)

	return writeStatusIfChanged(ctx, r.Client, kcClient, ready)
}

// definitionsMatch compares desired definition against the current state in Keycloak.
// Only fields present in the desired definition are compared — extra fields returned
// by Keycloak (like access, authenticationFlowBindingOverrides, etc.) are ignored.
// Array fields (e.g. defaultClientScopes, redirectUris) are compared as unordered sets
// because Keycloak may return them in arbitrary order.
func definitionsMatch(desired, current json.RawMessage) bool {
	keys, err := definitionDriftKeys(desired, current)
	return err == nil && len(keys) == 0
}

// definitionDriftKeys returns the sorted top-level keys of desired whose value
// differs from current, compared as definitionsMatch compares them; a key
// missing from current counts as drift. Only key names are returned, never
// values, because definitions can carry secrets.
func definitionDriftKeys(desired, current json.RawMessage) ([]string, error) {
	var desiredMap, currentMap map[string]interface{}
	if err := json.Unmarshal(desired, &desiredMap); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(current, &currentMap); err != nil {
		return nil, err
	}

	var keys []string
	for key, desiredVal := range desiredMap {
		// defaultClientScopes and optionalClientScopes are reconciled via dedicated
		// scope-assignment endpoints (see syncClientScopes); the client representation
		// PUT/GET round-trip doesn't faithfully preserve them, so skip in the diff.
		if key == "defaultClientScopes" || key == "optionalClientScopes" {
			continue
		}
		currentVal, exists := currentMap[key]
		if !exists || !valuesMatch(desiredVal, currentVal) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys, nil
}

// valuesMatch compares two values, treating JSON arrays as unordered sets of strings
// when all elements are strings. This prevents false diffs caused by Keycloak returning
// array fields like defaultClientScopes in non-deterministic order.
func valuesMatch(desired, current interface{}) bool {
	desiredArr, dIsArr := toStringSlice(desired)
	currentArr, cIsArr := toStringSlice(current)
	if dIsArr && cIsArr {
		if len(desiredArr) != len(currentArr) {
			return false
		}
		sort.Strings(desiredArr)
		sort.Strings(currentArr)
		for i := range desiredArr {
			if desiredArr[i] != currentArr[i] {
				return false
			}
		}
		return true
	}

	// Maps: subset comparison (e.g. attributes — CR defines a subset, KC adds defaults)
	desiredMap, dIsMap := desired.(map[string]interface{})
	currentMap, cIsMap := current.(map[string]interface{})
	if dIsMap && cIsMap {
		for k, dv := range desiredMap {
			cv, exists := currentMap[k]
			if !exists {
				return false
			}
			if !valuesMatch(dv, cv) {
				return false
			}
		}
		return true
	}

	// Arrays of objects (e.g. authorizationSettings.resources): match by "name"
	// field, require same length so that extra objects in Keycloak that the CR no
	// longer declares are detected as drift and removed by the PUT. Within each
	// matched object, fields are still subset-compared because Keycloak adds fields
	// the CR omits (id, ...). Exact comparison would instead report perpetual drift
	// and re-PUT on every reconcile.
	desiredObjArr, dIsObjArr := toObjectSlice(desired)
	currentObjArr, cIsObjArr := toObjectSlice(current)
	if dIsObjArr && cIsObjArr {
		if len(desiredObjArr) != len(currentObjArr) {
			return false
		}
		for _, dObj := range desiredObjArr {
			dName, _ := dObj["name"].(string)
			found := false
			for _, cObj := range currentObjArr {
				cName, _ := cObj["name"].(string)
				if dName != "" && dName == cName {
					// Subset compare: all desired fields must match
					match := true
					for k, dv := range dObj {
						cv, exists := cObj[k]
						if !exists {
							match = false
							break
						}
						if !valuesMatch(dv, cv) {
							match = false
							break
						}
					}
					if match {
						found = true
					}
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	}

	dj, err1 := json.Marshal(desired)
	cj, err2 := json.Marshal(current)
	if err1 != nil || err2 != nil {
		return false
	}
	return string(dj) == string(cj)
}

// toStringSlice checks if a value is a JSON array of strings and returns it as []string.
func toStringSlice(v interface{}) ([]string, bool) {
	arr, ok := v.([]interface{})
	if !ok {
		return nil, false
	}
	result := make([]string, 0, len(arr))
	for _, item := range arr {
		s, ok := item.(string)
		if !ok {
			return nil, false
		}
		result = append(result, s)
	}
	return result, true
}

// toObjectSlice checks if a value is a JSON array of objects and returns it as []map[string]interface{}.
func toObjectSlice(v interface{}) ([]map[string]interface{}, bool) {
	arr, ok := v.([]interface{})
	if !ok || len(arr) == 0 {
		return nil, false
	}
	result := make([]map[string]interface{}, 0, len(arr))
	for _, item := range arr {
		obj, ok := item.(map[string]interface{})
		if !ok {
			return nil, false
		}
		result = append(result, obj)
	}
	return result, true
}

// SetupWithManager sets up the controller with the Manager
func (r *KeycloakClientReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).
		For(&keycloakv1beta1.KeycloakClient{}).
		Owns(&corev1.Secret{})
	return watchRealms(b, r.Client,
		func() client.ObjectList { return &keycloakv1beta1.KeycloakClientList{} },
		func(o client.Object) (*keycloakv1beta1.ResourceRef, *keycloakv1beta1.ClusterResourceRef) {
			c := o.(*keycloakv1beta1.KeycloakClient)
			return c.Spec.RealmRef, c.Spec.ClusterRealmRef
		},
	).Complete(telemetry.WrapReconciler("KeycloakClient", r))
}
