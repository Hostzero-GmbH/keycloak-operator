package controller

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	keycloakv1beta1 "github.com/Hostzero-GmbH/keycloak-operator/api/v1beta1"
)

// lookupKeycloak stands in for a Keycloak that either cannot answer (every
// admin request gets the 503 an ingress returns while Keycloak restarts) or is
// up and positively has none of the objects asked for: a single-object GET
// answers 404 and a listing answers an empty array. Requests other than GET
// are recorded by method and path.
type lookupKeycloak struct {
	outage bool
	// lists are the paths that answer an empty array instead of a 404 while
	// Keycloak is up.
	lists map[string]bool

	mu     sync.Mutex
	writes []string
}

func (f *lookupKeycloak) handler() http.Handler {
	mux := http.NewServeMux()
	handleToken(mux)
	mux.HandleFunc("/admin/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			f.mu.Lock()
			f.writes = append(f.writes, r.Method+" "+r.URL.Path)
			f.mu.Unlock()
		}
		if f.outage {
			http.Error(w, "no available server", http.StatusServiceUnavailable)
			return
		}
		switch r.Method {
		case http.MethodGet:
			if f.lists[r.URL.Path] {
				writeUserJSON(w, []interface{}{})
				return
			}
			http.Error(w, `{"error":"Could not find object"}`, http.StatusNotFound)
		case http.MethodPost:
			w.Header().Set("Location", r.URL.Path+"/new-id")
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	return mux
}

func (f *lookupKeycloak) count(method, path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, w := range f.writes {
		if w == method+" "+path {
			n++
		}
	}
	return n
}

// readyStatus reads obj back from the fake client and returns its status's
// Ready and Status fields, which every managed kind has.
func readyStatus(t *testing.T, h *reconcileHarness, obj client.Object) (bool, string) {
	t.Helper()
	got, ok := obj.DeepCopyObject().(client.Object)
	require.True(t, ok)
	require.NoError(t, h.client.Get(context.Background(), client.ObjectKeyFromObject(obj), got))
	status := reflect.ValueOf(got).Elem().FieldByName("Status")
	return status.FieldByName("Ready").Bool(), status.FieldByName("Status").String()
}

type lookupCase struct {
	name string
	// object is the resource under test; parents are what it hangs off.
	object  func() client.Object
	parents func() []client.Object
	newR    func(h *reconcileHarness) reconcile.Reconciler
	// create is the endpoint the create request goes to.
	create string
	// list is the lookup listing, for kinds found by searching a list.
	list string
}

const realmAdmin = "/admin/realms/" + reconcileRealmName

func lookupCases() []lookupCase {
	realmRef := &keycloakv1beta1.ResourceRef{Name: "realm"}
	raw := func(s string) runtime.RawExtension { return runtime.RawExtension{Raw: []byte(s)} }

	return []lookupCase{
		{
			name: "realm",
			object: func() client.Object {
				return &keycloakv1beta1.KeycloakRealm{
					ObjectMeta: withFinalizer(metav1.ObjectMeta{Name: "my-realm"}),
					Spec: keycloakv1beta1.KeycloakRealmSpec{
						InstanceRef: &keycloakv1beta1.ResourceRef{Name: "kci"},
						RealmName:   strPtr("my-realm"),
						Definition:  raw(`{"enabled":true}`),
					},
				}
			},
			newR: func(h *reconcileHarness) reconcile.Reconciler {
				return &KeycloakRealmReconciler{Client: h.client, Scheme: h.client.Scheme(), ClientManager: h.manager}
			},
			create: "/admin/realms",
		},
		{
			name: "client",
			object: func() client.Object {
				def := raw(`{"protocol":"openid-connect"}`)
				return &keycloakv1beta1.KeycloakClient{
					ObjectMeta: withFinalizer(metav1.ObjectMeta{Name: "my-app"}),
					Spec:       keycloakv1beta1.KeycloakClientSpec{RealmRef: realmRef, ClientId: strPtr("my-app"), Definition: &def},
				}
			},
			newR: func(h *reconcileHarness) reconcile.Reconciler {
				return &KeycloakClientReconciler{Client: h.client, Scheme: h.client.Scheme(), ClientManager: h.manager}
			},
			create: realmAdmin + "/clients",
			list:   realmAdmin + "/clients",
		},
		{
			name: "realm role",
			object: func() client.Object {
				return &keycloakv1beta1.KeycloakRole{
					ObjectMeta: withFinalizer(metav1.ObjectMeta{Name: "viewer"}),
					Spec:       keycloakv1beta1.KeycloakRoleSpec{RealmRef: realmRef, Name: strPtr("viewer"), Definition: raw(`{}`)},
				}
			},
			newR: func(h *reconcileHarness) reconcile.Reconciler {
				return &KeycloakRoleReconciler{Client: h.client, Scheme: h.client.Scheme(), ClientManager: h.manager}
			},
			create: realmAdmin + "/roles",
		},
		{
			name: "user",
			object: func() client.Object {
				return &keycloakv1beta1.KeycloakUser{
					ObjectMeta: withFinalizer(metav1.ObjectMeta{Name: "alice"}),
					Spec:       keycloakv1beta1.KeycloakUserSpec{RealmRef: realmRef, Username: strPtr("alice")},
				}
			},
			newR: func(h *reconcileHarness) reconcile.Reconciler {
				return &KeycloakUserReconciler{Client: h.client, Scheme: h.client.Scheme(), ClientManager: h.manager}
			},
			create: realmAdmin + "/users",
			list:   realmAdmin + "/users",
		},
		{
			name: "identity provider",
			object: func() client.Object {
				return &keycloakv1beta1.KeycloakIdentityProvider{
					ObjectMeta: withFinalizer(metav1.ObjectMeta{Name: "github"}),
					Spec: keycloakv1beta1.KeycloakIdentityProviderSpec{
						RealmRef: realmRef, Alias: strPtr("github"), Definition: raw(`{"providerId":"github"}`),
					},
				}
			},
			newR: func(h *reconcileHarness) reconcile.Reconciler {
				return &KeycloakIdentityProviderReconciler{Client: h.client, Scheme: h.client.Scheme(), ClientManager: h.manager}
			},
			create: realmAdmin + "/identity-provider/instances",
		},
		{
			name: "identity provider mapper",
			object: func() client.Object {
				return &keycloakv1beta1.KeycloakIdentityProviderMapper{
					ObjectMeta: withFinalizer(metav1.ObjectMeta{Name: "team-mapper"}),
					Spec: keycloakv1beta1.KeycloakIdentityProviderMapperSpec{
						IdentityProviderRef: keycloakv1beta1.ResourceRef{Name: "github"},
						Name:                strPtr("team"),
						Definition:          raw(`{"identityProviderMapper":"hardcoded-attribute-idp-mapper"}`),
					},
				}
			},
			parents: func() []client.Object {
				return []client.Object{&keycloakv1beta1.KeycloakIdentityProvider{
					ObjectMeta: metav1.ObjectMeta{Name: "github", Namespace: reconcileNamespace},
					Spec:       keycloakv1beta1.KeycloakIdentityProviderSpec{RealmRef: realmRef, Alias: strPtr("github")},
					Status:     keycloakv1beta1.KeycloakIdentityProviderStatus{Ready: true, Alias: "github"},
				}}
			},
			newR: func(h *reconcileHarness) reconcile.Reconciler {
				return &KeycloakIdentityProviderMapperReconciler{Client: h.client, Scheme: h.client.Scheme(), ClientManager: h.manager}
			},
			create: realmAdmin + "/identity-provider/instances/github/mappers",
			list:   realmAdmin + "/identity-provider/instances/github/mappers",
		},
		{
			name: "required action",
			object: func() client.Object {
				return &keycloakv1beta1.KeycloakRequiredAction{
					ObjectMeta: withFinalizer(metav1.ObjectMeta{Name: "my-action"}),
					Spec:       keycloakv1beta1.KeycloakRequiredActionSpec{RealmRef: realmRef, Alias: strPtr("my-action"), Definition: raw(`{}`)},
				}
			},
			newR: func(h *reconcileHarness) reconcile.Reconciler {
				return &KeycloakRequiredActionReconciler{Client: h.client, Scheme: h.client.Scheme(), ClientManager: h.manager}
			},
			create: realmAdmin + "/authentication/register-required-action",
		},
		{
			name:   "client scope",
			object: func() client.Object { return newClientScopeFixture(`{"protocol":"openid-connect"}`) },
			newR: func(h *reconcileHarness) reconcile.Reconciler {
				return &KeycloakClientScopeReconciler{Client: h.client, Scheme: h.client.Scheme(), ClientManager: h.manager}
			},
			create: realmAdmin + "/client-scopes",
			list:   realmAdmin + "/client-scopes",
		},
		{
			name:   "group",
			object: func() client.Object { return newGroupFixture(`{}`) },
			newR: func(h *reconcileHarness) reconcile.Reconciler {
				return &KeycloakGroupReconciler{Client: h.client, Scheme: h.client.Scheme(), ClientManager: h.manager}
			},
			create: realmAdmin + "/groups",
			list:   realmAdmin + "/groups",
		},
		{
			name:    "protocol mapper",
			object:  func() client.Object { return newProtocolMapperFixture("groups") },
			parents: func() []client.Object { return []client.Object{readyParentScope()} },
			newR: func(h *reconcileHarness) reconcile.Reconciler {
				return &KeycloakProtocolMapperReconciler{Client: h.client, Scheme: h.client.Scheme(), ClientManager: h.manager}
			},
			create: realmAdmin + "/client-scopes/" + fakeMapperScopeID + "/protocol-mappers/models",
			list:   realmAdmin + "/client-scopes/" + fakeMapperScopeID + "/protocol-mappers/models",
		},
		{
			name:   "organization",
			object: func() client.Object { return newOrganizationFixture(`{}`) },
			newR: func(h *reconcileHarness) reconcile.Reconciler {
				return &KeycloakOrganizationReconciler{Client: h.client, Scheme: h.client.Scheme(), ClientManager: h.manager}
			},
			create: realmAdmin + "/organizations",
			list:   realmAdmin + "/organizations",
		},
	}
}

func (tc lookupCase) run(t *testing.T, fakeKC *lookupKeycloak) (*reconcileHarness, client.Object) {
	t.Helper()
	obj := tc.object()
	objs := []client.Object{obj}
	if tc.parents != nil {
		objs = append(objs, tc.parents()...)
	}
	h := newReconcileHarness(t, fakeKC.handler(), objs...)
	h.reconcile(t, tc.newR(h), obj.GetName())
	return h, obj
}

// TestReconcile_FailedLookupDoesNotCreate pins that a lookup Keycloak could not
// answer is not taken for "absent": while Keycloak is unreachable no controller
// may send a create for an object that may well exist, and the status names the
// real cause instead of CreateFailed.
func TestReconcile_FailedLookupDoesNotCreate(t *testing.T) {
	for _, tc := range lookupCases() {
		t.Run(tc.name, func(t *testing.T) {
			fakeKC := &lookupKeycloak{outage: true}
			h, obj := tc.run(t, fakeKC)

			require.Empty(t, fakeKC.writes, "nothing may be written while the lookup fails")
			ready, reason := readyStatus(t, h, obj)
			require.False(t, ready)
			require.Equal(t, LookupFailedReason, reason)
		})
	}
}

// TestReconcile_AbsentObjectIsCreated pins the other half: when Keycloak is up
// and positively has no such object (a 404 for a single-object lookup, an empty
// listing for the others), the controller still creates it.
func TestReconcile_AbsentObjectIsCreated(t *testing.T) {
	for _, tc := range lookupCases() {
		t.Run(tc.name, func(t *testing.T) {
			fakeKC := &lookupKeycloak{lists: map[string]bool{}}
			if tc.list != "" {
				fakeKC.lists[tc.list] = true
			}
			h, obj := tc.run(t, fakeKC)

			require.Equal(t, 1, fakeKC.count(http.MethodPost, tc.create), "writes: %s", strings.Join(fakeKC.writes, ", "))
			_, reason := readyStatus(t, h, obj)
			require.NotEqual(t, LookupFailedReason, reason)
		})
	}
}
