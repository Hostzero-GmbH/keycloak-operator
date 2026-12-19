package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	keycloakv1beta1 "github.com/Hostzero-GmbH/keycloak-operator/api/v1beta1"
	"github.com/Hostzero-GmbH/keycloak-operator/internal/keycloak"
	"github.com/Hostzero-GmbH/keycloak-operator/internal/telemetry"
)

const (
	// Keycloak stores per-realm user profile configuration as a ComponentModel
	// using this provider type/provider ID pair. Components created through the
	// dedicated /users/profile Admin API may be unnamed, so name-based adoption
	// alone is not reliable for this provider.
	userProfileProviderType          = "org.keycloak.userprofile.UserProfileProvider"
	declarativeUserProfileProviderID = "declarative-user-profile"
)

type componentIdentity struct {
	Name         string
	ProviderID   string
	ProviderType string
	ParentID     string
}

// KeycloakComponentReconciler reconciles a KeycloakComponent object
type KeycloakComponentReconciler struct {
	client.Client
	Scheme        *runtime.Scheme
	ClientManager *keycloak.ClientManager
}

// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakcomponents,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakcomponents/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakcomponents/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch

// Reconcile handles KeycloakComponent reconciliation
func (r *KeycloakComponentReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	startTime := time.Now()
	controllerName := "KeycloakComponent"

	// Fetch the KeycloakComponent
	component := &keycloakv1beta1.KeycloakComponent{}
	if err := r.Get(ctx, req.NamespacedName, component); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		log.Error(err, "unable to fetch KeycloakComponent")
		RecordReconcile(controllerName, false, time.Since(startTime).Seconds())
		RecordError(controllerName, "fetch_error")
		return ctrl.Result{}, err
	}

	// Defer metrics recording
	defer func() {
		RecordReconcile(controllerName, component.Status.Ready, time.Since(startTime).Seconds())
	}()

	// Handle deletion
	if !component.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(component, FinalizerName) {
			// Delete component from Keycloak unless preserve annotation is set
			if ShouldPreserveResource(component) {
				log.Info("preserving component in Keycloak due to annotation", "annotation", PreserveResourceAnnotation)
			} else if err := r.deleteComponent(ctx, component); !cleanupDone(ctx, controllerName, err) {
				return r.updateStatus(ctx, component, false, DeleteFailedReason, fmt.Sprintf("Failed to delete component: %v", err), "", component.Status.ComponentName, component.Status.ProviderType)
			}

			controllerutil.RemoveFinalizer(component, FinalizerName)
			if err := r.Update(ctx, component); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	// Add finalizer if not present
	if !controllerutil.ContainsFinalizer(component, FinalizerName) {
		controllerutil.AddFinalizer(component, FinalizerName)
		if err := r.Update(ctx, component); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// Get Keycloak client and realm info
	kc, realmName, realmID, err := r.getKeycloakClientAndRealm(ctx, component)
	if err != nil {
		reason, metric := "RealmNotReady", "realm_not_ready"
		if component.Spec.ParentComponentRef != nil {
			reason, metric = "ParentNotReady", "parent_not_ready"
		}
		RecordError(controllerName, metric)
		return r.updateStatus(ctx, component, false, reason, err.Error(), "", "", "")
	}

	// Parse component definition to extract identity fields
	var componentDef struct {
		Name         string `json:"name"`
		ProviderID   string `json:"providerId"`
		ProviderType string `json:"providerType"`
		ParentID     string `json:"parentId"`
	}
	if err := json.Unmarshal(component.Spec.Definition.Raw, &componentDef); err != nil {
		RecordError(controllerName, "invalid_definition")
		return r.updateStatus(ctx, component, false, "InvalidDefinition", fmt.Sprintf("Failed to parse component definition: %v", err), "", "", "")
	}

	// Resolve the component name from spec.name. The providerType remains
	// sourced from definition.
	componentName, err := resolveIdentifier("name", component.Spec.Name, componentDef.Name)
	if err != nil {
		RecordError(controllerName, "invalid_identifier")
		return r.updateStatus(ctx, component, false, InvalidIdentifierReason, err.Error(), "", "", "")
	}
	componentDef.Name = componentName

	// Prepare definition JSON with name set
	definition := setFieldInDefinition(component.Spec.Definition.Raw, "name", componentDef.Name)

	definition, err = applyConfigSecret(ctx, r.Client, component.Namespace, component.Spec.ConfigSecretRef, definition, true)
	if err != nil {
		RecordError(controllerName, "secret_error")
		return r.updateStatus(ctx, component, false, "ConfigSecretError", err.Error(), "", componentDef.Name, componentDef.ProviderType)
	}

	for i := range component.Spec.ConfigSecretRefs {
		if component.Spec.ConfigSecretRefs[i].UsesDeprecatedSecretName() {
			warnDeprecatedField(ctx, component, "spec.configSecretRefs[].secretName", "spec.configSecretRefs[].name")
			break
		}
	}
	definition, err = applyConfigSecretMappings(ctx, r.Client, component.Namespace, component.Spec.ConfigSecretRefs, definition)
	if err != nil {
		RecordError(controllerName, "secret_error")
		return r.updateStatus(ctx, component, false, "ConfigSecretError", err.Error(), "", componentDef.Name, componentDef.ProviderType)
	}

	// Resolve the parent component reference into definition.parentId. The
	// definition schema is free-form, so CEL cannot enforce this exclusivity.
	if component.Spec.ParentComponentRef != nil {
		if componentDef.ParentID != "" {
			RecordError(controllerName, "invalid_spec")
			return r.updateStatus(ctx, component, false, "InvalidSpec", "at most one of parentComponentRef or definition.parentId may be set", "", componentDef.Name, componentDef.ProviderType)
		}
		parent, err := getReadyParentComponent(ctx, r.Client, component)
		if err != nil {
			RecordError(controllerName, "parent_not_ready")
			return r.updateStatus(ctx, component, false, "ParentNotReady", err.Error(), "", componentDef.Name, componentDef.ProviderType)
		}
		componentDef.ParentID = parent.Status.ComponentID
		definition = setFieldInDefinition(definition, "parentId", componentDef.ParentID)
	}

	// Set parent ID to realm ID if not specified
	if componentDef.ParentID == "" {
		componentDef.ParentID = realmID
		definition = setFieldInDefinition(definition, "parentId", realmID)
	}

	// Resolve an existing Keycloak component before deciding whether to create
	// one. Most component types are identified well enough by name+providerType.
	// Declarative user-profile components need a fallback because Keycloak may
	// create them through the User Profile UI/API without a name.
	componentID, err := r.findExistingComponentID(ctx, kc, realmName, componentIdentity{
		Name:         componentDef.Name,
		ProviderID:   componentDef.ProviderID,
		ProviderType: componentDef.ProviderType,
		ParentID:     componentDef.ParentID,
	})
	if err != nil {
		RecordError(controllerName, "component_lookup_error")
		return r.updateStatus(ctx, component, false, LookupFailedReason, err.Error(), "", componentDef.Name, componentDef.ProviderType)
	}

	desiredHash := definitionHash(definition)

	if componentID == "" {
		// Create component
		log.Info("creating component", "name", componentDef.Name, "realm", realmName)
		componentID, err = kc.CreateComponent(ctx, realmName, definition)
		if err != nil {
			RecordError(controllerName, "keycloak_api_error")
			return r.updateStatus(ctx, component, false, "CreateFailed", fmt.Sprintf("Failed to create component: %v", err), "", "", "")
		}
		component.Status.LastAppliedDefinitionHash = desiredHash
		log.Info("component created successfully", "name", componentDef.Name, "id", componentID)
	} else {
		// Component exists — update only when it actually drifted. Every PUT
		// produces a Keycloak admin event, so an unconditional write floods
		// admin_event_entity for components that never change. The masked
		// comparison cannot see changes to secret config values, so a hash
		// mismatch against the last applied definition forces the PUT (#143).
		needsUpdate := desiredHash != component.Status.LastAppliedDefinitionHash
		if !needsUpdate {
			currentRaw, fetchErr := kc.GetComponentRaw(ctx, realmName, componentID)
			needsUpdate = fetchErr != nil || !componentDefinitionsMatch(definition, currentRaw)
		}

		if needsUpdate {
			definition = mergeIDIntoDefinition(definition, &componentID)
			log.Info("updating component", "name", componentDef.Name, "realm", realmName)
			if err := kc.UpdateComponent(ctx, realmName, componentID, definition); err != nil {
				RecordError(controllerName, "keycloak_api_error")
				return r.updateStatus(ctx, component, false, "UpdateFailed", fmt.Sprintf("Failed to update component: %v", err), componentID, componentDef.Name, componentDef.ProviderType)
			}
			component.Status.LastAppliedDefinitionHash = desiredHash
			log.Info("component updated successfully", "name", componentDef.Name)
		} else {
			log.V(1).Info("component already in sync, skipping update", "name", componentDef.Name, "realm", realmName)
		}
	}

	// Update status
	component.Status.ResourcePath = fmt.Sprintf("/admin/realms/%s/components/%s", realmName, componentID)
	return r.updateStatus(ctx, component, true, "Ready", "Component synchronized", componentID, componentDef.Name, componentDef.ProviderType)
}

// findExistingComponentID returns the Keycloak ID of the component represented
// by the CR, or an empty string when it does not exist yet.
//
// The normal component identity used by this controller is
// name+providerType+parentId. The parent is required because sub-components
// (e.g. LDAP mappers) repeat the same name and providerType under each parent.
//
// A special fallback is needed for declarative user-profile components. When a
// user saves Realm settings -> User profile in the Keycloak Admin UI (or calls
// PUT /admin/realms/{realm}/users/profile), Keycloak persists the configuration
// as a ComponentModel with providerId=declarative-user-profile and
// providerType=org.keycloak.userprofile.UserProfileProvider, but the component
// can be unnamed. Matching by provider identity plus parent realm lets the
// operator adopt that existing component instead of creating a duplicate.
func (r *KeycloakComponentReconciler) findExistingComponentID(ctx context.Context, kc *keycloak.Client, realmName string, desired componentIdentity) (string, error) {
	// Fast path: find components by the configured name, then require
	// providerType and parentId to match before adopting one.
	components, err := kc.GetComponents(ctx, realmName, map[string]string{"name": desired.Name})
	if err != nil {
		return "", err
	}
	componentID, err := findMatchingComponentID(components, desired)
	if err != nil || componentID != "" {
		return componentID, err
	}

	if desired.ProviderID != declarativeUserProfileProviderID || desired.ProviderType != userProfileProviderType {
		return "", nil
	}

	// User-profile fallback: query all user-profile components in the realm and
	// match the exact provider identity under this realm's parent ID. This is
	// intentionally narrow to avoid changing matching semantics for other
	// component types that may legitimately have repeated provider IDs.
	components, err = kc.GetComponents(ctx, realmName, map[string]string{"type": desired.ProviderType})
	if err != nil {
		return "", err
	}
	return findMatchingComponentID(components, desired)
}

func findMatchingComponentID(components []keycloak.ComponentRepresentation, desired componentIdentity) (string, error) {
	if componentID := findComponentByNameAndProviderType(components, desired); componentID != "" {
		return componentID, nil
	}

	if !desired.isDeclarativeUserProfile() {
		return "", nil
	}

	return findDeclarativeUserProfileComponent(components, desired)
}

func findComponentByNameAndProviderType(components []keycloak.ComponentRepresentation, desired componentIdentity) string {
	if desired.Name == "" || desired.ProviderType == "" {
		return ""
	}

	for _, c := range components {
		if c.ID == nil || c.Name == nil || c.ProviderType == nil || c.ParentID == nil {
			continue
		}
		// parentId is part of the identity: sub-components such as LDAP mappers
		// reuse the same name and providerType under each parent.
		if *c.Name == desired.Name && *c.ProviderType == desired.ProviderType && *c.ParentID == desired.ParentID {
			return *c.ID
		}
	}
	return ""
}

func findDeclarativeUserProfileComponent(components []keycloak.ComponentRepresentation, desired componentIdentity) (string, error) {
	var matches []string
	for _, c := range components {
		if c.ID == nil || c.ProviderID == nil || c.ProviderType == nil || c.ParentID == nil {
			continue
		}
		if *c.ProviderID == desired.ProviderID && *c.ProviderType == desired.ProviderType && *c.ParentID == desired.ParentID {
			matches = append(matches, *c.ID)
		}
	}

	switch len(matches) {
	case 0:
		return "", nil
	case 1:
		return matches[0], nil
	default:
		return "", fmt.Errorf("multiple matching user profile components found for providerId=%q providerType=%q parentId=%q", desired.ProviderID, desired.ProviderType, desired.ParentID)
	}
}

func (c componentIdentity) isDeclarativeUserProfile() bool {
	return c.ProviderID == declarativeUserProfileProviderID && c.ProviderType == userProfileProviderType
}

// getReadyParentComponent returns the KeycloakComponent referenced by
// spec.parentComponentRef once it has been created in Keycloak.
func getReadyParentComponent(ctx context.Context, c client.Reader, component *keycloakv1beta1.KeycloakComponent) (*keycloakv1beta1.KeycloakComponent, error) {
	key := types.NamespacedName{Name: component.Spec.ParentComponentRef.Name, Namespace: component.Namespace}
	parent := &keycloakv1beta1.KeycloakComponent{}
	if err := c.Get(ctx, key, parent); err != nil {
		return nil, fmt.Errorf("failed to get parent KeycloakComponent %s: %w", key, err)
	}
	if !parent.Status.Ready || parent.Status.ComponentID == "" {
		return nil, fmt.Errorf("parent KeycloakComponent %s is not ready", key)
	}
	return parent, nil
}

// maxComponentNestingDepth caps the parentComponentRef walk. Keycloak
// sub-components nest one level in practice (provider -> mapper); the cap only
// guards against misconfigured chains.
const maxComponentNestingDepth = 10

// resolveComponentRealmOwner walks parentComponentRef upwards and returns the
// ancestor that carries the realm reference, which for a top-level component is
// the component itself.
func resolveComponentRealmOwner(ctx context.Context, c client.Reader, component *keycloakv1beta1.KeycloakComponent) (*keycloakv1beta1.KeycloakComponent, error) {
	current := component
	seen := make(map[string]bool, 1)

	for range maxComponentNestingDepth {
		if current.Spec.ParentComponentRef == nil {
			if current.Spec.RealmRef == nil && current.Spec.ClusterRealmRef == nil {
				return nil, fmt.Errorf("KeycloakComponent %s/%s has no realmRef or clusterRealmRef", current.Namespace, current.Name)
			}
			return current, nil
		}

		key := current.Namespace + "/" + current.Name
		if seen[key] {
			return nil, fmt.Errorf("parentComponentRef cycle detected at KeycloakComponent %s", key)
		}
		seen[key] = true

		parentKey := types.NamespacedName{Name: current.Spec.ParentComponentRef.Name, Namespace: current.Namespace}
		parent := &keycloakv1beta1.KeycloakComponent{}
		if err := c.Get(ctx, parentKey, parent); err != nil {
			return nil, fmt.Errorf("failed to get parent KeycloakComponent %s: %w", parentKey, err)
		}
		current = parent
	}

	return nil, fmt.Errorf("parentComponentRef chain from KeycloakComponent %s/%s exceeds %d levels", component.Namespace, component.Name, maxComponentNestingDepth)
}

func (r *KeycloakComponentReconciler) resolveRealm(ctx context.Context, component *keycloakv1beta1.KeycloakComponent) (*RealmResolution, error) {
	// A sub-component names no realm of its own; it inherits the one carried by
	// the root of its parent chain.
	owner, err := resolveComponentRealmOwner(ctx, r.Client, component)
	if err != nil {
		return nil, err
	}

	res, err := ResolveRealm(ctx, r.Client, r.ClientManager, owner.Namespace, owner.Spec.RealmRef, owner.Spec.ClusterRealmRef)
	if err != nil {
		return nil, err
	}
	res.RecordIn(&component.Status.Instance, &component.Status.Realm)
	return res, nil
}

func (r *KeycloakComponentReconciler) getKeycloakClientAndRealm(ctx context.Context, component *keycloakv1beta1.KeycloakComponent) (*keycloak.Client, string, string, error) {
	res, err := r.resolveRealm(ctx, component)
	if err != nil {
		return nil, "", "", err
	}

	// An optional realm id may live in the realm's definition; the realm name
	// itself is the resolved identifier from status.
	var definition []byte
	if res.Realm != nil {
		definition = res.Realm.Spec.Definition.Raw
	} else {
		definition = res.ClusterRealm.Spec.Definition.Raw
	}
	var realmDef struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(definition, &realmDef); err != nil {
		return nil, "", "", fmt.Errorf("failed to parse realm definition: %w", err)
	}

	// Get the realm ID from Keycloak if not in definition
	realmID := realmDef.ID
	if realmID == "" {
		kcRealm, err := res.Client.GetRealm(ctx, res.RealmName)
		if err != nil {
			return nil, "", "", fmt.Errorf("failed to get realm ID: %w", err)
		}
		if kcRealm.ID != nil {
			realmID = *kcRealm.ID
		} else {
			realmID = res.RealmName // Fall back to realm name
		}
	}

	return res.Client, res.RealmName, realmID, nil
}

func (r *KeycloakComponentReconciler) deleteComponent(ctx context.Context, component *keycloakv1beta1.KeycloakComponent) error {
	if component.Status.ComponentID == "" {
		return nil
	}

	res, err := r.resolveRealm(ctx, component)
	if err != nil {
		return err
	}

	return res.Client.DeleteComponent(ctx, res.RealmName, component.Status.ComponentID)
}

func (r *KeycloakComponentReconciler) updateStatus(ctx context.Context, component *keycloakv1beta1.KeycloakComponent, ready bool, status, message, componentID, componentName, providerType string) (ctrl.Result, error) {
	component.Status.Ready = ready
	component.Status.Status = status
	component.Status.Message = message
	if componentID != "" {
		component.Status.ComponentID = componentID
	}
	component.Status.ComponentName = componentName
	component.Status.ProviderType = providerType

	if ready {
		component.Status.ObservedGeneration = component.Generation
	}

	component.Status.Conditions = setReadyCondition(component.Status.Conditions, ready, status, message)

	return writeStatusIfChanged(ctx, r.Client, component, ready)
}

// SetupWithManager sets up the controller with the Manager
func (r *KeycloakComponentReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).
		For(&keycloakv1beta1.KeycloakComponent{}).
		Watches(
			&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.findComponentsForSecret),
		).
		Watches(
			&keycloakv1beta1.KeycloakComponent{},
			handler.EnqueueRequestsFromMapFunc(r.findComponentsForParent),
		)
	return watchRealms(b, r.Client,
		func() client.ObjectList { return &keycloakv1beta1.KeycloakComponentList{} },
		func(o client.Object) (*keycloakv1beta1.ResourceRef, *keycloakv1beta1.ClusterResourceRef) {
			c := o.(*keycloakv1beta1.KeycloakComponent)
			return c.Spec.RealmRef, c.Spec.ClusterRealmRef
		},
	).Complete(telemetry.WrapReconciler("KeycloakComponent", r))
}

