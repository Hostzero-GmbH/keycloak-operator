package controller

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	keycloakv1beta1 "github.com/Hostzero-GmbH/keycloak-operator/api/v1beta1"
	"github.com/Hostzero-GmbH/keycloak-operator/internal/keycloak"
	"github.com/Hostzero-GmbH/keycloak-operator/internal/telemetry"
)

// KeycloakRealmLocalizationReconciler reconciles a KeycloakRealmLocalization object
type KeycloakRealmLocalizationReconciler struct {
	client.Client
	Scheme        *runtime.Scheme
	ClientManager *keycloak.ClientManager
}

// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakrealmlocalizations,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakrealmlocalizations/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakrealmlocalizations/finalizers,verbs=update

// Reconcile handles KeycloakRealmLocalization reconciliation
func (r *KeycloakRealmLocalizationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	startTime := time.Now()
	controllerName := "KeycloakRealmLocalization"

	rl := &keycloakv1beta1.KeycloakRealmLocalization{}
	if err := r.Get(ctx, req.NamespacedName, rl); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		log.Error(err, "unable to fetch KeycloakRealmLocalization")
		RecordReconcile(controllerName, false, time.Since(startTime).Seconds())
		RecordError(controllerName, "fetch_error")
		return ctrl.Result{}, err
	}

	defer func() {
		RecordReconcile(controllerName, rl.Status.Ready, time.Since(startTime).Seconds())
	}()

	// Handle deletion
	if !rl.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(rl, FinalizerName) {
			if ShouldPreserveResource(rl) {
				log.Info("preserving realm localization in Keycloak due to annotation", "annotation", PreserveResourceAnnotation)
			} else if err := r.deleteRealmLocalization(ctx, rl); !cleanupDone(ctx, controllerName, err) {
				return r.updateStatus(ctx, rl, false, DeleteFailedReason, fmt.Sprintf("Failed to delete realm localization: %v", err), rl.Status.Locale)
			}

			controllerutil.RemoveFinalizer(rl, FinalizerName)
			if err := r.Update(ctx, rl); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	// Add finalizer
	if !controllerutil.ContainsFinalizer(rl, FinalizerName) {
		controllerutil.AddFinalizer(rl, FinalizerName)
		if err := r.Update(ctx, rl); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	locale := identifierValue(rl.Spec.Locale)
	if locale == "" {
		RecordError(controllerName, "invalid_identifier")
		return r.updateStatus(ctx, rl, false, InvalidIdentifierReason, "spec.locale must be set", "")
	}

	kc, realmName, err := r.getKeycloakClientAndRealm(ctx, rl)
	if err != nil {
		RecordError(controllerName, "realm_not_ready")
		return r.updateStatus(ctx, rl, false, "RealmNotReady", err.Error(), locale)
	}

	current, err := kc.GetRealmLocalizationTexts(ctx, realmName, locale)
	if err != nil {
		RecordError(controllerName, "keycloak_api_error")
		return r.updateStatus(ctx, rl, false, "FetchFailed", fmt.Sprintf("Failed to read realm overrides: %v", err), locale)
	}

	// Only write what differs: every write produces a Keycloak admin event,
	// so an in-sync resource must not touch Keycloak at all.
	upsert, remove := diffLocalizationTexts(rl.Spec.Texts, current)
	switch {
	case len(upsert) == 0 && len(remove) == 0:
		log.V(1).Info("realm localization already in sync, skipping update", "locale", locale, "realm", realmName)
	case len(unremovableKeys(remove)) > 0:
		// Keys are only placed in the URL to remove them. A key that would
		// change the path's shape (a "/", a dot segment, an empty key) could
		// make the DELETE hit another path. Write nothing and ask for a
		// decision.
		keys := unremovableKeys(remove)
		RecordError(controllerName, "unremovable_key")
		return r.updateStatus(ctx, rl, false, "UnremovableKey", fmt.Sprintf(
			"Realm overrides %q cannot be removed through the admin API; declare them in spec.texts or delete the locale's overrides in Keycloak", keys), locale)
	default:
		log.Info("updating realm localization", "locale", locale, "realm", realmName, "upsert", len(upsert), "remove", len(remove))
		if len(upsert) > 0 {
			if err := kc.UpdateRealmLocalizationTexts(ctx, realmName, locale, upsert); err != nil {
				RecordError(controllerName, "keycloak_api_error")
				return r.updateStatus(ctx, rl, false, "UpdateFailed", fmt.Sprintf("Failed to write realm overrides: %v", err), locale)
			}
		}
		for _, key := range remove {
			if err := kc.DeleteRealmLocalizationText(ctx, realmName, locale, key); err != nil && !keycloak.IsNotFound(err) {
				RecordError(controllerName, "keycloak_api_error")
				return r.updateStatus(ctx, rl, false, "UpdateFailed", fmt.Sprintf("Failed to remove realm override %q: %v", key, err), locale)
			}
		}
		log.Info("realm localization updated", "locale", locale, "realm", realmName)
	}

	rl.Status.ResourcePath = fmt.Sprintf("/admin/realms/%s/localization/%s", realmName, locale)
	return r.updateStatus(ctx, rl, true, "Ready", "Realm localization synchronized", locale)
}

// unremovableKeys returns the keys to remove that cannot be deleted safely
// through DELETE /localization/{locale}/{key}. Keys are only ever placed in
// the URL for removal; creating and changing them sends them in the body.
//
// Every other key is percent-encoded into one path segment, which Keycloak
// decodes back to the key (the e2e suite checks this against each supported
// version). The exceptions change the shape of the path:
//   - an empty key yields the locale's own URL, whose DELETE removes every
//     override of the locale;
//   - "." and ".." are dot segments that clients, proxies and servers resolve
//     before routing;
//   - an encoded "/" is rejected or decoded by many reverse proxies, so
//     whether the request reaches Keycloak intact depends on what sits in
//     front of it.
func unremovableKeys(remove []string) []string {
	var keys []string
	for _, key := range remove {
		if key == "" || key == "." || key == ".." || strings.Contains(key, "/") {
			keys = append(keys, key)
		}
	}
	return keys
}

// diffLocalizationTexts compares the declared overrides of a locale with the
// ones Keycloak holds. upsert has the keys to create or change, remove the keys
// Keycloak holds but the resource does not declare (sorted, so the requests are
// issued in a stable order).
func diffLocalizationTexts(desired, current map[string]string) (upsert map[string]string, remove []string) {
	upsert = map[string]string{}
	for key, text := range desired {
		if existing, ok := current[key]; !ok || existing != text {
			upsert[key] = text
		}
	}
	for key := range current {
		if _, ok := desired[key]; !ok {
			remove = append(remove, key)
		}
	}
	sort.Strings(remove)
	return upsert, remove
}

func (r *KeycloakRealmLocalizationReconciler) deleteRealmLocalization(ctx context.Context, rl *keycloakv1beta1.KeycloakRealmLocalization) error {
	// Only a resource that has synchronized owns the locale. One that never
	// got there (realm not ready, a failed write) has not adopted the
	// overrides already in Keycloak, so deleting it must not remove them.
	// status.resourcePath is set on the first successful sync and kept.
	locale := identifierValue(rl.Spec.Locale)
	if locale == "" || rl.Status.ResourcePath == "" {
		log.FromContext(ctx).Info("realm localization never synchronized, leaving Keycloak unchanged", "locale", locale)
		return nil
	}

	kc, realmName, err := r.getKeycloakClientAndRealm(ctx, rl)
	if err != nil {
		return err
	}

	// The resource owns every override of its locale, so all of them go.
	// Keycloak answers 404 when the locale has none left.
	if err := kc.DeleteRealmLocalizationTexts(ctx, realmName, locale); err != nil && !keycloak.IsNotFound(err) {
		return err
	}
	return nil
}

func (r *KeycloakRealmLocalizationReconciler) getKeycloakClientAndRealm(ctx context.Context, rl *keycloakv1beta1.KeycloakRealmLocalization) (*keycloak.Client, string, error) {
	res, err := ResolveRealm(ctx, r.Client, r.ClientManager, rl.Namespace, rl.Spec.RealmRef, rl.Spec.ClusterRealmRef)
	if err != nil {
		return nil, "", err
	}
	return res.Client, res.RealmName, nil
}

func (r *KeycloakRealmLocalizationReconciler) updateStatus(ctx context.Context, rl *keycloakv1beta1.KeycloakRealmLocalization, ready bool, status, message, locale string) (ctrl.Result, error) {
	rl.Status.Ready = ready
	rl.Status.Status = status
	rl.Status.Message = message
	rl.Status.Locale = locale

	if ready {
		rl.Status.ObservedGeneration = rl.Generation
	}

	rl.Status.Conditions = setReadyCondition(rl.Status.Conditions, ready, status, message)

	return writeStatusIfChanged(ctx, r.Client, rl, ready)
}

// SetupWithManager sets up the controller with the Manager
func (r *KeycloakRealmLocalizationReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).
		For(&keycloakv1beta1.KeycloakRealmLocalization{})
	return watchRealms(b, r.Client,
		func() client.ObjectList { return &keycloakv1beta1.KeycloakRealmLocalizationList{} },
		func(o client.Object) (*keycloakv1beta1.ResourceRef, *keycloakv1beta1.ClusterResourceRef) {
			rl := o.(*keycloakv1beta1.KeycloakRealmLocalization)
			return rl.Spec.RealmRef, rl.Spec.ClusterRealmRef
		},
	).Complete(telemetry.WrapReconciler("KeycloakRealmLocalization", r))
}
