package controller

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	keycloakv1beta1 "github.com/Hostzero-GmbH/keycloak-operator/api/v1beta1"
)

func TestWarnDeprecatedField_OncePerGeneration(t *testing.T) {
	ctx := context.Background()
	obj := &keycloakv1beta1.KeycloakUserCredential{
		ObjectMeta: metav1.ObjectMeta{Name: "cred", Namespace: "ns", UID: "warn-once-uid", Generation: 1},
	}

	if !warnDeprecatedField(ctx, obj, "spec.old", "spec.new") {
		t.Fatal("first use should log")
	}
	if warnDeprecatedField(ctx, obj, "spec.old", "spec.new") {
		t.Error("same generation should not log again")
	}
	if !warnDeprecatedField(ctx, obj, "spec.other", "spec.new") {
		t.Error("another field on the same object should log")
	}

	obj.Generation = 2
	if !warnDeprecatedField(ctx, obj, "spec.old", "spec.new") {
		t.Error("a new generation should log again")
	}
}
