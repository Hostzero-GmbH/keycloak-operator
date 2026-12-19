package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	keycloakv1beta1 "github.com/Hostzero-GmbH/keycloak-operator/api/v1beta1"
)

// cleanupKeycloak stands in for a Keycloak that holds the objects in gets. A
// GET for anything else answers 404 and every other request succeeds, unless
// outage is set: then every admin request answers 503.
type cleanupKeycloak struct {
	outage  bool
	gets    map[string]string
	deletes []string
}

func (f *cleanupKeycloak) handler() http.Handler {
	mux := http.NewServeMux()
	handleToken(mux)
	mux.HandleFunc("/admin/", func(w http.ResponseWriter, r *http.Request) {
		if f.outage {
			http.Error(w, "no available server", http.StatusServiceUnavailable)
			return
		}
		if r.Method == http.MethodDelete {
			f.deletes = append(f.deletes, r.URL.Path)
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		body, ok := f.gets[r.URL.Path]
		if !ok {
			http.Error(w, `{"error":"Could not find object"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	})
	return mux
}

type cleanupCase struct {
	name string
	// object is a resource that synchronized before; parents are what it hangs
	// off.
	object  client.Object
	parents []client.Object
	newR    func(h *reconcileHarness) reconcile.Reconciler
	// gets are the lookups the deletion makes, deletes the path it deletes.
	gets    map[string]string
	deletes string
}

// cleanupCases returns every kind that deletes something in Keycloak, except
// ClusterKeycloakRealm: the harness only reconciles namespaced resources.
func cleanupCases(t *testing.T) []cleanupCase {
	t.Helper()
	realmRef := &keycloakv1beta1.ResourceRef{Name: "realm"}

	// status is what the last successful synchronization recorded, and gets and
	// deletes what the deletion then asks Keycloak for.
	extra := map[string]struct {
		status  string
		gets    map[string]string
		deletes string
	}{
		"realm": {deletes: "/admin/realms/my-realm"},
		"client": {
			gets:    map[string]string{realmAdmin + "/clients": `[{"id":"id-1","clientId":"my-app"}]`},
			deletes: realmAdmin + "/clients/id-1",
		},
		"realm role":               {status: `{"roleName":"viewer"}`, deletes: realmAdmin + "/roles/viewer"},
		"user":                     {status: `{"userID":"id-1"}`, deletes: realmAdmin + "/users/id-1"},
		"identity provider":        {deletes: realmAdmin + "/identity-provider/instances/github"},
		"identity provider mapper": {status: `{"mapperID":"id-1"}`, deletes: realmAdmin + "/identity-provider/instances/github/mappers/id-1"},
		"required action":          {deletes: realmAdmin + "/authentication/required-actions/my-action"},
		"client scope": {
			gets:    map[string]string{realmAdmin + "/client-scopes": `[{"id":"id-1","name":"groups-scope"}]`},
			deletes: realmAdmin + "/client-scopes/id-1",
		},
		"group": {status: `{"groupID":"id-1"}`, deletes: realmAdmin + "/groups/id-1"},
		"protocol mapper": {
			status:  `{"mapperID":"id-1","parentType":"clientScope","parentID":"` + fakeMapperScopeID + `"}`,
			deletes: realmAdmin + "/client-scopes/" + fakeMapperScopeID + "/protocol-mappers/models/id-1",
		},
		"organization": {status: `{"organizationID":"id-1"}`, deletes: realmAdmin + "/organizations/id-1"},
	}

	var cases []cleanupCase
	for _, lc := range lookupCases() {
		e, ok := extra[lc.name]
		require.True(t, ok, "no cleanup expectation for %s", lc.name)
		tc := cleanupCase{name: lc.name, object: lc.object(), newR: lc.newR, gets: e.gets, deletes: e.deletes}
		if lc.parents != nil {
			tc.parents = lc.parents()
		}
		if e.status != "" {
			require.NoError(t, json.Unmarshal([]byte(`{"status":`+e.status+`}`), tc.object))
		}
		cases = append(cases, tc)
	}

	return append(cases,
		cleanupCase{
			name: "authentication flow",
			object: &keycloakv1beta1.KeycloakAuthenticationFlow{
				ObjectMeta: withFinalizer(metav1.ObjectMeta{Name: "my-flow"}),
				Spec:       keycloakv1beta1.KeycloakAuthenticationFlowSpec{RealmRef: realmRef, Alias: "my-flow", ProviderId: "basic-flow"},
				Status:     keycloakv1beta1.KeycloakAuthenticationFlowStatus{FlowID: "id-1"},
			},
			newR: func(h *reconcileHarness) reconcile.Reconciler {
				return &KeycloakAuthenticationFlowReconciler{Client: h.client, Scheme: h.client.Scheme(), ClientManager: h.manager}
			},
			deletes: realmAdmin + "/authentication/flows/id-1",
		},
		cleanupCase{
			name: "component",
			object: &keycloakv1beta1.KeycloakComponent{
				ObjectMeta: withFinalizer(metav1.ObjectMeta{Name: "my-ldap"}),
				Spec: keycloakv1beta1.KeycloakComponentSpec{
					RealmRef: realmRef, Name: strPtr("my-ldap"),
					Definition: runtime.RawExtension{Raw: []byte(`{"providerType":"org.keycloak.storage.UserStorageProvider","providerId":"ldap"}`)},
				},
				Status: keycloakv1beta1.KeycloakComponentStatus{ComponentID: "id-1"},
			},
			newR: func(h *reconcileHarness) reconcile.Reconciler {
				return &KeycloakComponentReconciler{Client: h.client, Scheme: h.client.Scheme(), ClientManager: h.manager}
			},
			deletes: realmAdmin + "/components/id-1",
		},
		cleanupCase{
			name: "realm localization",
			object: &keycloakv1beta1.KeycloakRealmLocalization{
				ObjectMeta: withFinalizer(metav1.ObjectMeta{Name: "german"}),
				Spec:       keycloakv1beta1.KeycloakRealmLocalizationSpec{RealmRef: realmRef, Locale: strPtr("de")},
				Status:     keycloakv1beta1.KeycloakRealmLocalizationStatus{ResourcePath: realmAdmin + "/localization/de"},
			},
			newR: func(h *reconcileHarness) reconcile.Reconciler {
				return &KeycloakRealmLocalizationReconciler{Client: h.client, Scheme: h.client.Scheme(), ClientManager: h.manager}
			},
			deletes: realmAdmin + "/localization/de",
		},
		cleanupCase{
			name: "role mapping",
			object: &keycloakv1beta1.KeycloakRoleMapping{
				ObjectMeta: withFinalizer(metav1.ObjectMeta{Name: "alice-viewer"}),
				Spec: keycloakv1beta1.KeycloakRoleMappingSpec{
					Subject: keycloakv1beta1.RoleMappingSubject{UserRef: &keycloakv1beta1.ResourceRef{Name: "alice"}},
					Role:    &keycloakv1beta1.RoleDefinition{Name: "viewer"},
				},
			},
			parents: []client.Object{&keycloakv1beta1.KeycloakUser{
				ObjectMeta: metav1.ObjectMeta{Name: "alice", Namespace: reconcileNamespace},
				Spec:       keycloakv1beta1.KeycloakUserSpec{RealmRef: realmRef, Username: strPtr("alice")},
				Status:     keycloakv1beta1.KeycloakUserStatus{Ready: true, UserID: "alice-id"},
			}},
			newR: func(h *reconcileHarness) reconcile.Reconciler {
				return &KeycloakRoleMappingReconciler{Client: h.client, Scheme: h.client.Scheme(), ClientManager: h.manager}
			},
			gets:    map[string]string{realmAdmin + "/roles/viewer": `{"id":"role-id","name":"viewer"}`},
			deletes: realmAdmin + "/users/alice-id/role-mappings/realm",
		},
	)
}

func (tc cleanupCase) harness(t *testing.T, fakeKC *cleanupKeycloak) *reconcileHarness {
	t.Helper()
	fakeKC.gets = tc.gets
	return newReconcileHarness(t, fakeKC.handler(), append([]client.Object{tc.object}, tc.parents...)...)
}

func (tc cleanupCase) exists(t *testing.T, h *reconcileHarness) bool {
	t.Helper()
	obj, ok := tc.object.DeepCopyObject().(client.Object)
	require.True(t, ok)
	err := h.client.Get(context.Background(), client.ObjectKeyFromObject(obj), obj)
	if apierrors.IsNotFound(err) {
		return false
	}
	require.NoError(t, err)
	return true
}

// TestReconcile_FailedDeleteKeepsFinalizer pins that a resource outlives a
// Keycloak outage. A reconcile that fails before the deletion must not lose the
// ID the deletion needs, the failed deletion keeps the finalizer and says so in
// the status, and once Keycloak is back the object is deleted.
func TestReconcile_FailedDeleteKeepsFinalizer(t *testing.T) {
	for _, tc := range cleanupCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			fakeKC := &cleanupKeycloak{outage: true}
			h := tc.harness(t, fakeKC)
			r := tc.newR(h)
			name := tc.object.GetName()

			h.reconcile(t, r, name)
			require.NoError(t, h.client.Delete(context.Background(), tc.object))
			h.reconcile(t, r, name)

			require.True(t, tc.exists(t, h), "the finalizer must stay while the deletion fails")
			ready, reason := readyStatus(t, h, tc.object)
			require.False(t, ready)
			require.Equal(t, DeleteFailedReason, reason)

			fakeKC.outage = false
			h.reconcile(t, r, name)
			require.False(t, tc.exists(t, h), "the finalizer must go once the deletion succeeds")
			require.Equal(t, []string{tc.deletes}, fakeKC.deletes)
		})
	}
}

// TestReconcile_DeleteWithoutParent pins that a resource whose instance is
// already gone can still be deleted, so that deleting a namespace never hangs.
func TestReconcile_DeleteWithoutParent(t *testing.T) {
	for _, tc := range cleanupCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			fakeKC := &cleanupKeycloak{}
			h := tc.harness(t, fakeKC)
			ctx := context.Background()

			require.NoError(t, h.client.Delete(ctx, &keycloakv1beta1.KeycloakInstance{
				ObjectMeta: metav1.ObjectMeta{Name: "kci", Namespace: reconcileNamespace},
			}))
			require.NoError(t, h.client.Delete(ctx, tc.object))
			h.reconcile(t, tc.newR(h), tc.object.GetName())

			require.False(t, tc.exists(t, h))
			require.Empty(t, fakeKC.deletes)
		})
	}
}

// TestReconcile_DeleteFromRejectedNamespace pins what the documentation of
// spec.allowedNamespaces promises: after its namespace was removed from the
// list, a resource can be deleted and its object stays in Keycloak.
func TestReconcile_DeleteFromRejectedNamespace(t *testing.T) {
	group := newGroupFixture(`{}`)
	group.Spec.RealmRef = nil
	group.Spec.ClusterRealmRef = &keycloakv1beta1.ClusterResourceRef{Name: "shared"}
	group.Status.GroupID = "id-1"
	tc := cleanupCase{object: group, parents: []client.Object{&keycloakv1beta1.ClusterKeycloakRealm{
		ObjectMeta: metav1.ObjectMeta{Name: "shared"},
		Spec:       keycloakv1beta1.ClusterKeycloakRealmSpec{AllowedNamespaces: &[]string{"other"}},
		Status:     keycloakv1beta1.ClusterKeycloakRealmStatus{Ready: true, RealmName: reconcileRealmName},
	}}}
	fakeKC := &cleanupKeycloak{}
	h := tc.harness(t, fakeKC)

	require.NoError(t, h.client.Delete(context.Background(), group))
	h.reconcile(t, &KeycloakGroupReconciler{Client: h.client, Scheme: h.client.Scheme(), ClientManager: h.manager}, group.Name)
	require.False(t, tc.exists(t, h))
	require.Empty(t, fakeKC.deletes)
}

// TestReconcile_DeleteOfAbsentObject pins that an object Keycloak no longer has
// does not hold up the deletion.
func TestReconcile_DeleteOfAbsentObject(t *testing.T) {
	for _, tc := range cleanupCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			tc.gets = map[string]string{
				realmAdmin + "/clients":       `[]`,
				realmAdmin + "/client-scopes": `[]`,
			}
			srv := (&cleanupKeycloak{gets: tc.gets}).handler()
			h := newReconcileHarness(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					http.Error(w, `{"error":"Could not find object"}`, http.StatusNotFound)
					return
				}
				srv.ServeHTTP(w, r)
			}), append([]client.Object{tc.object}, tc.parents...)...)

			require.NoError(t, h.client.Delete(context.Background(), tc.object))
			h.reconcile(t, tc.newR(h), tc.object.GetName())
			require.False(t, tc.exists(t, h))
		})
	}
}

// TestReconcile_DeleteRoleMappingWithoutServiceAccount pins that a role mapping
// can be deleted after its client's service account was disabled. Keycloak
// answers that lookup with a 400.
func TestReconcile_DeleteRoleMappingWithoutServiceAccount(t *testing.T) {
	mapping := &keycloakv1beta1.KeycloakRoleMapping{
		ObjectMeta: withFinalizer(metav1.ObjectMeta{Name: "sa-viewer"}),
		Spec: keycloakv1beta1.KeycloakRoleMappingSpec{
			Subject: keycloakv1beta1.RoleMappingSubject{ServiceAccountRef: &keycloakv1beta1.ResourceRef{Name: "my-app"}},
			Role:    &keycloakv1beta1.RoleDefinition{Name: "viewer"},
		},
	}
	kcClient := &keycloakv1beta1.KeycloakClient{
		ObjectMeta: metav1.ObjectMeta{Name: "my-app", Namespace: reconcileNamespace},
		Spec:       keycloakv1beta1.KeycloakClientSpec{RealmRef: &keycloakv1beta1.ResourceRef{Name: "realm"}, ClientId: strPtr("my-app")},
		Status:     keycloakv1beta1.KeycloakClientStatus{Ready: true, ClientUUID: "client-id"},
	}
	mux := http.NewServeMux()
	handleToken(mux)
	mux.HandleFunc("/admin/", func(w http.ResponseWriter, r *http.Request) {
		require.True(t, strings.HasSuffix(r.URL.Path, "/service-account-user"), r.URL.Path)
		http.Error(w, `{"error":"Service account not enabled for the client 'my-app'"}`, http.StatusBadRequest)
	})
	h := newReconcileHarness(t, mux, mapping, kcClient)

	require.NoError(t, h.client.Delete(context.Background(), mapping))
	h.reconcile(t, &KeycloakRoleMappingReconciler{Client: h.client, Scheme: h.client.Scheme(), ClientManager: h.manager}, mapping.Name)
	require.False(t, cleanupCase{object: mapping}.exists(t, h))
}
