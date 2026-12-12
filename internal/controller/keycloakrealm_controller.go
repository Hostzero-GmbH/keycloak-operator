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

// KeycloakRealmReconciler reconciles a KeycloakRealm object
type KeycloakRealmReconciler struct {
	client.Client
	Scheme        *runtime.Scheme
	ClientManager *keycloak.ClientManager
}

// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakrealms,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakrealms/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakrealms/finalizers,verbs=update
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakinstances,verbs=get;list;watch
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakauthenticationflows,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch

// Reconcile handles KeycloakRealm reconciliation
func (r *KeycloakRealmReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	startTime := time.Now()
	controllerName := "KeycloakRealm"

	// Fetch the KeycloakRealm
	realm := &keycloakv1beta1.KeycloakRealm{}
	if err := r.Get(ctx, req.NamespacedName, realm); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		log.Error(err, "unable to fetch KeycloakRealm")
		RecordReconcile(controllerName, false, time.Since(startTime).Seconds())
		RecordError(controllerName, "fetch_error")
		return ctrl.Result{}, err
	}

	// Defer metrics recording
	defer func() {
		RecordReconcile(controllerName, realm.Status.Ready, time.Since(startTime).Seconds())
	}()

	// Handle deletion
	if !realm.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(realm, FinalizerName) {
			// Delete realm from Keycloak unless preserve annotation is set
			if ShouldPreserveResource(realm) {
				log.Info("preserving realm in Keycloak due to annotation", "annotation", PreserveResourceAnnotation)
			} else if realm.Spec.ManagementPolicy.IsObserve() {
				log.Info("preserving realm in Keycloak due to managementPolicy Observe")
			} else if err := r.deleteRealm(ctx, realm); err != nil {
				log.Error(err, "failed to delete realm from Keycloak")
				// Continue with finalizer removal even on error
			}

			// Remove finalizer
			controllerutil.RemoveFinalizer(realm, FinalizerName)
			if err := r.Update(ctx, realm); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	// Add finalizer if not present
	if !controllerutil.ContainsFinalizer(realm, FinalizerName) {
		controllerutil.AddFinalizer(realm, FinalizerName)
		if err := r.Update(ctx, realm); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// Get Keycloak client for this realm's instance
	kc, instanceRef, err := r.getKeycloakClient(ctx, realm)
	if err != nil {
		RecordError(controllerName, "instance_not_ready")
		return r.updateStatus(ctx, realm, false, "InstanceNotReady", err.Error(), instanceRef)
	}

	// Resolve the realm name from spec.realmName. realmDef.Realm is parsed only
	// so resolveIdentifier can reject a realm key set in definition.
	var realmDef struct {
		Realm string `json:"realm"`
	}
	if len(realm.Spec.Definition.Raw) > 0 {
		if err := json.Unmarshal(realm.Spec.Definition.Raw, &realmDef); err != nil {
			RecordError(controllerName, "invalid_definition")
			return r.updateStatus(ctx, realm, false, "InvalidDefinition", fmt.Sprintf("Failed to parse realm definition: %v", err), instanceRef)
		}
	}

	// Nested collections (clients, flows, components, ...) have their own CRDs.
	// Keycloak imports them only at realm creation and ignores them on the
	// realm PUT, so accepting them here would be a second home that never
	// updates and never settles in drift detection (#172).
	if err := rejectRealmNestedCollections(realm.Spec.Definition.Raw); err != nil {
		RecordError(controllerName, "unsupported_definition_field")
		return r.updateStatus(ctx, realm, false, UnsupportedDefinitionFieldReason, err.Error(), instanceRef)
	}

	realmName, err := resolveIdentifier("realmName", realm.Spec.RealmName, realmDef.Realm)
	if err != nil {
		RecordError(controllerName, "invalid_identifier")
		return r.updateStatus(ctx, realm, false, InvalidIdentifierReason, err.Error(), instanceRef)
	}
	if err := persistResolvedIdentifier(ctx, r.Client, realm, &realm.Status.RealmName, realmName); err != nil {
		return ctrl.Result{}, err
	}

	// managementPolicy Observe: read the realm, report readiness and drift,
	// never write to Keycloak.
	if realm.Spec.ManagementPolicy.IsObserve() {
		obs := observeRealm(ctx, kc, realm.Spec.Definition.Raw, realmName)
		if !obs.Ready {
			RecordError(controllerName, obs.errorLabel())
		}
		recordObservation(obs, &realm.Status.Conditions, &realm.Status.ResourcePath, fmt.Sprintf("/admin/realms/%s", realmName))
		return r.updateStatus(ctx, realm, obs.Ready, obs.Reason, obs.Message, instanceRef)
	}

	// Build the effective definition, injecting the resolved realm name and SMTP
	// credentials from secret if configured.
	definition := realm.Spec.Definition.Raw
	if len(definition) == 0 {
		definition = []byte("{}")
	}
	definition = setFieldInDefinition(definition, "realm", realmName)
	if realm.Spec.SmtpSecretRef != nil {
		smtpUser, smtpPassword, err := r.resolveSmtpSecret(ctx, realm)
		if err != nil {
			RecordError(controllerName, "secret_error")
			return r.updateStatus(ctx, realm, false, "SmtpSecretError", err.Error(), instanceRef)
		}
		definition = mergeSmtpCredentials(definition, smtpUser, smtpPassword)
	}

	// Hash of the full desired definition. Stored in status only after the
	// full (non-stripped) definition was applied: realmDefinitionsMatch cannot
	// see changes to the masked smtpServer.password, so a hash mismatch is
	// what forces the PUT after an SMTP password rotation (#143). Deferred
	// flow-binding paths intentionally leave the hash stale so the retry
	// forces the full PUT.
	desiredHash := definitionHash(definition)

	// Check if realm exists
	currentRaw, err := kc.GetRealmRaw(ctx, realmName)
	if err != nil {
		// Realm doesn't exist, create it
		log.Info("creating realm", "realm", realmName)
		createDefinition, flowBindingsDeferred := stripRealmFlowBindingsForCreate(definition)
		if err := kc.CreateRealmFromDefinition(ctx, createDefinition); err != nil {
			RecordError(controllerName, "keycloak_api_error")
			return r.updateStatus(ctx, realm, false, "CreateFailed", fmt.Sprintf("Failed to create realm: %v", err), instanceRef)
		}
		log.Info("realm created successfully", "realm", realmName)
		if !flowBindingsDeferred {
			realm.Status.LastAppliedDefinitionHash = desiredHash
		}
		if flowBindingsDeferred {
			log.Info("deferred realm authentication flow bindings until referenced flows exist", "realm", realmName)
			return r.updateStatusFlowBindingsDeferred(ctx, realm, realmName, instanceRef)
		}
	} else {
		// Realm exists — check if update is needed (drift-detection)
		definition = mergeIDIntoDefinition(definition, idFromRaw(currentRaw))
		definition = preserveRealmFieldsResetOnUpdate(definition, currentRaw)

		hashChanged := desiredHash != realm.Status.LastAppliedDefinitionHash
		needsUpdate := hashChanged
		if !needsUpdate {
			needsUpdate = !realmDefinitionsMatch(definition, currentRaw)
		}

		if needsUpdate {
			driftKeys, _ := realmDriftKeys(definition, currentRaw)
			log.Info("updating realm", withDriftKeys(driftKeys, "realm", realmName, "definitionHashChanged", hashChanged)...)
			if err := kc.UpdateRealm(ctx, realmName, definition); err != nil {
				// If the realm references authentication flows that don't exist yet
				// (managed by separate KeycloakAuthenticationFlow CRs that haven't been
				// reconciled), strip the flow-bindings and retry; mark the realm Ready
				// so the flow CRs can reconcile, and requeue to re-bind later.
				strippedDefinition, flowBindingsDeferred := stripRealmFlowBindingsForCreate(definition)
				if !flowBindingsDeferred {
					RecordError(controllerName, "keycloak_api_error")
					return r.updateStatus(ctx, realm, false, "UpdateFailed", fmt.Sprintf("Failed to update realm: %v", err), instanceRef)
				}
				log.Info("realm update failed with authentication flow bindings; retrying without them", "realm", realmName, "error", err)
				if fallbackErr := kc.UpdateRealm(ctx, realmName, strippedDefinition); fallbackErr != nil {
					RecordError(controllerName, "keycloak_api_error")
					return r.updateStatus(ctx, realm, false, "UpdateFailed", fmt.Sprintf("Failed to update realm: %v", err), instanceRef)
				}
				return r.updateStatusFlowBindingsDeferred(ctx, realm, realmName, instanceRef)
			}
			realm.Status.LastAppliedDefinitionHash = desiredHash
			log.Info("realm updated successfully", "realm", realmName)
		} else {
			log.V(1).Info("realm already in sync, skipping update", "realm", realmName)
		}
	}

	// Update status
	realm.Status.ResourcePath = fmt.Sprintf("/admin/realms/%s", realmName)
	return r.updateStatus(ctx, realm, true, "Ready", "Realm synchronized", instanceRef)
}

func (r *KeycloakRealmReconciler) getKeycloakClient(ctx context.Context, realm *keycloakv1beta1.KeycloakRealm) (*keycloak.Client, *keycloakv1beta1.InstanceRef, error) {
	if realm.Spec.ClusterInstanceRef != nil {
		instanceRef := &keycloakv1beta1.InstanceRef{
			ClusterInstanceRef: realm.Spec.ClusterInstanceRef.Name,
		}

		instance := &keycloakv1beta1.ClusterKeycloakInstance{}
		if err := r.Get(ctx, types.NamespacedName{Name: realm.Spec.ClusterInstanceRef.Name}, instance); err != nil {
			return nil, instanceRef, fmt.Errorf("failed to get ClusterKeycloakInstance %s: %w", realm.Spec.ClusterInstanceRef.Name, err)
		}

		if err := checkClusterInstanceAccess(instance, realm.Namespace); err != nil {
			return nil, instanceRef, err
		}

		if !instance.Status.Ready {
			return nil, instanceRef, fmt.Errorf("ClusterKeycloakInstance %s is not ready", realm.Spec.ClusterInstanceRef.Name)
		}

		cfg, err := GetKeycloakConfigFromClusterInstance(ctx, r.Client, instance)
		if err != nil {
			return nil, instanceRef, fmt.Errorf("failed to get Keycloak config from ClusterKeycloakInstance %s: %w", realm.Spec.ClusterInstanceRef.Name, err)
		}

		kc := r.ClientManager.GetOrCreateClient(clusterInstanceKey(realm.Spec.ClusterInstanceRef.Name), cfg)
		if kc == nil {
			return nil, instanceRef, fmt.Errorf("Keycloak client not available for cluster instance %s", realm.Spec.ClusterInstanceRef.Name)
		}

		return kc, instanceRef, nil
	}

	if realm.Spec.InstanceRef != nil {
		instanceName := types.NamespacedName{
			Name:      realm.Spec.InstanceRef.Name,
			Namespace: realm.Namespace,
		}

		instanceRef := &keycloakv1beta1.InstanceRef{
			InstanceRef: fmt.Sprintf("%s/%s", realm.Namespace, realm.Spec.InstanceRef.Name),
		}

		instance := &keycloakv1beta1.KeycloakInstance{}
		if err := r.Get(ctx, instanceName, instance); err != nil {
			return nil, instanceRef, fmt.Errorf("failed to get KeycloakInstance %s: %w", instanceName, err)
		}

		if !instance.Status.Ready {
			return nil, instanceRef, fmt.Errorf("KeycloakInstance %s is not ready", instanceName)
		}

		cfg, err := GetKeycloakConfigFromInstance(ctx, r.Client, instance)
		if err != nil {
			return nil, instanceRef, fmt.Errorf("failed to get Keycloak config: %w", err)
		}

		kc := r.ClientManager.GetOrCreateClient(instanceName.String(), cfg)
		if kc == nil {
			return nil, instanceRef, fmt.Errorf("Keycloak client not available for instance %s", instanceName)
		}

		return kc, instanceRef, nil
	}

	return nil, nil, fmt.Errorf("either instanceRef or clusterInstanceRef must be specified")
}

func (r *KeycloakRealmReconciler) deleteRealm(ctx context.Context, realm *keycloakv1beta1.KeycloakRealm) error {
	kc, _, err := r.getKeycloakClient(ctx, realm)
	if err != nil {
		return err
	}

	// Use spec.realmName so deletion never targets a different realm than the one
	// that was synchronized. Empty means never synchronized (unmigrated object).
	realmName := identifierValue(realm.Spec.RealmName)
	if realmName == "" {
		return nil
	}
	return kc.DeleteRealm(ctx, realmName)
}

// FlowBindingsDeferredReason is the status reason while the realm exists in
// Keycloak but its authentication flow bindings have been stripped because a
// referenced flow does not exist yet.
const FlowBindingsDeferredReason = "FlowBindingsDeferred"

// updateStatusFlowBindingsDeferred keeps the realm Ready (dependents, including
// the referenced flows, must be able to reconcile) but exposes the pending
// bindings via the status reason, and schedules a short retry.
func (r *KeycloakRealmReconciler) updateStatusFlowBindingsDeferred(ctx context.Context, realm *keycloakv1beta1.KeycloakRealm, realmName string, instanceRef *keycloakv1beta1.InstanceRef) (ctrl.Result, error) {
	realm.Status.ResourcePath = fmt.Sprintf("/admin/realms/%s", realmName)
	result, err := r.updateStatus(ctx, realm, true, FlowBindingsDeferredReason, "Realm synchronized; authentication flow bindings will be retried after referenced flows exist", instanceRef)
	if err != nil {
		return result, err
	}
	result.RequeueAfter = ErrorRequeueDelay
	return result, nil
}

func (r *KeycloakRealmReconciler) updateStatus(ctx context.Context, realm *keycloakv1beta1.KeycloakRealm, ready bool, status, message string, instanceRef *keycloakv1beta1.InstanceRef) (ctrl.Result, error) {
	realm.Status.Ready = ready
	realm.Status.Status = status
	realm.Status.Message = message
	realm.Status.Instance = instanceRef

	realm.Status.Conditions = setReadyCondition(realm.Status.Conditions, ready, status, message)
	if !realm.Spec.ManagementPolicy.IsObserve() {
		removeDriftedCondition(&realm.Status.Conditions)
	}

	return writeStatusIfChanged(ctx, r.Client, realm, ready)
}

func (r *KeycloakRealmReconciler) resolveSmtpSecret(ctx context.Context, realm *keycloakv1beta1.KeycloakRealm) (string, string, error) {
	ref := realm.Spec.SmtpSecretRef
	secret := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: realm.Namespace}, secret); err != nil {
		return "", "", fmt.Errorf("failed to get SMTP secret %q: %w", ref.Name, err)
	}

	userKey := ref.UserKey
	if userKey == "" {
		userKey = "user"
	}
	passwordKey := ref.PasswordKey
	if passwordKey == "" {
		passwordKey = "password"
	}

	user, ok := secret.Data[userKey]
	if !ok {
		return "", "", fmt.Errorf("key %q not found in SMTP secret %q", userKey, ref.Name)
	}
	password, ok := secret.Data[passwordKey]
	if !ok {
		return "", "", fmt.Errorf("key %q not found in SMTP secret %q", passwordKey, ref.Name)
	}

	return string(user), string(password), nil
}

