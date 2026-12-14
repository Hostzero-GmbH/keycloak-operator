package e2e

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"

	keycloakv1beta1 "github.com/Hostzero-GmbH/keycloak-operator/api/v1beta1"
	"github.com/Hostzero-GmbH/keycloak-operator/internal/controller"
	"github.com/Hostzero-GmbH/keycloak-operator/internal/keycloak"
)

// TestKeycloakRealmLocalizationE2E covers the realm overrides of #202: Keycloak
// imports localizationTexts only when it creates a realm, so they are managed
// per locale through /admin/realms/{realm}/localization/{locale}.
func TestKeycloakRealmLocalizationE2E(t *testing.T) {
	skipIfNoCluster(t)
	skipIfNoKeycloakAccess(t)

	instanceName, _ := getOrCreateInstance(t)
	realmName := createTestRealm(t, instanceName, "localization")
	kc := getInternalKeycloakClient(t)

	t.Run("CreateUpdateAndRemoveKeys", func(t *testing.T) {
		rl := newRealmLocalization(realmName, "de", map[string]string{
			"hello": "Welt",
			"bye":   "Tschüss",
		})
		require.NoError(t, k8sClient.Create(ctx, rl))
		t.Cleanup(func() { k8sClient.Delete(ctx, rl) })

		ready := waitForRealmLocalizationReady(t, rl.Name, rl.Namespace)
		require.Equal(t, "de", ready.Status.Locale)
		require.Equal(t, fmt.Sprintf("/admin/realms/%s/localization/de", realmName), ready.Status.ResourcePath)
		requireLocalizationTexts(t, kc, realmName, "de", map[string]string{"hello": "Welt", "bye": "Tschüss"})

		// Change one key, drop one, add one: Keycloak must end up with
		// exactly the declared set.
		ready.Spec.Texts = map[string]string{"hello": "Hallo", "new": "Neu"}
		require.NoError(t, k8sClient.Update(ctx, ready))
		requireLocalizationTexts(t, kc, realmName, "de", map[string]string{"hello": "Hallo", "new": "Neu"})
	})

	t.Run("InSyncSkipsUpdate", func(t *testing.T) {
		rl := newRealmLocalization(realmName, "nl", map[string]string{"hello": "Hallo wereld"})
		require.NoError(t, k8sClient.Create(ctx, rl))
		t.Cleanup(func() { k8sClient.Delete(ctx, rl) })

		ready := waitForRealmLocalizationReady(t, rl.Name, rl.Namespace)
		requireLocalizationTexts(t, kc, realmName, "nl", map[string]string{"hello": "Hallo wereld"})

		// Every write produces a Keycloak admin event, so an in-sync
		// resource must not write at all.
		since := time.Now().UTC()
		bumpReconcile(t, ready)
		assertOperatorLogged(t, since, "realm localization already in sync, skipping update", "locale", "nl")
	})

	t.Run("AdoptionRemovesUndeclaredKeys", func(t *testing.T) {
		// Overrides set by hand before the resource exists.
		require.NoError(t, kc.UpdateRealmLocalizationTexts(ctx, realmName, "fr", map[string]string{
			"stale": "vieux",
			"keep":  "ancien",
		}))
		requireLocalizationTexts(t, kc, realmName, "fr", map[string]string{"stale": "vieux", "keep": "ancien"})

		rl := newRealmLocalization(realmName, "fr", map[string]string{"keep": "nouveau"})
		require.NoError(t, k8sClient.Create(ctx, rl))
		t.Cleanup(func() { k8sClient.Delete(ctx, rl) })

		waitForRealmLocalizationReady(t, rl.Name, rl.Namespace)
		requireLocalizationTexts(t, kc, realmName, "fr", map[string]string{"keep": "nouveau"})
	})

	// Removing a key puts it in the URL, percent-encoded. Each key here needs
	// encoding or is decoded specially by some HTTP stacks; Keycloak must
	// delete exactly that key and nothing else. The suite runs once per
	// supported Keycloak version, so this pins the behaviour for each of them.
	t.Run("RemovesKeysThatNeedEncoding", func(t *testing.T) {
		oddKeys := []string{
			"two words", "a;b", "a;b=c", "100%", "a%2Fb", "why?", "a#b", "a:b",
			"a+b", "a&b=c", "${placeholder}", `a\b`, "größe", "日本語", "...", "a..b",
		}
		// Neighbours that a truncated or wrongly decoded key would hit instead.
		kept := map[string]string{
			"keep": "bleibt", "two": "2", "a": "a", "a b": "space", "100": "hundred",
			"why": "why", "placeholder": "p", "a/b": "slash",
		}
		texts := map[string]string{}
		for key, text := range kept {
			texts[key] = text
		}
		for _, key := range oddKeys {
			texts[key] = "x"
		}

		rl := newRealmLocalization(realmName, "it", texts)
		require.NoError(t, k8sClient.Create(ctx, rl))
		t.Cleanup(func() { _ = k8sClient.Delete(ctx, rl) })
		t.Cleanup(func() { _ = kc.DeleteRealmLocalizationTexts(ctx, realmName, "it") })

		ready := waitForRealmLocalizationReady(t, rl.Name, rl.Namespace)
		requireLocalizationTexts(t, kc, realmName, "it", texts)

		// Remove one key per reconcile, so a failure names the key.
		for _, key := range oddKeys {
			delete(texts, key)
			ready.Spec.Texts = texts
			require.NoError(t, k8sClient.Update(ctx, ready), "key %q", key)
			ready = waitForRealmLocalizationReady(t, rl.Name, rl.Namespace)
			requireLocalizationTexts(t, kc, realmName, "it", texts)
		}
		requireLocalizationTexts(t, kc, realmName, "it", kept)
	})

	// A key with a "/" is not removed through /localization/{locale}/{key}:
	// whether its encoded form reaches Keycloak intact depends on what sits in
	// front of it. The controller writes nothing and reports it.
	t.Run("UnremovableKeyIsReported", func(t *testing.T) {
		rl := newRealmLocalization(realmName, "pl", map[string]string{
			"a/b":  "ukośnik",
			"keep": "zostaje",
		})
		require.NoError(t, k8sClient.Create(ctx, rl))
		t.Cleanup(func() { _ = k8sClient.Delete(ctx, rl) })
		t.Cleanup(func() { _ = kc.DeleteRealmLocalizationTexts(ctx, realmName, "pl") })

		ready := waitForRealmLocalizationReady(t, rl.Name, rl.Namespace)
		requireLocalizationTexts(t, kc, realmName, "pl", map[string]string{"a/b": "ukośnik", "keep": "zostaje"})

		ready.Spec.Texts = map[string]string{"keep": "zmienione"}
		require.NoError(t, k8sClient.Update(ctx, ready))

		updated := &keycloakv1beta1.KeycloakRealmLocalization{}
		require.NoError(t, wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			if err := k8sClient.Get(ctx, types.NamespacedName{Name: rl.Name, Namespace: rl.Namespace}, updated); err != nil {
				return false, nil
			}
			return updated.Status.Status == "UnremovableKey", nil
		}), "removing a key with a slash should be reported")
		require.False(t, updated.Status.Ready)
		require.Contains(t, updated.Status.Message, `a/b`)
		// Nothing was written, not even the changed key.
		requireLocalizationTexts(t, kc, realmName, "pl", map[string]string{"a/b": "ukośnik", "keep": "zostaje"})
	})

	t.Run("DeleteRemovesOverrides", func(t *testing.T) {
		rl := newRealmLocalization(realmName, "es", map[string]string{"hello": "Hola"})
		require.NoError(t, k8sClient.Create(ctx, rl))
		t.Cleanup(func() { _ = k8sClient.Delete(ctx, rl) })
		waitForRealmLocalizationReady(t, rl.Name, rl.Namespace)
		requireLocalizationTexts(t, kc, realmName, "es", map[string]string{"hello": "Hola"})

		require.NoError(t, k8sClient.Delete(ctx, rl))
		waitForRealmLocalizationGone(t, rl.Name, rl.Namespace)
		requireLocalizationTexts(t, kc, realmName, "es", map[string]string{})

		locales, err := kc.GetRealmLocalizationLocales(ctx, realmName)
		require.NoError(t, err)
		require.NotContains(t, locales, "es")
	})

	t.Run("PreserveAnnotationKeepsOverrides", func(t *testing.T) {
		rl := newRealmLocalization(realmName, "it", map[string]string{"hello": "Ciao"})
		rl.Annotations = map[string]string{controller.PreserveResourceAnnotation: "true"}
		require.NoError(t, k8sClient.Create(ctx, rl))
		t.Cleanup(func() { _ = k8sClient.Delete(ctx, rl) })
		// The preserved overrides outlive the resource; remove them so the
		// test realm is left as it was.
		t.Cleanup(func() { _ = kc.DeleteRealmLocalizationTexts(ctx, realmName, "it") })
		waitForRealmLocalizationReady(t, rl.Name, rl.Namespace)

		require.NoError(t, k8sClient.Delete(ctx, rl))
		waitForRealmLocalizationGone(t, rl.Name, rl.Namespace)

		texts, err := kc.GetRealmLocalizationTexts(ctx, realmName, "it")
		require.NoError(t, err)
		require.Equal(t, map[string]string{"hello": "Ciao"}, texts, "preserved overrides must stay in Keycloak")
	})

	// Before #202 a realm declaring localizationTexts re-PUT on every
	// reconcile while the texts never reached an existing realm. The realm
	// now refuses the key and points at the new kind.
	t.Run("RealmRejectsLocalizationTexts", func(t *testing.T) {
		name := fmt.Sprintf("test-realm-l10n-reject-%d", time.Now().UnixNano())
		realm := &keycloakv1beta1.KeycloakRealm{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			Spec: keycloakv1beta1.KeycloakRealmSpec{
				InstanceRef: &keycloakv1beta1.ResourceRef{Name: instanceName},
				RealmName:   strPtr(name),
				Definition: rawJSON(`{
					"enabled": true,
					"localizationTexts": {"de": {"hello": "Welt"}}
				}`),
			},
		}
		require.NoError(t, k8sClient.Create(ctx, realm))
		t.Cleanup(func() { k8sClient.Delete(ctx, realm) })

		updated := &keycloakv1beta1.KeycloakRealm{}
		require.NoError(t, wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
			if err := k8sClient.Get(ctx, types.NamespacedName{Name: realm.Name, Namespace: realm.Namespace}, updated); err != nil {
				return false, nil
			}
			return updated.Status.Status == "UnsupportedDefinitionField", nil
		}), "realm with localizationTexts should be rejected")
		require.False(t, updated.Status.Ready)
		require.Contains(t, updated.Status.Message, "KeycloakRealmLocalization")
	})
}