// findComponentsForParent enqueues the components whose parentComponentRef
// points at the changed component, so they react when it becomes ready.
func (r *KeycloakComponentReconciler) findComponentsForParent(ctx context.Context, obj client.Object) []reconcile.Request {
	var list keycloakv1beta1.KeycloakComponentList
	if err := r.List(ctx, &list, client.InNamespace(obj.GetNamespace())); err != nil {
		return nil
	}

	var requests []reconcile.Request
	for _, c := range list.Items {
		if c.Spec.ParentComponentRef != nil && c.Spec.ParentComponentRef.Name == obj.GetName() {
			requests = append(requests, reconcile.Request{
				NamespacedName: types.NamespacedName{Name: c.Name, Namespace: c.Namespace},
			})
		}
	}
	return requests
}

// findComponentsForSecret enqueues components that reference the Secret via
// configSecretRef or any configSecretRefs entry.
func (r *KeycloakComponentReconciler) findComponentsForSecret(ctx context.Context, obj client.Object) []reconcile.Request {
	secret := obj.(*corev1.Secret)
	return findReferencingSecret(ctx, r.Client, secret, &keycloakv1beta1.KeycloakComponentList{}, func(o client.Object) bool {
		spec := o.(*keycloakv1beta1.KeycloakComponent).Spec
		if spec.ConfigSecretRef != nil && spec.ConfigSecretRef.Name == secret.Name {
			return true
		}
		for i := range spec.ConfigSecretRefs {
			if spec.ConfigSecretRefs[i].SecretRefName() == secret.Name {
				return true
			}
		}
		return false
	})
}
