package v1beta1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// KeycloakUserCredentialSpec defines the desired state of KeycloakUserCredential
type KeycloakUserCredentialSpec struct {
	// UserRef is a reference to a KeycloakUser
	// +kubebuilder:validation:Required
	UserRef ResourceRef `json:"userRef"`

	// UserSecret defines the secret containing the credentials
	// +kubebuilder:validation:Required
	UserSecret CredentialSecretSpec `json:"userSecret"`
}

// CredentialSecretSpec defines the secret containing user credentials
// +kubebuilder:validation:XValidation:rule="has(self.name) != has(self.secretName)",message="exactly one of name or secretName (deprecated) must be set"
type CredentialSecretSpec struct {
	// Name of the Kubernetes Secret
	// +kubebuilder:validation:MinLength=1
	// +optional
	Name string `json:"name,omitempty"`

	// SecretName is the name of the Kubernetes Secret.
	//
	// Deprecated: use name. SecretName keeps working in v1beta1 and will be
	// removed in the next API version.
	// +kubebuilder:validation:MinLength=1
	// +optional
	SecretName string `json:"secretName,omitempty"`

	// Create indicates whether to create the secret if it doesn't exist
	// +optional
	Create bool `json:"create,omitempty"`

	// UsernameKey is the key for the username in the secret
	// +kubebuilder:default="username"
	// +optional
	UsernameKey string `json:"usernameKey,omitempty"`

	// PasswordKey is the key for the password in the secret
	// +kubebuilder:default="password"
	// +optional
	PasswordKey string `json:"passwordKey,omitempty"`

	// EmailKey is the key for the email in the secret
	// +optional
	EmailKey string `json:"emailKey,omitempty"`

	// PasswordGeneration configures how the operator generates the password
	// when it creates the secret.
	// +optional
	PasswordGeneration *PasswordGenerationSpec `json:"passwordGeneration,omitempty"`

	// PasswordPolicy configures password generation.
	//
	// Deprecated: use passwordGeneration. Ignored when passwordGeneration is set.
	// +optional
	PasswordPolicy *PasswordPolicySpec `json:"passwordPolicy,omitempty"`
}

// SecretRefName returns the name of the referenced Secret: name, or the
// deprecated secretName when name is not set.
func (s *CredentialSecretSpec) SecretRefName() string {
	if s.Name != "" {
		return s.Name
	}
	return s.SecretName
}

// UsesDeprecatedSecretName reports whether the deprecated secretName is set.
func (s *CredentialSecretSpec) UsesDeprecatedSecretName() bool {
	return s.SecretName != ""
}

// UsesDeprecatedPasswordPolicy reports whether the deprecated passwordPolicy is set.
func (s *CredentialSecretSpec) UsesDeprecatedPasswordPolicy() bool {
	return s.PasswordPolicy != nil
}

// PasswordGenerationSpec defines how the operator generates a password. These
// are generation rules only: the operator does not read the realm's password
// policy, so they have to be set to produce passwords the realm accepts.
// +kubebuilder:validation:XValidation:rule="!has(self.minNumbers) || self.minNumbers == 0 || !has(self.includeNumbers) || self.includeNumbers",message="minNumbers must be unset or 0 when includeNumbers is false"
// +kubebuilder:validation:XValidation:rule="!has(self.minSymbols) || self.minSymbols == 0 || !has(self.includeSymbols) || self.includeSymbols",message="minSymbols must be unset or 0 when includeSymbols is false"
// +kubebuilder:validation:XValidation:rule="(has(self.minLowercase) ? self.minLowercase : 0) + (has(self.minUppercase) ? self.minUppercase : 0) + (has(self.minNumbers) ? self.minNumbers : 0) + (has(self.minSymbols) ? self.minSymbols : 0) <= (has(self.length) && self.length > 0 ? self.length : 24)",message="minimum character counts must not add up to more than length"
type PasswordGenerationSpec struct {
	// Length is the password length (default 24)
	// +kubebuilder:default=24
	// +optional
	Length int `json:"length,omitempty"`

	// IncludeNumbers includes numbers in the password
	// +kubebuilder:default=true
	// +optional
	IncludeNumbers *bool `json:"includeNumbers,omitempty"`

	// IncludeSymbols includes symbols in the password
	// +kubebuilder:default=true
	// +optional
	IncludeSymbols *bool `json:"includeSymbols,omitempty"`

	// Symbols is the set of characters used when includeSymbols is true.
	// Defaults to "!#%*+-.:=?@_".
	// +kubebuilder:validation:MaxLength=64
	// +optional
	Symbols string `json:"symbols,omitempty"`

	// MinLowercase is the minimum number of lowercase letters (default 1)
	// +kubebuilder:validation:Minimum=0
	// +optional
	MinLowercase *int `json:"minLowercase,omitempty"`

	// MinUppercase is the minimum number of uppercase letters (default 1)
	// +kubebuilder:validation:Minimum=0
	// +optional
	MinUppercase *int `json:"minUppercase,omitempty"`

	// MinNumbers is the minimum number of numbers. Defaults to 1 when
	// includeNumbers is true; must be unset or 0 otherwise.
	// +kubebuilder:validation:Minimum=0
	// +optional
	MinNumbers *int `json:"minNumbers,omitempty"`

	// MinSymbols is the minimum number of symbols. Defaults to 1 when
	// includeSymbols is true; must be unset or 0 otherwise.
	// +kubebuilder:validation:Minimum=0
	// +optional
	MinSymbols *int `json:"minSymbols,omitempty"`
}

