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

// KeycloakIdentityProviderMapperReconciler reconciles a KeycloakIdentityProviderMapper object
type KeycloakIdentityProviderMapperReconciler struct {
	client.Client
	Scheme        *runtime.Scheme
	ClientManager *keycloak.ClientManager
}

// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakidentityprovidermappers,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakidentityprovidermappers/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakidentityprovidermappers/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch

// Reconcile handles KeycloakIdentityProviderMapper reconciliation
func (r *KeycloakIdentityProviderMapperReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	startTime := time.Now()
	controllerName := "KeycloakIdentityProviderMapper"

	mapper := &keycloakv1beta1.KeycloakIdentityProviderMapper{}
	if err := r.Get(ctx, req.NamespacedName, mapper); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		log.Error(err, "unable to fetch KeycloakIdentityProviderMapper")
		RecordReconcile(controllerName, false, time.Since(startTime).Seconds())
		RecordError(controllerName, "fetch_error")
		return ctrl.Result{}, err
	}

	defer func() {
		RecordReconcile(controllerName, mapper.Status.Ready, time.Since(startTime).Seconds())
	}()

	if !mapper.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(mapper, FinalizerName) {
			if ShouldPreserveResource(mapper) {
				log.Info("preserving identity provider mapper in Keycloak due to annotation", "annotation", PreserveResourceAnnotation)
			} else if err := r.deleteMapper(ctx, mapper); !cleanupDone(ctx, controllerName, err) {
				return r.updateStatus(ctx, mapper, false, DeleteFailedReason, fmt.Sprintf("Failed to delete identity provider mapper: %v", err), "", "", mapper.Status.IdentityProviderAlias)
			}

			controllerutil.RemoveFinalizer(mapper, FinalizerName)
			if err := r.Update(ctx, mapper); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	if !controllerutil.ContainsFinalizer(mapper, FinalizerName) {
		controllerutil.AddFinalizer(mapper, FinalizerName)
		if err := r.Update(ctx, mapper); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	kc, realmName, alias, err := r.getKeycloakClientAndParent(ctx, mapper)
	if err != nil {
		RecordError(controllerName, "parent_not_ready")
		return r.updateStatus(ctx, mapper, false, "ParentNotReady", err.Error(), "", "", "")
	}

	var mapperDef struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(mapper.Spec.Definition.Raw, &mapperDef); err != nil {
		RecordError(controllerName, "invalid_definition")
		return r.updateStatus(ctx, mapper, false, "InvalidDefinition", fmt.Sprintf("Failed to parse mapper definition: %v", err), "", "", alias)
	}

	// Resolve the mapper name from spec.name.
	mapperName, err := resolveIdentifier("name", mapper.Spec.Name, mapperDef.Name)
	if err != nil {
		RecordError(controllerName, "invalid_identifier")
		return r.updateStatus(ctx, mapper, false, InvalidIdentifierReason, err.Error(), "", "", alias)
	}

	definition := setFieldInDefinition(mapper.Spec.Definition.Raw, "name", mapperName)
	definition = setFieldInDefinition(definition, "identityProviderAlias", alias)

	definition, err = applyConfigSecret(ctx, r.Client, mapper.Namespace, mapper.Spec.ConfigSecretRef, definition, false)
	if err != nil {
		RecordError(controllerName, "secret_error")
		return r.updateStatus(ctx, mapper, false, "ConfigSecretError", err.Error(), "", "", alias)
	}

	// Keep the full representation around to drift-compare below — avoids a
	// second GET round-trip per mapper per reconcile.
	var (
		mapperID       string
		existingMapper *keycloak.IdentityProviderMapperRepresentation
	)
	// Only a listing that succeeded and holds no such name says the mapper does
	// not exist; it is not created on a guess.
	existingMappers, err := kc.GetIdentityProviderMappers(ctx, realmName, alias)
	if err != nil {
		RecordError(controllerName, "lookup_error")
		return r.updateStatus(ctx, mapper, false, LookupFailedReason, fmt.Sprintf("Failed to list identity provider mappers: %v", err), "", "", alias)
	}
	for i := range existingMappers {
		if existingMappers[i].Name != nil && *existingMappers[i].Name == mapperName {
			if existingMappers[i].ID != nil {
				mapperID = *existingMappers[i].ID
			}
			existingMapper = &existingMappers[i]
			break
		}
	}

	if mapperID == "" {
		log.Info("creating identity provider mapper", "name", mapperName, "realm", realmName, "alias", alias)
		mapperID, err = kc.CreateIdentityProviderMapper(ctx, realmName, alias, definition)
		if err != nil {
			RecordError(controllerName, "keycloak_api_error")
			return r.updateStatus(ctx, mapper, false, "CreateFailed", fmt.Sprintf("Failed to create identity provider mapper: %v", err), "", "", alias)
		}
		log.Info("identity provider mapper created successfully", "name", mapperName, "id", mapperID)
	} else {
		drifted, compareErr := identityProviderMapperDrifted(definition, existingMapper)
		if compareErr != nil {
			log.Error(compareErr, "failed to compare current mapper state, falling through to update")
		}
		if drifted {
			definition = mergeIDIntoDefinition(definition, &mapperID)
			log.Info("updating identity provider mapper", "name", mapperName, "realm", realmName, "alias", alias)
			if err := kc.UpdateIdentityProviderMapper(ctx, realmName, alias, mapperID, definition); err != nil {
				RecordError(controllerName, "keycloak_api_error")
				return r.updateStatus(ctx, mapper, false, "UpdateFailed", fmt.Sprintf("Failed to update identity provider mapper: %v", err), mapperID, mapperName, alias)
			}
			log.Info("identity provider mapper updated successfully", "name", mapperName)
		} else {
			log.V(1).Info("identity provider mapper already in sync, skipping update", "name", mapperName)
		}
	}

	mapper.Status.ResourcePath = fmt.Sprintf("/admin/realms/%s/identity-provider/instances/%s/mappers/%s", realmName, alias, mapperID)
	return r.updateStatus(ctx, mapper, true, "Ready", "Identity provider mapper synchronized", mapperID, mapperName, alias)
}

// identityProviderMapperDrifted compares the desired mapper definition against
// the representation Keycloak returned from GET. Returns true when the
// reconciler should issue a PUT (the safe default: drifted=true also covers
// "we couldn't decide" cases — caller logs the error and updates anyway).
//
// Decision matrix:
//   - current == nil: no representation to compare → drifted (force update).
//   - marshal of current fails: drifted + error (caller logs, updates anyway).
//   - definitionsMatch returns true: in sync → not drifted.
//   - otherwise: drifted.
func identityProviderMapperDrifted(desired json.RawMessage, current *keycloak.IdentityProviderMapperRepresentation) (bool, error) {
	if current == nil {
		return true, nil
	}
	currentJSON, err := json.Marshal(current)
	if err != nil {
		return true, fmt.Errorf("marshal current mapper state: %w", err)
	}
	if definitionsMatch(desired, currentJSON) {
		return false, nil
	}
	return true, nil
}

// getKeycloakClientAndParent loads the parent KeycloakIdentityProvider, ensures
// it is Ready, and resolves the Keycloak admin client, realm name, and IdP
// alias used to address mappers under that IdP.
func (r *KeycloakIdentityProviderMapperReconciler) getKeycloakClientAndParent(ctx context.Context, mapper *keycloakv1beta1.KeycloakIdentityProviderMapper) (*keycloak.Client, string, string, error) {
	idpKey := types.NamespacedName{
		Name:      mapper.Spec.IdentityProviderRef.Name,
		Namespace: mapper.Namespace,
	}

	idp := &keycloakv1beta1.KeycloakIdentityProvider{}
	if err := r.Get(ctx, idpKey, idp); err != nil {
		return nil, "", "", fmt.Errorf("failed to get KeycloakIdentityProvider %s: %w", idpKey, err)
	}

	if !idp.Status.Ready {
		return nil, "", "", fmt.Errorf("KeycloakIdentityProvider %s is not ready", idpKey)
	}

	alias := identityProviderAlias(idp)
	if alias == "" {
		return nil, "", "", fmt.Errorf("KeycloakIdentityProvider %s has no resolved alias yet", idpKey)
	}

	res, err := ResolveRealmForIDP(ctx, r.Client, r.ClientManager, idp)
	if err != nil {
		return nil, "", "", err
	}
	res.RecordIn(&mapper.Status.Instance, &mapper.Status.Realm)

	return res.Client, res.RealmName, alias, nil
}

// identityProviderAlias returns the Keycloak alias of the parent
// KeycloakIdentityProvider, preferring the resolved status value over
// spec.alias (a legacy parent may not have re-reconciled yet).
func identityProviderAlias(idp *keycloakv1beta1.KeycloakIdentityProvider) string {
	if idp.Status.Alias != "" {
		return idp.Status.Alias
	}
	return identifierValue(idp.Spec.Alias)
}

func (r *KeycloakIdentityProviderMapperReconciler) deleteMapper(ctx context.Context, mapper *keycloakv1beta1.KeycloakIdentityProviderMapper) error {
	if mapper.Status.MapperID == "" {
		return nil
	}

	kc, realmName, alias, err := r.getKeycloakClientAndParent(ctx, mapper)
	if err != nil {
		return err
	}

	return kc.DeleteIdentityProviderMapper(ctx, realmName, alias, mapper.Status.MapperID)
}

func (r *KeycloakIdentityProviderMapperReconciler) updateStatus(ctx context.Context, mapper *keycloakv1beta1.KeycloakIdentityProviderMapper, ready bool, status, message, mapperID, mapperName, alias string) (ctrl.Result, error) {
	mapper.Status.Ready = ready
	mapper.Status.Status = status
	mapper.Status.Message = message
	if mapperID != "" {
		mapper.Status.MapperID = mapperID
		mapper.Status.MapperName = mapperName
	}
	mapper.Status.IdentityProviderAlias = alias

	if ready {
		mapper.Status.ObservedGeneration = mapper.Generation
	}

	mapper.Status.Conditions = setReadyCondition(mapper.Status.Conditions, ready, status, message)

	return writeStatusIfChanged(ctx, r.Client, mapper, ready)
}

// SetupWithManager sets up the controller with the Manager
func (r *KeycloakIdentityProviderMapperReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&keycloakv1beta1.KeycloakIdentityProviderMapper{}).
		Watches(
			&keycloakv1beta1.KeycloakIdentityProvider{},
			handler.EnqueueRequestsFromMapFunc(r.findMappersForIdentityProvider),
		).
		Watches(
			&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.findMappersForSecret),
		).
		Complete(telemetry.WrapReconciler("KeycloakIdentityProviderMapper", r))
}