func newRealmLocalization(realmName, locale string, texts map[string]string) *keycloakv1beta1.KeycloakRealmLocalization {
	return &keycloakv1beta1.KeycloakRealmLocalization{
		ObjectMeta: metav1.ObjectMeta{
			Name:      fmt.Sprintf("l10n-%s-%d", locale, time.Now().UnixNano()),
			Namespace: testNamespace,
		},
		Spec: keycloakv1beta1.KeycloakRealmLocalizationSpec{
			RealmRef: &keycloakv1beta1.ResourceRef{Name: realmName},
			Locale:   strPtr(locale),
			Texts:    texts,
		},
	}
}

// waitForRealmLocalizationReady waits for a KeycloakRealmLocalization to reach
// Ready status for its current generation and returns it.
func waitForRealmLocalizationReady(t *testing.T, name, namespace string) *keycloakv1beta1.KeycloakRealmLocalization {
	t.Helper()
	updated := &keycloakv1beta1.KeycloakRealmLocalization{}
	err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, updated); err != nil {
			return false, nil
		}
		return updated.Status.Ready && updated.Status.ObservedGeneration == updated.Generation, nil
	})
	require.NoError(t, err, "KeycloakRealmLocalization %s/%s did not become ready", namespace, name)
	return updated
}

// waitForRealmLocalizationGone waits until the finalizer has run and the
// resource no longer exists.
func waitForRealmLocalizationGone(t *testing.T, name, namespace string) {
	t.Helper()
	err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		err := k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, &keycloakv1beta1.KeycloakRealmLocalization{})
		return errors.IsNotFound(err), nil
	})
	require.NoError(t, err, "KeycloakRealmLocalization %s/%s was not deleted", namespace, name)
}

// requireLocalizationTexts polls Keycloak until the locale holds exactly want.
func requireLocalizationTexts(t *testing.T, kc *keycloak.Client, realmName, locale string, want map[string]string) {
	t.Helper()
	var got map[string]string
	err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		texts, err := kc.GetRealmLocalizationTexts(ctx, realmName, locale)
		if err != nil {
			return false, nil
		}
		got = texts
		return reflect.DeepEqual(texts, want), nil
	})
	require.NoError(t, err, "realm %s locale %s: got %v, want %v", realmName, locale, got, want)
}
