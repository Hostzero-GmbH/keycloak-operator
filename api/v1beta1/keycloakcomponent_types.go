package v1beta1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// ConfigSecretRefMapping injects one Secret key into definition.config under
// a different key name.
// +kubebuilder:validation:XValidation:rule="has(self.name) != has(self.secretName)",message="exactly one of name or secretName (deprecated) must be set"
type ConfigSecretRefMapping struct {
	// Name of the Kubernetes Secret in the same namespace
	// +kubebuilder:validation:MinLength=1
	// +optional
	Name string `json:"name,omitempty"`

	// SecretName is the name of the Kubernetes Secret in the same namespace.
	//
	// Deprecated: use name. SecretName keeps working in v1beta1 and will be
	// removed in the next API version.
	// +kubebuilder:validation:MinLength=1
	// +optional
	SecretName string `json:"secretName,omitempty"`

	// Key is the key within the Secret that holds the value
	// +kubebuilder:validation:MinLength=1
	Key string `json:"key"`

	// ConfigKey is the target key in definition.config
	// +kubebuilder:validation:MinLength=1
	ConfigKey string `json:"configKey"`
}

// SecretRefName returns the name of the referenced Secret: name, or the
// deprecated secretName when name is not set.
func (m *ConfigSecretRefMapping) SecretRefName() string {
	if m.Name != "" {
		return m.Name
	}
	return m.SecretName
}

// UsesDeprecatedSecretName reports whether the deprecated secretName is set.
func (m *ConfigSecretRefMapping) UsesDeprecatedSecretName() bool {
	return m.SecretName != ""
}

// KeycloakComponentSpec defines the desired state of KeycloakComponent
// +kubebuilder:validation:XValidation:rule="(has(self.realmRef) ? 1 : 0) + (has(self.clusterRealmRef) ? 1 : 0) + (has(self.parentComponentRef) ? 1 : 0) == 1",message="exactly one of realmRef, clusterRealmRef, or parentComponentRef must be set"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.name) || self.name == oldSelf.name",message="spec.name is immutable once set"
// +kubebuilder:validation:XValidation:rule="has(self.parentComponentRef) == has(oldSelf.parentComponentRef) && (!has(self.parentComponentRef) || self.parentComponentRef.name == oldSelf.parentComponentRef.name)",message="spec.parentComponentRef is immutable"
type KeycloakComponentSpec struct {
	// RealmRef is a reference to a KeycloakRealm for top-level components
	// One of realmRef, clusterRealmRef, or parentComponentRef must be specified
	// +optional
	RealmRef *ResourceRef `json:"realmRef,omitempty"`

	// ClusterRealmRef is a reference to a ClusterKeycloakRealm for top-level components
	// One of realmRef, clusterRealmRef, or parentComponentRef must be specified
	// +optional
	ClusterRealmRef *ClusterResourceRef `json:"clusterRealmRef,omitempty"`

	// ParentComponentRef is a reference to a parent KeycloakComponent in the same
	// namespace for sub-components, e.g. an LDAP mapper under its user federation
	// provider. The parent's Keycloak ID is injected as definition.parentId and
	// the realm is derived from the parent chain, so realmRef and clusterRealmRef
	// must not be set alongside it. Mutually exclusive with definition.parentId
	// and immutable.
	// One of realmRef, clusterRealmRef, or parentComponentRef must be specified
	// +optional
	ParentComponentRef *ResourceRef `json:"parentComponentRef,omitempty"`

	// Name is the component name in Keycloak. Immutable once set. The
	// providerType is set in spec.definition.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name *string `json:"name,omitempty"`

	// ConfigSecretRef is a reference to a Kubernetes Secret whose data entries
	// are merged into definition.config before syncing to Keycloak. Each secret
	// value is wrapped as a single-element list to match ComponentRepresentation
	// config (map[string][]string). Secret values take precedence over values
	// specified inline in definition.config.
	// +optional
	ConfigSecretRef *ConfigSecretRef `json:"configSecretRef,omitempty"`

	// ConfigSecretRefs maps individual Secret keys to config keys in
	// definition.config, for Secrets whose key names differ from Keycloak's
	// (e.g. cert-manager's tls.key -> privateKey). Each value is injected as a
	// single-element list. A config key that is already set, inline or via
	// configSecretRef, cannot also be set here.
	// +listType=map
	// +listMapKey=configKey
	// +optional
	ConfigSecretRefs []ConfigSecretRefMapping `json:"configSecretRefs,omitempty"`

	// Definition contains the Keycloak ComponentRepresentation. Set the component
	// name via spec.name.
	// +kubebuilder:validation:Required
	// +kubebuilder:pruning:PreserveUnknownFields
	Definition runtime.RawExtension `json:"definition"`
}

// KeycloakComponentStatus defines the observed state of KeycloakComponent
type KeycloakComponentStatus struct {
	// Ready indicates if the component is ready
	Ready bool `json:"ready"`

	// Status is a human-readable status message
	// +optional
	Status string `json:"status,omitempty"`

	// Message contains additional information
	// +optional
	Message string `json:"message,omitempty"`

	// ResourcePath is the Keycloak API path for this component
	// +optional
	ResourcePath string `json:"resourcePath,omitempty"`

	// ComponentID is the Keycloak internal component ID
	// +optional
	ComponentID string `json:"componentID,omitempty"`

	// ComponentName is the component name in Keycloak
	// +optional
	ComponentName string `json:"componentName,omitempty"`

	// ProviderType is the component provider type
	// +optional
	ProviderType string `json:"providerType,omitempty"`

	// LastAppliedDefinitionHash is a hash of the last successfully applied
	// definition (after secret merging). Keycloak masks secret config values
	// on read, so this is the only way to detect that the desired secret
	// changed and must be pushed.
	// +optional
	LastAppliedDefinitionHash string `json:"lastAppliedDefinitionHash,omitempty"`

	// Instance contains the resolved instance reference
	// +optional
	Instance *InstanceRef `json:"instance,omitempty"`

	// Realm contains the resolved realm reference
	// +optional
	Realm *RealmRef `json:"realm,omitempty"`

	// ObservedGeneration is the generation of the spec that was last processed
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions represent the latest available observations
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type=boolean,JSONPath=`.status.ready`,description="Whether the component is ready"
// +kubebuilder:printcolumn:name="Name",type=string,JSONPath=`.status.componentName`,description="Component name"
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.status.providerType`,description="Provider type"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:resource:shortName=kcco,categories={keycloak,all}

// KeycloakComponent defines a component within a KeycloakRealm
type KeycloakComponent struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   KeycloakComponentSpec   `json:"spec,omitempty"`
	Status KeycloakComponentStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// KeycloakComponentList contains a list of KeycloakComponent
type KeycloakComponentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []KeycloakComponent `json:"items"`
}

func init() {
	SchemeBuilder.Register(&KeycloakComponent{}, &KeycloakComponentList{})
}

// GetRealmRef returns the realm reference (nil if using clusterRealmRef)
func (c *KeycloakComponent) GetRealmRef() *ResourceRef {
	return c.Spec.RealmRef
}

// GetClusterRealmRef returns the cluster realm reference (nil if using realmRef)
func (c *KeycloakComponent) GetClusterRealmRef() *ClusterResourceRef {
	return c.Spec.ClusterRealmRef
}

// UsesClusterRealm returns true if this component references a ClusterKeycloakRealm
func (c *KeycloakComponent) UsesClusterRealm() bool {
	return c.Spec.ClusterRealmRef != nil
}
