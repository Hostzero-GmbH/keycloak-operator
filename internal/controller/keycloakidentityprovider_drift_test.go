package controller

import (
	"reflect"
	"testing"
)

func TestIdpDriftKeys(t *testing.T) {
	tests := []struct {
		name    string
		desired string
		current string
		want    []string
	}{
		{
			name:    "plain match",
			desired: `{"enabled":true,"config":{"issuer":"https://i"}}`,
			current: `{"enabled":true,"internalId":"x","config":{"issuer":"https://i","syncMode":"LEGACY"}}`,
		},
		{
			name:    "changed config value",
			desired: `{"config":{"issuer":"https://new"}}`,
			current: `{"config":{"issuer":"https://old"}}`,
			want:    []string{"config"},
		},
		{
			name:    "masked client secret",
			desired: `{"config":{"clientSecret":"real"}}`,
			current: `{"config":{"clientSecret":"**********"}}`,
		},
		{
			name:    "client secret not stored yet",
			desired: `{"config":{"clientSecret":"real"}}`,
			current: `{"config":{}}`,
			want:    []string{"config"},
		},
		{
			// Keycloak 25: the config key is returned as sent.
			name:    "hideOnLoginPage returned in config",
			desired: `{"config":{"hideOnLoginPage":"true"}}`,
			current: `{"config":{"hideOnLoginPage":"true"}}`,
		},
		{
			name:    "hideOnLoginPage returned in config with another value",
			desired: `{"config":{"hideOnLoginPage":"true"}}`,
			current: `{"config":{"hideOnLoginPage":"false"}}`,
			want:    []string{"config"},
		},
		{
			// Keycloak 26+: stored as the top-level hideOnLogin (#242).
			name:    "hideOnLoginPage stored as hideOnLogin",
			desired: `{"config":{"hideOnLoginPage":"true","issuer":"https://i"}}`,
			current: `{"hideOnLogin":true,"config":{"issuer":"https://i"}}`,
		},
		{
			name:    "hideOnLoginPage false, hideOnLogin false",
			desired: `{"config":{"hideOnLoginPage":"false"}}`,
			current: `{"hideOnLogin":false,"config":{}}`,
		},
		{
			name:    "hideOnLoginPage false, hideOnLogin absent",
			desired: `{"config":{"hideOnLoginPage":"false"}}`,
			current: `{"config":{}}`,
		},
		{
			name:    "hideOnLoginPage written as a YAML boolean",
			desired: `{"config":{"hideOnLoginPage":true}}`,
			current: `{"hideOnLogin":true,"config":{}}`,
		},
		{
			name:    "hideOnLoginPage true but Keycloak shows the provider",
			desired: `{"config":{"hideOnLoginPage":"true"}}`,
			current: `{"hideOnLogin":false,"config":{}}`,
			want:    []string{"config"},
		},
		{
			name:    "hideOnLoginPage true and hideOnLogin absent",
			desired: `{"config":{"hideOnLoginPage":"true"}}`,
			current: `{"config":{}}`,
			want:    []string{"config"},
		},
		{
			name:    "hideOnLoginPage with a value that is no boolean",
			desired: `{"config":{"hideOnLoginPage":"maybe"}}`,
			current: `{"hideOnLogin":true,"config":{}}`,
			want:    []string{"config"},
		},
		{
			name:    "top-level hideOnLogin declared directly",
			desired: `{"hideOnLogin":true}`,
			current: `{"hideOnLogin":true,"config":{}}`,
		},
		{
			name:    "the other config keys still count next to hideOnLoginPage",
			desired: `{"config":{"hideOnLoginPage":"true","issuer":"https://new"}}`,
			current: `{"hideOnLogin":true,"config":{"issuer":"https://old"}}`,
			want:    []string{"config"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := idpDriftKeys([]byte(tt.desired), []byte(tt.current))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != len(tt.want) || (len(got) > 0 && !reflect.DeepEqual(got, tt.want)) {
				t.Errorf("drift keys = %v, want %v", got, tt.want)
			}
			if match := idpDefinitionsMatch([]byte(tt.desired), []byte(tt.current)); match != (len(tt.want) == 0) {
				t.Errorf("idpDefinitionsMatch = %v, want %v", match, len(tt.want) == 0)
			}
		})
	}
}
