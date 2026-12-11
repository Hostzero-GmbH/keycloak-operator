package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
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

	namespaced := &keycloakv1beta1.KeycloakInstance{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Finalizers: []string{FinalizerName}},
	}
	namespaced.Spec.BaseUrl = server.URL
	namespaced.Spec.Auth.PasswordGrant = &keycloakv1beta1.PasswordGrantSpec{
		SecretRef: keycloakv1beta1.PasswordGrantSecretRefSpec{Name: secretName},
	}
	cluster := &keycloakv1beta1.ClusterKeycloakInstance{
		ObjectMeta: metav1.ObjectMeta{Name: name, Finalizers: []string{FinalizerName}},
	}
	cluster.Spec.BaseUrl = server.URL
	cluster.Spec.Auth.PasswordGrant = &keycloakv1beta1.ClusterPasswordGrantSpec{
		SecretRef: keycloakv1beta1.ClusterPasswordGrantSecretRefSpec{Name: secretName, Namespace: namespace},
	}

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, keycloakv1beta1.AddToScheme(scheme))
	credentials := mkSecret(secretName, namespace, map[string]string{"username": "test-user", "password": "test-password"})
	kube := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(namespaced, cluster, credentials).WithStatusSubresource(namespaced, cluster).Build()
	manager := keycloak.NewClientManager(logr.Discard())

	for _, tt := range []struct {
		name            string
		instance        client.Object
		metricNamespace string
		reconciler      reconcile.Reconciler
	}{
		{"namespaced", namespaced, namespace, &KeycloakInstanceReconciler{Client: kube, ClientManager: manager}},
		{"cluster", cluster, "_cluster", &ClusterKeycloakInstanceReconciler{Client: kube, ClientManager: manager}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			KeycloakConnectionStatus.Reset()
			t.Cleanup(KeycloakConnectionStatus.Reset)
			req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(tt.instance)}

			gauge := KeycloakConnectionStatus.WithLabelValues(name, tt.metricNamespace)
			gauge.Set(1)
			_, err := tt.reconciler.Reconcile(t.Context(), req)
			require.NoError(t, err)
			require.Equal(t, 1, testutil.CollectAndCount(KeycloakConnectionStatus), "connection series after failed connection")
			require.Equal(t, float64(0), testutil.ToFloat64(gauge), "failed connection")

			require.NoError(t, kube.Delete(t.Context(), tt.instance))
			// Remove the finalizer, then reconcile the missing object.
			for range 2 {
				_, err := tt.reconciler.Reconcile(t.Context(), req)
				require.NoError(t, err)
			}
			require.Zero(t, testutil.CollectAndCount(KeycloakConnectionStatus), "connection series after deletion")
		})
	}
}
