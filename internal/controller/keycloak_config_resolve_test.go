package controller

import (
	"context"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	keycloakv1beta1 "github.com/Hostzero-GmbH/keycloak-operator/api/v1beta1"
	"github.com/Hostzero-GmbH/keycloak-operator/internal/keycloak"
)

// resolveRealmFixtures builds one ready instance of each scope and one ready
// realm of each scope for each instance kind, so every reference combination
// can be resolved.
func resolveRealmFixtures() []client.Object {
	return []client.Object{
		mkSecret("admin", "kc", map[string]string{"username": "admin", "password": "pw"}),
		&keycloakv1beta1.KeycloakInstance{
			ObjectMeta: metav1.ObjectMeta{Name: "kci", Namespace: "kc"},
			Spec: keycloakv1beta1.KeycloakInstanceSpec{
				BaseUrl: "http://kc",
				Auth: keycloakv1beta1.AuthSpec{
					PasswordGrant: &keycloakv1beta1.PasswordGrantSpec{
						SecretRef: keycloakv1beta1.PasswordGrantSecretRefSpec{Name: "admin"},
					},
				},
			},
			Status: keycloakv1beta1.KeycloakInstanceStatus{Ready: true, Version: "26.5.5"},
		},
		&keycloakv1beta1.ClusterKeycloakInstance{
			ObjectMeta: metav1.ObjectMeta{Name: "central"},
			Spec: keycloakv1beta1.ClusterKeycloakInstanceSpec{
				BaseUrl: "http://central-kc",
				Auth: keycloakv1beta1.ClusterAuthSpec{
					PasswordGrant: &keycloakv1beta1.ClusterPasswordGrantSpec{
						SecretRef: keycloakv1beta1.ClusterPasswordGrantSecretRefSpec{Name: "admin", Namespace: "kc"},
					},
				},
			},
			Status: keycloakv1beta1.ClusterKeycloakInstanceStatus{Ready: true, Version: "26.6.0"},
		},
		&keycloakv1beta1.KeycloakRealm{
			ObjectMeta: metav1.ObjectMeta{Name: "realm-ns-instance", Namespace: "kc"},
			Spec: keycloakv1beta1.KeycloakRealmSpec{
				InstanceRef: &keycloakv1beta1.ResourceRef{Name: "kci"},
			},
			Status: keycloakv1beta1.KeycloakRealmStatus{Ready: true, RealmName: "demo1"},
		},
		// The combination from issue #135: a namespaced realm bound to a
		// ClusterKeycloakInstance.
		&keycloakv1beta1.KeycloakRealm{
			ObjectMeta: metav1.ObjectMeta{Name: "realm-cluster-instance", Namespace: "demo"},
			Spec: keycloakv1beta1.KeycloakRealmSpec{
				ClusterInstanceRef: &keycloakv1beta1.ClusterResourceRef{Name: "central"},
			},
			Status: keycloakv1beta1.KeycloakRealmStatus{Ready: true, RealmName: "demo2"},
		},
		&keycloakv1beta1.KeycloakRealm{
			ObjectMeta: metav1.ObjectMeta{Name: "realm-not-ready", Namespace: "demo"},
			Spec: keycloakv1beta1.KeycloakRealmSpec{
				ClusterInstanceRef: &keycloakv1beta1.ClusterResourceRef{Name: "central"},
			},
		},
		&keycloakv1beta1.ClusterKeycloakRealm{
			ObjectMeta: metav1.ObjectMeta{Name: "crealm-ns-instance"},
			Spec: keycloakv1beta1.ClusterKeycloakRealmSpec{
				InstanceRef: &keycloakv1beta1.NamespacedRef{Name: "kci", Namespace: "kc"},
			},
			Status: keycloakv1beta1.ClusterKeycloakRealmStatus{Ready: true, RealmName: "demo3"},
		},
		&keycloakv1beta1.ClusterKeycloakRealm{
			ObjectMeta: metav1.ObjectMeta{Name: "crealm-cluster-instance"},
			Spec: keycloakv1beta1.ClusterKeycloakRealmSpec{
				ClusterInstanceRef: &keycloakv1beta1.ClusterResourceRef{Name: "central"},
			},
			Status: keycloakv1beta1.ClusterKeycloakRealmStatus{Ready: true, RealmName: "demo4"},
		},
		&keycloakv1beta1.ClusterKeycloakRealm{
			ObjectMeta: metav1.ObjectMeta{Name: "crealm-restricted"},
			Spec: keycloakv1beta1.ClusterKeycloakRealmSpec{
				ClusterInstanceRef: &keycloakv1beta1.ClusterResourceRef{Name: "central"},
				AllowedNamespaces:  &[]string{"team-a"},
			},
			Status: keycloakv1beta1.ClusterKeycloakRealmStatus{Ready: true, RealmName: "demo5"},
		},
		&keycloakv1beta1.ClusterKeycloakRealm{
			ObjectMeta: metav1.ObjectMeta{Name: "crealm-closed"},
			Spec: keycloakv1beta1.ClusterKeycloakRealmSpec{
				ClusterInstanceRef: &keycloakv1beta1.ClusterResourceRef{Name: "central"},
				AllowedNamespaces:  &[]string{},
			},
			Status: keycloakv1beta1.ClusterKeycloakRealmStatus{Ready: true, RealmName: "demo6"},
		},
		// A cluster instance that only team-a may bind namespaced realms to,
		// with one realm in an allowed and one in a disallowed namespace. The
		// cluster realm on it is not restricted by the instance's list.
		&keycloakv1beta1.ClusterKeycloakInstance{
			ObjectMeta: metav1.ObjectMeta{Name: "restricted"},
			Spec: keycloakv1beta1.ClusterKeycloakInstanceSpec{
				BaseUrl: "http://restricted-kc",
				Auth: keycloakv1beta1.ClusterAuthSpec{
					PasswordGrant: &keycloakv1beta1.ClusterPasswordGrantSpec{
						SecretRef: keycloakv1beta1.ClusterPasswordGrantSecretRefSpec{Name: "admin", Namespace: "kc"},
					},
				},
				AllowedNamespaces: &[]string{"team-a"},
			},
			Status: keycloakv1beta1.ClusterKeycloakInstanceStatus{Ready: true, Version: "26.6.0"},
		},
		&keycloakv1beta1.KeycloakRealm{
			ObjectMeta: metav1.ObjectMeta{Name: "realm-restricted-instance", Namespace: "team-a"},
			Spec: keycloakv1beta1.KeycloakRealmSpec{
				ClusterInstanceRef: &keycloakv1beta1.ClusterResourceRef{Name: "restricted"},
			},
			Status: keycloakv1beta1.KeycloakRealmStatus{Ready: true, RealmName: "demo7"},
		},
		// Still Ready from before the allow-list was tightened.
		&keycloakv1beta1.KeycloakRealm{
			ObjectMeta: metav1.ObjectMeta{Name: "realm-restricted-instance", Namespace: "team-b"},
			Spec: keycloakv1beta1.KeycloakRealmSpec{
				ClusterInstanceRef: &keycloakv1beta1.ClusterResourceRef{Name: "restricted"},
			},
			Status: keycloakv1beta1.KeycloakRealmStatus{Ready: true, RealmName: "demo8"},
		},
		&keycloakv1beta1.ClusterKeycloakRealm{
			ObjectMeta: metav1.ObjectMeta{Name: "crealm-restricted-instance"},
			Spec: keycloakv1beta1.ClusterKeycloakRealmSpec{
				ClusterInstanceRef: &keycloakv1beta1.ClusterResourceRef{Name: "restricted"},
			},
			Status: keycloakv1beta1.ClusterKeycloakRealmStatus{Ready: true, RealmName: "demo9"},
		},
	}
}

