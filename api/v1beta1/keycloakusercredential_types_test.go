package v1beta1

import "testing"

func TestGenerationRulesFallsBackToDeprecatedPasswordPolicy(t *testing.T) {
	no := false
	spec := CredentialSecretSpec{}
	if got := spec.GenerationRules(); got != nil {
		t.Fatalf("expected nil rules when nothing is set, got %+v", got)
	}

	spec.PasswordPolicy = &PasswordPolicySpec{Length: 40, IncludeSymbols: &no}
	got := spec.GenerationRules()
	if got == nil || got.Length != 40 || got.IncludeSymbols == nil || *got.IncludeSymbols || got.IncludeNumbers != nil {
		t.Fatalf("deprecated passwordPolicy not carried over: %+v", got)
	}

	spec.PasswordGeneration = &PasswordGenerationSpec{Length: 16}
	if got := spec.GenerationRules(); got.Length != 16 || got.IncludeSymbols != nil {
		t.Fatalf("passwordGeneration should win over passwordPolicy: %+v", got)
	}
}
