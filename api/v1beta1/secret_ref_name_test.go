package v1beta1

import "testing"

func TestSecretRefName(t *testing.T) {
	tests := []struct {
		name, newName, oldName, want string
		deprecated                   bool
	}{
		{name: "name", newName: "a", want: "a"},
		{name: "deprecated secretName", oldName: "b", want: "b", deprecated: true},
		{name: "name wins when both are set", newName: "a", oldName: "b", want: "a", deprecated: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cred := &CredentialSecretSpec{Name: tt.newName, SecretName: tt.oldName}
			if got := cred.SecretRefName(); got != tt.want {
				t.Errorf("CredentialSecretSpec: got %q, want %q", got, tt.want)
			}
			if got := cred.UsesDeprecatedSecretName(); got != tt.deprecated {
				t.Errorf("CredentialSecretSpec deprecated: got %v, want %v", got, tt.deprecated)
			}
			mapping := &ConfigSecretRefMapping{Name: tt.newName, SecretName: tt.oldName}
			if got := mapping.SecretRefName(); got != tt.want {
				t.Errorf("ConfigSecretRefMapping: got %q, want %q", got, tt.want)
			}
			if got := mapping.UsesDeprecatedSecretName(); got != tt.deprecated {
				t.Errorf("ConfigSecretRefMapping deprecated: got %v, want %v", got, tt.deprecated)
			}
		})
	}
}