func (r *KeycloakIdentityProviderMapperReconciler) findMappersForSecret(ctx context.Context, obj client.Object) []reconcile.Request {
	return findForConfigSecret(ctx, r.Client, obj.(*corev1.Secret), &keycloakv1beta1.KeycloakIdentityProviderMapperList{}, func(o client.Object) *keycloakv1beta1.ConfigSecretRef {
		return o.(*keycloakv1beta1.KeycloakIdentityProviderMapper).Spec.ConfigSecretRef
	})
}

// findMappersForIdentityProvider maps a KeycloakIdentityProvider to the
// KeycloakIdentityProviderMappers that reference it, so mappers are requeued
// when their parent IdP transitions to Ready.
func (r *KeycloakIdentityProviderMapperReconciler) findMappersForIdentityProvider(ctx context.Context, obj client.Object) []reconcile.Request {
	idp, ok := obj.(*keycloakv1beta1.KeycloakIdentityProvider)
	if !ok {
		return nil
	}

	var mapperList keycloakv1beta1.KeycloakIdentityProviderMapperList
	if err := r.List(ctx, &mapperList); err != nil {
		return nil
	}

	var requests []reconcile.Request
	for _, m := range mapperList.Items {
		if m.Spec.IdentityProviderRef.Name == idp.Name && m.Namespace == idp.Namespace {
			requests = append(requests, reconcile.Request{
				NamespacedName: types.NamespacedName{
					Name:      m.Name,
					Namespace: m.Namespace,
				},
			})
		}
	}
	return requests
}