func TestResolveRealm(t *testing.T) {
	cases := []struct {
		name             string
		namespace        string
		realmRef         *keycloakv1beta1.ResourceRef
		clusterRealmRef  *keycloakv1beta1.ClusterResourceRef
		wantRealmName    string
		wantVersion      string
		wantClusterRealm bool
		// wantStatusRealm and wantStatusInstance are the forms reported in a
		// resource's status; they are checked when set.
		wantStatusRealm    keycloakv1beta1.RealmRef
		wantStatusInstance keycloakv1beta1.InstanceRef
		wantErr            string
	}{
		{
			name:               "realmRef with instanceRef",
			wantStatusRealm:    keycloakv1beta1.RealmRef{RealmRef: "kc/realm-ns-instance"},
			wantStatusInstance: keycloakv1beta1.InstanceRef{InstanceRef: "kc/kci"},
			namespace:          "kc",
			realmRef:           &keycloakv1beta1.ResourceRef{Name: "realm-ns-instance"},
			wantRealmName:      "demo1",
			wantVersion:        "26.5.5",
		},
		{
			// Regression for issue #135.
			name:               "realmRef with clusterInstanceRef",
			wantStatusRealm:    keycloakv1beta1.RealmRef{RealmRef: "demo/realm-cluster-instance"},
			wantStatusInstance: keycloakv1beta1.InstanceRef{ClusterInstanceRef: "central"},
			namespace:          "demo",
			realmRef:           &keycloakv1beta1.ResourceRef{Name: "realm-cluster-instance"},
			wantRealmName:      "demo2",
			wantVersion:        "26.6.0",
		},
		{
			name:               "clusterRealmRef with instanceRef",
			wantStatusRealm:    keycloakv1beta1.RealmRef{ClusterRealmRef: "crealm-ns-instance"},
			wantStatusInstance: keycloakv1beta1.InstanceRef{InstanceRef: "kc/kci"},
			clusterRealmRef:    &keycloakv1beta1.ClusterResourceRef{Name: "crealm-ns-instance"},
			wantRealmName:      "demo3",
			wantVersion:        "26.5.5",
			wantClusterRealm:   true,
		},
		{
			name:               "clusterRealmRef with clusterInstanceRef",
			wantStatusRealm:    keycloakv1beta1.RealmRef{ClusterRealmRef: "crealm-cluster-instance"},
			wantStatusInstance: keycloakv1beta1.InstanceRef{ClusterInstanceRef: "central"},
			clusterRealmRef:    &keycloakv1beta1.ClusterResourceRef{Name: "crealm-cluster-instance"},
			wantRealmName:      "demo4",
			wantVersion:        "26.6.0",
			wantClusterRealm:   true,
		},
		{
			name:             "clusterRealmRef from an allowed namespace",
			namespace:        "team-a",
			clusterRealmRef:  &keycloakv1beta1.ClusterResourceRef{Name: "crealm-restricted"},
			wantRealmName:    "demo5",
			wantVersion:      "26.6.0",
			wantClusterRealm: true,
		},
		{
			name:            "clusterRealmRef from a namespace that is not allowed",
			namespace:       "team-b",
			clusterRealmRef: &keycloakv1beta1.ClusterResourceRef{Name: "crealm-restricted"},
			wantErr:         "namespace team-b is not allowed to reference ClusterKeycloakRealm crealm-restricted",
		},
		{
			name:            "clusterRealmRef with an empty allow-list",
			namespace:       "team-a",
			clusterRealmRef: &keycloakv1beta1.ClusterResourceRef{Name: "crealm-closed"},
			wantErr:         "namespace team-a is not allowed to reference ClusterKeycloakRealm crealm-closed",
		},
		{
			name:          "realmRef on a restricted cluster instance from an allowed namespace",
			namespace:     "team-a",
			realmRef:      &keycloakv1beta1.ResourceRef{Name: "realm-restricted-instance"},
			wantRealmName: "demo7",
			wantVersion:   "26.6.0",
		},
		{
			name:      "realmRef on a restricted cluster instance from a namespace that is not allowed",
			namespace: "team-b",
			realmRef:  &keycloakv1beta1.ResourceRef{Name: "realm-restricted-instance"},
			wantErr:   "namespace team-b is not allowed to reference ClusterKeycloakInstance restricted",
		},
		{
			// The instance's list restricts namespaced realms only.
			name:             "clusterRealmRef on a restricted cluster instance",
			namespace:        "team-b",
			clusterRealmRef:  &keycloakv1beta1.ClusterResourceRef{Name: "crealm-restricted-instance"},
			wantRealmName:    "demo9",
			wantVersion:      "26.6.0",
			wantClusterRealm: true,
		},
		{
			name:      "no refs",
			namespace: "demo",
			wantErr:   "either realmRef or clusterRealmRef must be specified",
		},
		{
			name:      "realm not ready",
			namespace: "demo",
			realmRef:  &keycloakv1beta1.ResourceRef{Name: "realm-not-ready"},
			wantErr:   "is not ready",
		},
		{
			name:      "realm not found",
			namespace: "demo",
			realmRef:  &keycloakv1beta1.ResourceRef{Name: "missing"},
			wantErr:   "KeycloakRealm demo/missing not found",
		},
		{
			name:            "cluster realm not found",
			clusterRealmRef: &keycloakv1beta1.ClusterResourceRef{Name: "missing"},
			wantErr:         "ClusterKeycloakRealm missing not found",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newAuthTestClient(t, resolveRealmFixtures()...)
			cm := keycloak.NewClientManager(logr.Discard())

			res, err := ResolveRealm(context.Background(), c, cm, tc.namespace, tc.realmRef, tc.clusterRealmRef)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got error %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantStatusRealm != (keycloakv1beta1.RealmRef{}) {
				var gotInstance *keycloakv1beta1.InstanceRef
				var gotRealm *keycloakv1beta1.RealmRef
				res.RecordIn(&gotInstance, &gotRealm)
				if *gotRealm != tc.wantStatusRealm {
					t.Errorf("status realm = %+v, want %+v", *gotRealm, tc.wantStatusRealm)
				}
				if *gotInstance != tc.wantStatusInstance {
					t.Errorf("status instance = %+v, want %+v", *gotInstance, tc.wantStatusInstance)
				}
			}
			if res.Client == nil {
				t.Error("resolution returned nil Keycloak client")
			}
			if res.RealmName != tc.wantRealmName {
				t.Errorf("realm name: got %q, want %q", res.RealmName, tc.wantRealmName)
			}
			if res.Version != tc.wantVersion {
				t.Errorf("version: got %q, want %q", res.Version, tc.wantVersion)
			}
			if tc.wantClusterRealm {
				if res.ClusterRealm == nil || res.Realm != nil {
					t.Errorf("expected only ClusterRealm to be set, got Realm=%v ClusterRealm=%v", res.Realm, res.ClusterRealm)
				}
			} else {
				if res.Realm == nil || res.ClusterRealm != nil {
					t.Errorf("expected only Realm to be set, got Realm=%v ClusterRealm=%v", res.Realm, res.ClusterRealm)
				}
			}
		})
	}
}

