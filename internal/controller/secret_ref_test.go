package controller

import (
	"context"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestReadSecretKey(t *testing.T) {
	secret := mkSecret("creds", "ns", map[string]string{"password": "pw", "custom": "other"})
	s := configSecretScheme(t)
	cl := fake.NewClientBuilder().WithScheme(s).WithObjects(secret).Build()

	tests := []struct {
		name      string
		namespace string
		secret    string
		key       string
		want      string
		wantErr   string
	}{
		{name: "explicit key", namespace: "ns", secret: "creds", key: "custom", want: "other"},
		{name: "empty key uses the default", namespace: "ns", secret: "creds", want: "pw"},
		{name: "missing key", namespace: "ns", secret: "creds", key: "absent", wantErr: `key "absent" not found in test secret ns/creds`},
		{name: "missing Secret", namespace: "ns", secret: "absent", wantErr: "failed to get test secret ns/absent"},
		{name: "other namespace", namespace: "elsewhere", secret: "creds", wantErr: "failed to get test secret elsewhere/creds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readSecretKey(context.Background(), cl, tt.namespace, tt.secret, tt.key, "password", "test secret")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("got error %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}
