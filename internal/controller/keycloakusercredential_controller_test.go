package controller

import (
	"strings"
	"testing"

	keycloakv1beta1 "github.com/Hostzero-GmbH/keycloak-operator/api/v1beta1"
)

func boolptr(b bool) *bool { return &b }
func intptr(i int) *int    { return &i }

const passwordLetters = passwordLowercase + passwordUppercase
const passwordSymbols = passwordDefaultSymbols

func TestGeneratePasswordHonoursRules(t *testing.T) {
	tests := []struct {
		name          string
		policy        *keycloakv1beta1.PasswordGenerationSpec
		wantLen       int
		wantNoNumbers bool
		wantNoSymbols bool
	}{
		{
			name:    "nil policy uses the documented defaults",
			policy:  nil,
			wantLen: 24,
		},
		{
			name:    "length is honoured",
			policy:  &keycloakv1beta1.PasswordGenerationSpec{Length: 40},
			wantLen: 40,
		},
		{
			name:          "includeSymbols false excludes symbols",
			policy:        &keycloakv1beta1.PasswordGenerationSpec{Length: 32, IncludeSymbols: boolptr(false)},
			wantLen:       32,
			wantNoSymbols: true,
		},
		{
			name:          "includeNumbers false excludes numbers",
			policy:        &keycloakv1beta1.PasswordGenerationSpec{Length: 32, IncludeNumbers: boolptr(false)},
			wantLen:       32,
			wantNoNumbers: true,
		},
		{
			name: "both disabled leaves letters only",
			policy: &keycloakv1beta1.PasswordGenerationSpec{
				Length:         32,
				IncludeNumbers: boolptr(false),
				IncludeSymbols: boolptr(false),
			},
			wantLen:       32,
			wantNoNumbers: true,
			wantNoSymbols: true,
		},
	}

	r := &KeycloakUserCredentialReconciler{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Generated passwords are random, so a single sample can pass by
			// luck. Repeat enough that an ignored field is caught.
			for i := 0; i < 200; i++ {
				got, err := r.generatePassword(tt.policy)
				if err != nil {
					t.Fatalf("generatePassword returned error: %v", err)
				}
				if len(got) != tt.wantLen {
					t.Fatalf("length = %d, want %d (%q)", len(got), tt.wantLen, got)
				}
				if tt.wantNoNumbers && strings.ContainsAny(got, passwordNumbers) {
					t.Fatalf("password contains a number despite includeNumbers=false: %q", got)
				}
				if tt.wantNoSymbols && strings.ContainsAny(got, passwordSymbols) {
					t.Fatalf("password contains a symbol despite includeSymbols=false: %q", got)
				}
				for _, c := range got {
					if !strings.ContainsRune(passwordLetters+passwordNumbers+passwordSymbols, c) {
						t.Fatalf("password contains character %q outside the alphabet: %q", c, got)
					}
				}
			}
		})
	}
}

func TestGeneratePasswordUsesTheWholeAlphabet(t *testing.T) {
	// Guards against a generator that silently narrows the character set, which
	// is what the base64 implementation did: it could never emit most symbols.
	r := &KeycloakUserCredentialReconciler{}
	seen := map[rune]bool{}
	for i := 0; i < 500; i++ {
		got, err := r.generatePassword(&keycloakv1beta1.PasswordGenerationSpec{Length: 64})
		if err != nil {
			t.Fatalf("generatePassword returned error: %v", err)
		}
		for _, c := range got {
			seen[c] = true
		}
	}
	for _, c := range passwordLetters + passwordNumbers + passwordSymbols {
		if !seen[c] {
			t.Errorf("character %q was never generated in 500 passwords of length 64", c)
		}
	}
}

func countAny(s, chars string) int {
	n := 0
	for _, c := range s {
		if strings.ContainsRune(chars, c) {
			n++
		}
	}
	return n
}