// The KeycloakRealm controller resolves its instance itself, so it has to
// apply the cluster instance's allow-list too.
func TestKeycloakRealmGetKeycloakClient_AllowedNamespaces(t *testing.T) {
	c := newAuthTestClient(t, resolveRealmFixtures()...)
	r := &KeycloakRealmReconciler{Client: c, ClientManager: keycloak.NewClientManager(logr.Discard())}

	for namespace, wantErr := range map[string]string{
		"team-a": "",
		"team-b": "namespace team-b is not allowed to reference ClusterKeycloakInstance restricted",
	} {
		realm := &keycloakv1beta1.KeycloakRealm{}
		key := client.ObjectKey{Name: "realm-restricted-instance", Namespace: namespace}
		if err := c.Get(context.Background(), key, realm); err != nil {
			t.Fatalf("get realm: %v", err)
		}
		kc, _, err := r.getKeycloakClient(context.Background(), realm)
		switch {
		case wantErr == "" && (err != nil || kc == nil):
			t.Errorf("%s: got client %v, error %v; want a client", namespace, kc, err)
		case wantErr != "" && (err == nil || !strings.Contains(err.Error(), wantErr)):
			t.Errorf("%s: got error %v, want it to contain %q", namespace, err, wantErr)
		}
	}
}