// SetupWithManager sets up the controller with the Manager
func (r *KeycloakRealmReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&keycloakv1beta1.KeycloakRealm{}).
		Watches(
			&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.findRealmsForSecret),
		).
		Watches(
			&keycloakv1beta1.KeycloakAuthenticationFlow{},
			handler.EnqueueRequestsFromMapFunc(r.findRealmsForAuthenticationFlow),
		).
		Complete(telemetry.WrapReconciler("KeycloakRealm", r))
}

// findRealmsForSecret maps a Secret to the KeycloakRealms that reference it via smtpSecretRef
func (r *KeycloakRealmReconciler) findRealmsForSecret(ctx context.Context, obj client.Object) []reconcile.Request {
	secret := obj.(*corev1.Secret)

	var realmList keycloakv1beta1.KeycloakRealmList
	if err := r.List(ctx, &realmList, client.InNamespace(secret.Namespace)); err != nil {
		return nil
	}

	var requests []reconcile.Request
	for _, realm := range realmList.Items {
		if realm.Spec.SmtpSecretRef != nil && realm.Spec.SmtpSecretRef.Name == secret.Name {
			requests = append(requests, reconcile.Request{
				NamespacedName: types.NamespacedName{
					Name:      realm.Name,
					Namespace: realm.Namespace,
				},
			})
		}
	}
	return requests
}

// findRealmsForAuthenticationFlow requeues the KeycloakRealm that the given
// flow targets. This shortens the deferred-flow-binding feedback loop: as soon
// as a custom flow is created or its readiness changes, any realm referencing
// it via browserFlow / registrationFlow / etc. is reconciled instead of
// waiting for the next periodic retry.
func (r *KeycloakRealmReconciler) findRealmsForAuthenticationFlow(ctx context.Context, obj client.Object) []reconcile.Request {
	flow, ok := obj.(*keycloakv1beta1.KeycloakAuthenticationFlow)
	if !ok || flow.Spec.RealmRef == nil {
		return nil
	}
	return []reconcile.Request{{
		NamespacedName: types.NamespacedName{
			Name:      flow.Spec.RealmRef.Name,
			Namespace: flow.Namespace,
		},
	}}
}
