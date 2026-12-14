package controller

import (
	"context"
	"reflect"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	keycloakv1beta1 "github.com/Hostzero-GmbH/keycloak-operator/api/v1beta1"
)

func TestResolveClientScopes(t *testing.T) {
	tests := []struct {
		name       string
		typed      *[]string
		definition string
		want       []string
		wantSet    bool
		wantErr    string
	}{
		{name: "neither set", definition: `{}`},
		{name: "spec field", typed: &[]string{"profile", "email"}, definition: `{}`, want: []string{"profile", "email"}, wantSet: true},
		{name: "empty spec field removes all", typed: &[]string{}, definition: `{}`, want: []string{}, wantSet: true},
		{name: "deprecated definition key", definition: `{"defaultClientScopes":["profile"]}`, want: []string{"profile"}, wantSet: true},
		{name: "deprecated definition key, empty", definition: `{"defaultClientScopes":[]}`, want: []string{}, wantSet: true},
		{name: "null definition key is unset", definition: `{"defaultClientScopes":null}`},
		{
			name:  "both set, same scopes in another order",
			typed: &[]string{"email", "profile"}, definition: `{"defaultClientScopes":["profile","email"]}`,
			want: []string{"email", "profile"}, wantSet: true,
		},
		{
			name:  "both set and empty",
			typed: &[]string{}, definition: `{"defaultClientScopes":[]}`,
			want: []string{}, wantSet: true,
		},
		{
			name:  "both set, different scopes",
			typed: &[]string{"email"}, definition: `{"defaultClientScopes":["profile"]}`,
			wantErr: "spec.defaultClientScopes",
		},
		{
			name:  "empty spec field against a non-empty definition key",
			typed: &[]string{}, definition: `{"defaultClientScopes":["profile"]}`,
			wantErr: "remove the key from the definition",
		},
		{
			name:  "the other list's key is ignored",
			typed: &[]string{"email"}, definition: `{"optionalClientScopes":["phone"]}`,
			want: []string{"email"}, wantSet: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obj := &keycloakv1beta1.KeycloakClient{ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "ns", UID: types.UID("scopes-" + tt.name)}}
			got, set, err := resolveClientScopes(context.Background(), obj, tt.typed, []byte(tt.definition), "defaultClientScopes")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if set != tt.wantSet {
				t.Errorf("set = %v, want %v", set, tt.wantSet)
			}
			if len(got) != len(tt.want) || (len(got) > 0 && !reflect.DeepEqual(got, tt.want)) {
				t.Errorf("scopes = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestResolveClientScopes_WarnsOnlyForTheDefinitionForm(t *testing.T) {
	ctx := context.Background()
	definition := []byte(`{"defaultClientScopes":["profile"]}`)

	legacy := &keycloakv1beta1.KeycloakClient{ObjectMeta: metav1.ObjectMeta{Name: "legacy", UID: "scopes-warn-legacy", Generation: 1}}
	if _, _, err := resolveClientScopes(ctx, legacy, nil, definition, "defaultClientScopes"); err != nil {
		t.Fatal(err)
	}
	if warnDeprecatedField(ctx, legacy, "spec.definition.defaultClientScopes", "spec.defaultClientScopes") {
		t.Error("the definition form should already have logged its deprecation warning")
	}

	migrated := &keycloakv1beta1.KeycloakClient{ObjectMeta: metav1.ObjectMeta{Name: "migrated", UID: "scopes-warn-migrated", Generation: 1}}
	if _, _, err := resolveClientScopes(ctx, migrated, &[]string{"profile"}, definition, "defaultClientScopes"); err != nil {
		t.Fatal(err)
	}
	if !warnDeprecatedField(ctx, migrated, "spec.definition.defaultClientScopes", "spec.defaultClientScopes") {
		t.Error("a client that sets the spec field should not have been warned")
	}
}