// PasswordPolicySpec is the former name of the password generation settings.
//
// Deprecated: use PasswordGenerationSpec.
type PasswordPolicySpec struct {
	// Length is the password length (default 24)
	// +kubebuilder:default=24
	// +optional
	Length int `json:"length,omitempty"`

	// IncludeNumbers includes numbers in the password
	// +kubebuilder:default=true
	// +optional
	IncludeNumbers *bool `json:"includeNumbers,omitempty"`

	// IncludeSymbols includes symbols in the password
	// +kubebuilder:default=true
	// +optional
	IncludeSymbols *bool `json:"includeSymbols,omitempty"`
}

// GenerationRules returns the password generation settings, falling back to
// the deprecated passwordPolicy field when passwordGeneration is not set.
func (s *CredentialSecretSpec) GenerationRules() *PasswordGenerationSpec {
	if s.PasswordGeneration != nil {
		return s.PasswordGeneration
	}
	if s.PasswordPolicy != nil {
		return &PasswordGenerationSpec{
			Length:         s.PasswordPolicy.Length,
			IncludeNumbers: s.PasswordPolicy.IncludeNumbers,
			IncludeSymbols: s.PasswordPolicy.IncludeSymbols,
		}
	}
	return nil
}

// KeycloakUserCredentialStatus defines the observed state of KeycloakUserCredential
type KeycloakUserCredentialStatus struct {
	// Ready indicates if the credentials are synchronized
	Ready bool `json:"ready"`

	// Status is a human-readable status message
	// +optional
	Status string `json:"status,omitempty"`

	// Message contains additional information
	// +optional
	Message string `json:"message,omitempty"`

	// ResourcePath is the Keycloak API path for the user
	// +optional
	ResourcePath string `json:"resourcePath,omitempty"`

	// Instance contains the resolved instance reference
	// +optional
	Instance *InstanceRef `json:"instance,omitempty"`

	// Realm contains the resolved realm reference
	// +optional
	Realm *RealmRef `json:"realm,omitempty"`

	// SecretCreated indicates if the secret was created by the operator
	// +optional
	SecretCreated bool `json:"secretCreated,omitempty"`

	// ObservedGeneration is the generation of the spec that was last processed
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// PasswordHash is a hash of the last synchronized password (for change detection)
	// +optional
	PasswordHash string `json:"passwordHash,omitempty"`

	// SecretResourceVersion is the resource version of the secret when last synced
	// +optional
	SecretResourceVersion string `json:"secretResourceVersion,omitempty"`

	// Conditions represent the latest available observations
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type=boolean,JSONPath=`.status.ready`,description="Whether the credentials are synchronized"
// +kubebuilder:printcolumn:name="Status",type=string,JSONPath=`.status.status`,description="Status message"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:resource:shortName=kcuc,categories={keycloak,all}

// KeycloakUserCredential manages credentials for a KeycloakUser
type KeycloakUserCredential struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   KeycloakUserCredentialSpec   `json:"spec,omitempty"`
	Status KeycloakUserCredentialStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// KeycloakUserCredentialList contains a list of KeycloakUserCredential
type KeycloakUserCredentialList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []KeycloakUserCredential `json:"items"`
}

func init() {
	SchemeBuilder.Register(&KeycloakUserCredential{}, &KeycloakUserCredentialList{})
}

// GetUserRef returns the user reference
func (c *KeycloakUserCredential) GetUserRef() ResourceRef {
	return c.Spec.UserRef
}