func TestGeneratePasswordMinimums(t *testing.T) {
	tests := []struct {
		name                                   string
		policy                                 *keycloakv1beta1.PasswordGenerationSpec
		symbols                                string
		wantLower, wantUpper, wantNum, wantSym int
	}{
		{
			// Drawing uniformly from the alphabet usually includes one of
			// each class but not always, so an unset minimum defaults to 1.
			name:      "unset minimums default to one per included class",
			policy:    &keycloakv1beta1.PasswordGenerationSpec{Length: 12},
			symbols:   passwordDefaultSymbols,
			wantLower: 1, wantUpper: 1, wantNum: 1, wantSym: 1,
		},
		{
			name:      "nil policy",
			policy:    nil,
			symbols:   passwordDefaultSymbols,
			wantLower: 1, wantUpper: 1, wantNum: 1, wantSym: 1,
		},
		{
			name: "explicit minimums",
			policy: &keycloakv1beta1.PasswordGenerationSpec{
				Length:       16,
				MinLowercase: intptr(2),
				MinUppercase: intptr(3),
				MinNumbers:   intptr(4),
				MinSymbols:   intptr(5),
			},
			symbols:   passwordDefaultSymbols,
			wantLower: 2, wantUpper: 3, wantNum: 4, wantSym: 5,
		},
		{
			name: "minimums may fill the whole password",
			policy: &keycloakv1beta1.PasswordGenerationSpec{
				Length:       8,
				MinLowercase: intptr(0),
				MinUppercase: intptr(0),
				MinNumbers:   intptr(8),
				MinSymbols:   intptr(0),
			},
			symbols: passwordDefaultSymbols,
			wantNum: 8,
		},
		{
			name: "custom symbol set",
			policy: &keycloakv1beta1.PasswordGenerationSpec{
				Length:     12,
				Symbols:    "$&",
				MinSymbols: intptr(3),
			},
			symbols:   "$&",
			wantLower: 1, wantUpper: 1, wantNum: 1, wantSym: 3,
		},
	}

	r := &KeycloakUserCredentialReconciler{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for i := 0; i < 500; i++ {
				got, err := r.generatePassword(tt.policy)
				if err != nil {
					t.Fatalf("generatePassword returned error: %v", err)
				}
				if n := countAny(got, passwordLowercase); n < tt.wantLower {
					t.Fatalf("%d lowercase letters, want at least %d: %q", n, tt.wantLower, got)
				}
				if n := countAny(got, passwordUppercase); n < tt.wantUpper {
					t.Fatalf("%d uppercase letters, want at least %d: %q", n, tt.wantUpper, got)
				}
				if n := countAny(got, passwordNumbers); n < tt.wantNum {
					t.Fatalf("%d numbers, want at least %d: %q", n, tt.wantNum, got)
				}
				if n := countAny(got, tt.symbols); n < tt.wantSym {
					t.Fatalf("%d symbols, want at least %d: %q", n, tt.wantSym, got)
				}
				if rest := strings.Trim(got, passwordLetters+passwordNumbers+tt.symbols); rest != "" {
					t.Fatalf("password contains characters outside the alphabet: %q", got)
				}
			}
		})
	}
}

func TestGeneratePasswordRejectsContradictoryRules(t *testing.T) {
	tests := []struct {
		name   string
		policy *keycloakv1beta1.PasswordGenerationSpec
	}{
		{
			name:   "minNumbers without numbers",
			policy: &keycloakv1beta1.PasswordGenerationSpec{IncludeNumbers: boolptr(false), MinNumbers: intptr(1)},
		},
		{
			name:   "minSymbols without symbols",
			policy: &keycloakv1beta1.PasswordGenerationSpec{IncludeSymbols: boolptr(false), MinSymbols: intptr(2)},
		},
		{
			name:   "minimums exceed the length",
			policy: &keycloakv1beta1.PasswordGenerationSpec{Length: 8, MinNumbers: intptr(5), MinSymbols: intptr(4)},
		},
	}

	r := &KeycloakUserCredentialReconciler{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := r.generatePassword(tt.policy); err == nil {
				t.Fatalf("expected an error, got password %q", got)
			}
		})
	}
}

func TestGeneratePasswordShortLengthDoesNotPanic(t *testing.T) {
	// Length has no kubebuilder Minimum, so a 1 or 2 character password is
	// reachable from a valid CR and must not break the generator.
	r := &KeycloakUserCredentialReconciler{}
	for _, n := range []int{1, 2, 3} {
		got, err := r.generatePassword(&keycloakv1beta1.PasswordGenerationSpec{Length: n})
		if err != nil {
			t.Fatalf("length %d returned error: %v", n, err)
		}
		if len(got) != n {
			t.Fatalf("length %d produced %d characters (%q)", n, len(got), got)
		}
	}
}

func TestGenerationRulesFallsBackToDeprecatedPasswordPolicy(t *testing.T) {
	spec := keycloakv1beta1.CredentialSecretSpec{}
	if got := spec.GenerationRules(); got != nil {
		t.Fatalf("expected nil rules when nothing is set, got %+v", got)
	}

	spec.PasswordPolicy = &keycloakv1beta1.PasswordPolicySpec{Length: 40, IncludeSymbols: boolptr(false)}
	got := spec.GenerationRules()
	if got == nil || got.Length != 40 || got.IncludeSymbols == nil || *got.IncludeSymbols || got.IncludeNumbers != nil {
		t.Fatalf("deprecated passwordPolicy not carried over: %+v", got)
	}

	spec.PasswordGeneration = &keycloakv1beta1.PasswordGenerationSpec{Length: 16}
	if got := spec.GenerationRules(); got.Length != 16 || got.IncludeSymbols != nil {
		t.Fatalf("passwordGeneration should win over passwordPolicy: %+v", got)
	}
}
