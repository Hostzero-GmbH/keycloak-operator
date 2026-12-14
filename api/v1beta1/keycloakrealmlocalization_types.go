package v1beta1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// KeycloakRealmLocalizationSpec defines the desired state of KeycloakRealmLocalization
// +kubebuilder:validation:XValidation:rule="has(self.realmRef) != has(self.clusterRealmRef)",message="exactly one of realmRef or clusterRealmRef must be set"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.locale) || self.locale == oldSelf.locale",message="spec.locale is immutable once set"
type KeycloakRealmLocalizationSpec struct {
	// RealmRef is a reference to a KeycloakRealm
	// One of realmRef or clusterRealmRef must be specified
	// +optional
	RealmRef *ResourceRef `json:"realmRef,omitempty"`

	// ClusterRealmRef is a reference to a ClusterKeycloakRealm
	// One of realmRef or clusterRealmRef must be specified
	// +optional
	ClusterRealmRef *ClusterResourceRef `json:"clusterRealmRef,omitempty"`

	// Locale is the locale whose realm overrides this resource manages, e.g.
	// "de" or "pt-BR". Immutable once set.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9]+([_-][A-Za-z0-9]+)*$`
	Locale *string `json:"locale,omitempty"`

	// Texts is the complete set of realm overrides for the locale, keyed by
	// message key. Keys present in Keycloak but not listed here are removed,
	// so the resource owns every override of its locale. An empty or missing
	// map removes all overrides of the locale.
	// +optional
	Texts map[string]string `json:"texts,omitempty"`
}

// KeycloakRealmLocalizationStatus defines the observed state of KeycloakRealmLocalization
type KeycloakRealmLocalizationStatus struct {
	// Ready indicates if the realm overrides are synchronized
	Ready bool `json:"ready"`

	// Status is a human-readable status message
	// +optional
	Status string `json:"status,omitempty"`

	// Message contains additional information
	// +optional
	Message string `json:"message,omitempty"`

	// ResourcePath is the Keycloak API path for this locale's realm overrides
	// +optional
	ResourcePath string `json:"resourcePath,omitempty"`

	// Locale is the locale whose realm overrides are synchronized
	// +optional
	Locale string `json:"locale,omitempty"`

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
// +kubebuilder:printcolumn:name="Ready",type=boolean,JSONPath=`.status.ready`,description="Whether the realm overrides are ready"
// +kubebuilder:printcolumn:name="Locale",type=string,JSONPath=`.status.locale`,description="Locale"
// +kubebuilder:printcolumn:name="Status",type=string,JSONPath=`.status.status`,description="Status message"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:resource:shortName=kcrl,categories={keycloak,all}

// KeycloakRealmLocalization manages the realm overrides (localization texts)
// of one locale within a Keycloak realm
type KeycloakRealmLocalization struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   KeycloakRealmLocalizationSpec   `json:"spec,omitempty"`
	Status KeycloakRealmLocalizationStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// KeycloakRealmLocalizationList contains a list of KeycloakRealmLocalization
type KeycloakRealmLocalizationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []KeycloakRealmLocalization `json:"items"`
}

func init() {
	SchemeBuilder.Register(&KeycloakRealmLocalization{}, &KeycloakRealmLocalizationList{})
}

// GetRealmRef returns the realm reference (nil if using clusterRealmRef)
func (r *KeycloakRealmLocalization) GetRealmRef() *ResourceRef {
	return r.Spec.RealmRef
}

// GetClusterRealmRef returns the cluster realm reference (nil if using realmRef)
func (r *KeycloakRealmLocalization) GetClusterRealmRef() *ClusterResourceRef {
	return r.Spec.ClusterRealmRef
}

// UsesClusterRealm returns true if this resource references a ClusterKeycloakRealm
func (r *KeycloakRealmLocalization) UsesClusterRealm() bool {
	return r.Spec.ClusterRealmRef != nil
}
