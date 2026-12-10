package controller

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	keycloakv1beta1 "github.com/Hostzero-GmbH/keycloak-operator/api/v1beta1"
	"github.com/Hostzero-GmbH/keycloak-operator/internal/keycloak"
)

func TestValidateKeycloakVersion(t *testing.T) {
	tests := []struct {
		name    string
		version string
		wantErr bool
	}{
		// Supported versions
		{name: "version 20.0.0", version: "20.0.0", wantErr: false},
		{name: "version 20.0.1", version: "20.0.1", wantErr: false},
		{name: "version 21.0.0", version: "21.0.0", wantErr: false},
		{name: "version 22.0.0", version: "22.0.0", wantErr: false},
		{name: "version 23.0.0", version: "23.0.0", wantErr: false},
		{name: "version 24.0.0", version: "24.0.0", wantErr: false},
		{name: "version 25.0.0", version: "25.0.0", wantErr: false},
		{name: "version 26.0.0", version: "26.0.0", wantErr: false},
		{name: "version with snapshot", version: "24.0.0-SNAPSHOT", wantErr: false},
		{name: "version with RC", version: "25.0.0-RC1", wantErr: false},

		// Unsupported versions
		{name: "version 19.0.0", version: "19.0.0", wantErr: true},
		{name: "version 18.0.0", version: "18.0.0", wantErr: true},
		{name: "version 17.0.0", version: "17.0.0", wantErr: true},
		{name: "version 4.0.0 (ancient)", version: "4.0.0", wantErr: true},
		{name: "version 19 with snapshot", version: "19.0.0-SNAPSHOT", wantErr: true},

		// Edge cases
		{name: "major version only", version: "20", wantErr: false},
		{name: "major.minor only", version: "21.1", wantErr: false},
		{name: "unsupported major only", version: "19", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateKeycloakVersion(tt.version)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateKeycloakVersion(%q) error = %v, wantErr %v", tt.version, err, tt.wantErr)
			}
		})
	}
}

func TestInstanceConnectionMetricLifecycle(t *testing.T) {
	const (
		name       = "test-instance"
		namespace  = "default"
		secretName = "keycloak-credentials"
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := keycloakv1beta1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name            string
		instance        client.Object
		metricNamespace string
	}{
		{
			name: "namespaced",
			instance: &keycloakv1beta1.KeycloakInstance{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
				Spec: keycloakv1beta1.KeycloakInstanceSpec{
					BaseUrl: server.URL,
					Auth: keycloakv1beta1.AuthSpec{
						PasswordGrant: &keycloakv1beta1.PasswordGrantSpec{
							SecretRef: keycloakv1beta1.PasswordGrantSecretRefSpec{Name: secretName},
						},
					},
				},
			},
			metricNamespace: namespace,
		},
		{
			name: "cluster",
			instance: &keycloakv1beta1.ClusterKeycloakInstance{
				ObjectMeta: metav1.ObjectMeta{Name: name},
				Spec: keycloakv1beta1.ClusterKeycloakInstanceSpec{
					BaseUrl: server.URL,
					Auth: keycloakv1beta1.ClusterAuthSpec{
						PasswordGrant: &keycloakv1beta1.ClusterPasswordGrantSpec{
							SecretRef: keycloakv1beta1.ClusterPasswordGrantSecretRefSpec{Name: secretName, Namespace: namespace},
						},
					},
				},
			},
			metricNamespace: "_cluster",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			KeycloakConnectionStatus.Reset()
			t.Cleanup(KeycloakConnectionStatus.Reset)

			tt.instance.SetFinalizers([]string{FinalizerName})
			credentials := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
				Data:       map[string][]byte{"username": []byte("test-user"), "password": []byte("test-password")},
			}
			kube := fake.NewClientBuilder().WithScheme(scheme).
				WithObjects(tt.instance, credentials).WithStatusSubresource(tt.instance).Build()
			manager := keycloak.NewClientManager(logr.Discard())
			var reconciler reconcile.Reconciler
			switch tt.instance.(type) {
			case *keycloakv1beta1.KeycloakInstance:
				reconciler = &KeycloakInstanceReconciler{Client: kube, ClientManager: manager}
			case *keycloakv1beta1.ClusterKeycloakInstance:
				reconciler = &ClusterKeycloakInstanceReconciler{Client: kube, ClientManager: manager}
			}
			req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(tt.instance)}
			ctx := t.Context()

			SetKeycloakConnectionStatus(name, tt.metricNamespace, true)
			if _, err := reconciler.Reconcile(ctx, req); err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf(`# HELP keycloak_operator_keycloak_connection_status Connection status to Keycloak instances (1=connected, 0=disconnected)
# TYPE keycloak_operator_keycloak_connection_status gauge
keycloak_operator_keycloak_connection_status{instance=%q,namespace=%q} 0
`, name, tt.metricNamespace)
			if err := testutil.CollectAndCompare(KeycloakConnectionStatus, strings.NewReader(want)); err != nil {
				t.Fatalf("connection failure metric: %v", err)
			}

			if err := kube.Delete(ctx, tt.instance); err != nil {
				t.Fatal(err)
			}
			// Reconcile the deletion to remove the finalizer, then reconcile the missing object.
			for range 2 {
				if _, err := reconciler.Reconcile(ctx, req); err != nil {
					t.Fatal(err)
				}
			}
			if got := testutil.CollectAndCount(KeycloakConnectionStatus); got != 0 {
				t.Errorf("found %d connection status series after deletion, want 0", got)
			}
		})
	}
}
