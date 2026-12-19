package controller

import (
	"context"
	"errors"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/Hostzero-GmbH/keycloak-operator/internal/keycloak"
)

// DeleteFailedReason is the status reason when the object could not be deleted
// in Keycloak. The finalizer stays and the deletion is retried.
const DeleteFailedReason = "DeleteFailed"

// cleanupDone reports whether the finalizer of a resource that is being deleted
// can be removed, given the error its deletion in Keycloak returned:
//
//   - no error, or Keycloak no longer has the object: done.
//   - something needed to reach Keycloak (the realm, the instance, its
//     credentials Secret or another referenced object) is gone from Kubernetes:
//     also done, because waiting would block the deletion of a namespace for
//     good. The object may stay behind in Keycloak, so this is logged and
//     counted.
//   - spec.allowedNamespaces rejects the reference: handled the same way. The
//     operator must not touch the object on behalf of that namespace.
//   - anything else: not done. The object may still exist, and this resource is
//     the only record of it.
func cleanupDone(ctx context.Context, controllerName string, err error) bool {
	switch {
	case err == nil || keycloak.IsNotFound(err):
		return true
	case apierrors.IsNotFound(err) || errors.Is(err, errNotAllowed):
		RecordError(controllerName, "cleanup_skipped")
		log.FromContext(ctx).Error(err, "cannot clean up in Keycloak, the object may be left behind there")
		return true
	default:
		RecordError(controllerName, "delete_error")
		log.FromContext(ctx).Error(err, "failed to delete from Keycloak, will retry")
		return false
	}
}
