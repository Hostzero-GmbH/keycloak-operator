package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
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

const (
	// MinKeycloakVersionForOrganizations is the minimum version that supports organizations
	MinKeycloakVersionForOrganizations = 26
)

// KeycloakOrganizationReconciler reconciles a KeycloakOrganization object
type KeycloakOrganizationReconciler struct {
	client.Client
	Scheme        *runtime.Scheme
	ClientManager *keycloak.ClientManager
}

// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakorganizations,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakorganizations/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakorganizations/finalizers,verbs=update

// Reconcile handles KeycloakOrganization reconciliation
func (r *KeycloakOrganizationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	startTime := time.Now()
	controllerName := "KeycloakOrganization"

	// Fetch the KeycloakOrganization
	org := &keycloakv1beta1.KeycloakOrganization{}
	if err := r.Get(ctx, req.NamespacedName, org); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		log.Error(err, "unable to fetch KeycloakOrganization")
		RecordReconcile(controllerName, false, time.Since(startTime).Seconds())
		RecordError(controllerName, "fetch_error")
		return ctrl.Result{}, err
	}

	// Defer metrics recording
	defer func() {
		RecordReconcile(controllerName, org.Status.Ready, time.Since(startTime).Seconds())
	}()

	// Handle deletion
	if !org.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(org, FinalizerName) {
			// Delete organization from Keycloak unless preserve annotation is set
			if ShouldPreserveResource(org) {
				log.Info("preserving organization in Keycloak due to annotation", "annotation", PreserveResourceAnnotation)
			} else if err := r.deleteOrganization(ctx, org); !cleanupDone(ctx, controllerName, err) {
				return r.updateStatus(ctx, org, false, DeleteFailedReason, fmt.Sprintf("Failed to delete organization: %v", err), "")
			}

			controllerutil.RemoveFinalizer(org, FinalizerName)
			if err := r.Update(ctx, org); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	// Add finalizer if not present
	if !controllerutil.ContainsFinalizer(org, FinalizerName) {
		controllerutil.AddFinalizer(org, FinalizerName)
		if err := r.Update(ctx, org); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	// Get Keycloak client, realm info, and version
	kc, realmName, keycloakVersion, err := r.getKeycloakClientRealmAndVersion(ctx, org)
	if err != nil {
		RecordError(controllerName, "realm_not_ready")
		return r.updateStatus(ctx, org, false, "RealmNotReady", err.Error(), "")
	}

	// Check Keycloak version - organizations require >= 26
	if err := r.checkKeycloakVersionForOrganizations(keycloakVersion); err != nil {
		RecordError(controllerName, "version_unsupported")
		return r.updateStatus(ctx, org, false, "VersionUnsupported", err.Error(), "")
	}

	// Parse organization definition
	var orgDef keycloak.OrganizationRepresentation
	if err := json.Unmarshal(org.Spec.Definition.Raw, &orgDef); err != nil {
		RecordError(controllerName, "invalid_definition")
		return r.updateStatus(ctx, org, false, "InvalidDefinition", fmt.Sprintf("Failed to parse organization definition: %v", err), "")
	}

	// Resolve the organization name from spec.name.
	orgName, err := resolveIdentifier("name", org.Spec.Name, orgDef.Name)
	if err != nil {
		RecordError(controllerName, "invalid_identifier")
		return r.updateStatus(ctx, org, false, InvalidIdentifierReason, err.Error(), "")
	}
	org.Status.OrganizationName = orgName

	// Send the definition as it is, with the name set, so every field of
	// Keycloak's OrganizationRepresentation reaches Keycloak. The keys Keycloak
	// ignores are taken out of the request and out of the comparison below, and
	// named in the status instead.
	definition, ignoredKeys := stripIgnoredOrganizationKeys(setFieldInDefinition(org.Spec.Definition.Raw, "name", orgName))

	// Check if organization exists by name. Only a listing that succeeded and
	// holds no such name says it does not; the organization is not created on a
	// guess. (The first organization of a realm is an empty listing, not an
	// error.)
	existingOrgs, err := kc.GetOrganizations(ctx, realmName)
	if err != nil {
		RecordError(controllerName, "lookup_error")
		return r.updateStatus(ctx, org, false, LookupFailedReason, fmt.Sprintf("Failed to list organizations: %v", err), "")
	}
	var existingOrg *keycloak.OrganizationRepresentation
	for i := range existingOrgs {
		if existingOrgs[i].Name == orgName {
			existingOrg = &existingOrgs[i]
			break
		}
	}

	var orgID string
	if existingOrg == nil {
		// Organization doesn't exist, create it
		log.Info("creating organization", "name", orgName, "realm", realmName)
		orgID, err = kc.CreateOrganization(ctx, realmName, definition)
		if err != nil {
			log.Error(err, "failed to create organization in Keycloak", "name", orgName, "realm", realmName)
			RecordError(controllerName, "keycloak_api_error")
			return r.updateStatus(ctx, org, false, "CreateFailed", fmt.Sprintf("Failed to create organization: %v", err), "")
		}
		log.Info("organization created successfully", "name", orgName, "id", orgID)
	} else {
		// Skip the PUT when the server already matches the spec.
		orgID = existingOrg.ID

		// Keycloak's PUT replaces what the request leaves out, so an update is
		// only ever sent on top of the current organization. Without it, a
		// description, redirect URL or enabled flag the resource does not
		// declare would be cleared, so a failed read is retried instead.
		currentRaw, fetchErr := kc.GetOrganizationRaw(ctx, realmName, orgID)
		if fetchErr != nil {
			log.Error(fetchErr, "failed to fetch current organization state", "name", orgName, "realm", realmName)
			RecordError(controllerName, "keycloak_api_error")
			return r.updateStatus(ctx, org, false, "GetFailed", fmt.Sprintf("Failed to get organization: %v", fetchErr), orgID)
		}

		driftKeys, driftErr := organizationDriftKeys(definition, currentRaw)
		if driftErr != nil {
			log.Error(driftErr, "failed to compare the organization with Keycloak", "name", orgName, "realm", realmName)
			RecordError(controllerName, "keycloak_api_error")
			return r.updateStatus(ctx, org, false, "GetFailed", fmt.Sprintf("Failed to compare organization: %v", driftErr), orgID)
		}
		if len(driftKeys) > 0 {
			log.Info("updating organization", withDriftKeys(driftKeys, "name", orgName, "realm", realmName)...)

			body := overlayOrganizationDefinition(currentRaw, definition)
			body = mergeIDIntoDefinition(body, &orgID)
			if err := kc.UpdateOrganization(ctx, realmName, orgID, body); err != nil {
				RecordError(controllerName, "keycloak_api_error")
				return r.updateStatus(ctx, org, false, "UpdateFailed", fmt.Sprintf("Failed to update organization: %v", err), orgID)
			}
			log.Info("organization updated successfully", "name", orgName)
		} else {
			log.V(1).Info("organization already in sync, skipping update", "name", orgName)
		}
	}

	// Update status
	org.Status.ResourcePath = fmt.Sprintf("/admin/realms/%s/organizations/%s", realmName, orgID)
	message := "Organization synchronized"
	if len(ignoredKeys) > 0 {
		log.V(1).Info("ignoring definition keys that Keycloak does not take from an organization", "name", orgName, "keys", ignoredKeys)
		message = fmt.Sprintf("Organization synchronized; ignored definition keys: %s", strings.Join(ignoredKeys, ", "))
	}
	return r.updateStatus(ctx, org, true, "Ready", message, orgID)
}

func (r *KeycloakOrganizationReconciler) checkKeycloakVersionForOrganizations(version string) error {
	if version == "" {
		return fmt.Errorf("unable to determine Keycloak version - organizations require Keycloak %d.0.0 or later", MinKeycloakVersionForOrganizations)
	}

	// Parse major version
	cleanVersion := version
	if idx := strings.Index(version, "-"); idx > 0 {
		cleanVersion = version[:idx]
	}

	parts := strings.Split(cleanVersion, ".")
	if len(parts) < 1 {
		return fmt.Errorf("invalid version format: %s", version)
	}

	majorVersion, err := strconv.Atoi(parts[0])
	if err != nil {
		return fmt.Errorf("invalid major version in %s: %w", version, err)
	}

	if majorVersion < MinKeycloakVersionForOrganizations {
		return fmt.Errorf("organizations require Keycloak %d.0.0 or later (detected: %s)", MinKeycloakVersionForOrganizations, version)
	}

	return nil
}

func (r *KeycloakOrganizationReconciler) getKeycloakClientRealmAndVersion(ctx context.Context, org *keycloakv1beta1.KeycloakOrganization) (*keycloak.Client, string, string, error) {
	res, err := ResolveRealm(ctx, r.Client, r.ClientManager, org.Namespace, org.Spec.RealmRef, org.Spec.ClusterRealmRef)
	if err != nil {
		return nil, "", "", err
	}
	res.RecordIn(&org.Status.Instance, &org.Status.Realm)
	return res.Client, res.RealmName, res.Version, nil
}

func (r *KeycloakOrganizationReconciler) deleteOrganization(ctx context.Context, org *keycloakv1beta1.KeycloakOrganization) error {
	if org.Status.OrganizationID == "" {
		return nil // No organization ID stored, nothing to delete
	}

	kc, realmName, _, err := r.getKeycloakClientRealmAndVersion(ctx, org)
	if err != nil {
		return err
	}

	return kc.DeleteOrganization(ctx, realmName, org.Status.OrganizationID)
}

func (r *KeycloakOrganizationReconciler) updateStatus(ctx context.Context, org *keycloakv1beta1.KeycloakOrganization, ready bool, status, message, orgID string) (ctrl.Result, error) {
	org.Status.Ready = ready
	org.Status.Status = status
	org.Status.Message = message
	if orgID != "" {
		org.Status.OrganizationID = orgID
	}

	// Track observed generation to detect spec changes
	if ready {
		org.Status.ObservedGeneration = org.Generation
	}

	org.Status.Conditions = setReadyCondition(org.Status.Conditions, ready, status, message)

	return writeStatusIfChanged(ctx, r.Client, org, ready)
}

// SetupWithManager sets up the controller with the Manager
func (r *KeycloakOrganizationReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).
		For(&keycloakv1beta1.KeycloakOrganization{})
	return watchRealms(b, r.Client,
		func() client.ObjectList { return &keycloakv1beta1.KeycloakOrganizationList{} },
		func(o client.Object) (*keycloakv1beta1.ResourceRef, *keycloakv1beta1.ClusterResourceRef) {
			org := o.(*keycloakv1beta1.KeycloakOrganization)
			return org.Spec.RealmRef, org.Spec.ClusterRealmRef
		},
	).Complete(telemetry.WrapReconciler("KeycloakOrganization", r))
}
