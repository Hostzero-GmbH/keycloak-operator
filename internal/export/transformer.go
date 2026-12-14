package export

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	keycloakv1beta1 "github.com/Hostzero-GmbH/keycloak-operator/api/v1beta1"
)

// TransformerOptions configures the transformer
type TransformerOptions struct {
	TargetNamespace string
	InstanceRef     string
	RealmRef        string
}

// Transformer transforms Keycloak JSON to CRD structs
type Transformer struct {
	opts TransformerOptions
	// identityProviderOrganizations maps an identity provider alias to the
	// Kubernetes object name of the organization it is linked to (the name
	// TransformOrganization would emit, sanitizeName(org.name)).
	identityProviderOrganizations map[string]string
}

// NewTransformer creates a new transformer
func NewTransformer(opts TransformerOptions) *Transformer {
	return &Transformer{opts: opts}
}

// SetIdentityProviderOrganizations supplies an identity provider alias →
// organization CR name map used to emit spec.organizationRef. The map is
// built from GET /organizations/{org}/identity-providers, the only view of the
// link that every Keycloak version reports (26.8 no longer returns
// organizationId on the identity provider itself).
func (t *Transformer) SetIdentityProviderOrganizations(byAlias map[string]string) {
	t.identityProviderOrganizations = byAlias
}

// TransformRealm transforms a realm JSON to KeycloakRealm
func (t *Transformer) TransformRealm(raw json.RawMessage, realmName string) (ExportedResource, error) {
	// Remove server-managed fields, plus the nested collections the realm CRD
	// rejects: each is exported as its own CRD, and Keycloak versions before 26
	// still inline identityProviders/identityProviderMappers on the realm GET.
	fields := append([]string{"id"}, keycloakv1beta1.RealmNestedCollectionKeys()...)
	definition := removeServerFields(raw, fields...)

	realm := &keycloakv1beta1.KeycloakRealm{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "keycloak.hostzero.com/v1beta1",
			Kind:       "KeycloakRealm",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      sanitizeName(realmName),
			Namespace: t.opts.TargetNamespace,
		},
		Spec: keycloakv1beta1.KeycloakRealmSpec{
			InstanceRef: &keycloakv1beta1.ResourceRef{
				Name: t.opts.InstanceRef,
			},
			RealmName:  strPtr(realmName),
			Definition: runtime.RawExtension{Raw: definition},
		},
	}

	return ExportedResource{
		Kind:       "KeycloakRealm",
		Name:       realm.Name,
		APIVersion: "keycloak.hostzero.com/v1beta1",
		Object:     realm,
	}, nil
}

// realmLocalizationName is the realm reference plus the locale, so the
// resources of several realms can share a namespace. With disambiguate, a
// short hash of the locale is appended for locales whose sanitized names
// collide.
func realmLocalizationName(realmRef, locale string, disambiguate bool) string {
	name := sanitizeName(realmRef + "-" + locale)
	if !disambiguate {
		return name
	}
	sum := sha256.Sum256([]byte(locale))
	suffix := hex.EncodeToString(sum[:])[:8]
	if maxBase := 63 - len(suffix) - 1; len(name) > maxBase {
		name = strings.TrimRight(name[:maxBase], "-")
	}
	return name + "-" + suffix
}

// TransformRealmLocalization builds the KeycloakRealmLocalization named name
// for the realm overrides of one locale.
func (t *Transformer) TransformRealmLocalization(name, locale string, texts map[string]string) ExportedResource {
	localization := &keycloakv1beta1.KeycloakRealmLocalization{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "keycloak.hostzero.com/v1beta1",
			Kind:       "KeycloakRealmLocalization",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: t.opts.TargetNamespace,
		},
		Spec: keycloakv1beta1.KeycloakRealmLocalizationSpec{
			RealmRef: &keycloakv1beta1.ResourceRef{
				Name: t.opts.RealmRef,
			},
			Locale: strPtr(locale),
			Texts:  texts,
		},
	}

	return ExportedResource{
		Kind:       "KeycloakRealmLocalization",
		Name:       localization.Name,
		APIVersion: "keycloak.hostzero.com/v1beta1",
		Object:     localization,
	}
}

// TransformClient transforms a client JSON to KeycloakClient
func (t *Transformer) TransformClient(raw json.RawMessage, clientID string) (ExportedResource, error) {
	// Parse client to check if it's confidential
	var parsed struct {
		PublicClient bool `json:"publicClient"`
		BearerOnly   bool `json:"bearerOnly"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ExportedResource{}, err
	}

	// Remove server-managed fields, secrets, protocolMappers (own CRD) and the
	// scope assignments, which have typed spec fields.
	definition := removeServerFields(raw, "id", "secret", "registrationAccessToken", "protocolMappers",
		"defaultClientScopes", "optionalClientScopes")

	client := &keycloakv1beta1.KeycloakClient{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "keycloak.hostzero.com/v1beta1",
			Kind:       "KeycloakClient",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      sanitizeName(clientID),
			Namespace: t.opts.TargetNamespace,
		},
		Spec: keycloakv1beta1.KeycloakClientSpec{
			RealmRef: &keycloakv1beta1.ResourceRef{
				Name: t.opts.RealmRef,
			},
			ClientId:             strPtr(clientID),
			Definition:           &runtime.RawExtension{Raw: definition},
			DefaultClientScopes:  clientScopeNames(raw, "defaultClientScopes"),
			OptionalClientScopes: clientScopeNames(raw, "optionalClientScopes"),
		},
	}

	// Add clientSecretRef for confidential clients (not public, not bearer-only)
	if !parsed.PublicClient && !parsed.BearerOnly {
		client.Spec.ClientSecretRef = &keycloakv1beta1.ClientSecretRefSpec{
			Name: sanitizeName(clientID) + "-secret",
		}
	}

	return ExportedResource{
		Kind:       "KeycloakClient",
		Name:       client.Name,
		APIVersion: "keycloak.hostzero.com/v1beta1",
		Object:     client,
	}, nil
}

// TransformClientScope transforms a client scope JSON to KeycloakClientScope
func (t *Transformer) TransformClientScope(raw json.RawMessage) (ExportedResource, error) {
	var parsed struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ExportedResource{}, err
	}

	// Remove server-managed fields and protocolMappers (own CRD).
	definition := removeServerFields(raw, "id", "protocolMappers")

	scope := &keycloakv1beta1.KeycloakClientScope{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "keycloak.hostzero.com/v1beta1",
			Kind:       "KeycloakClientScope",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      sanitizeName(parsed.Name),
			Namespace: t.opts.TargetNamespace,
		},
		Spec: keycloakv1beta1.KeycloakClientScopeSpec{
			RealmRef: &keycloakv1beta1.ResourceRef{
				Name: t.opts.RealmRef,
			},
			Name:       strPtr(parsed.Name),
			Definition: runtime.RawExtension{Raw: definition},
		},
	}

	return ExportedResource{
		Kind:       "KeycloakClientScope",
		Name:       scope.Name,
		APIVersion: "keycloak.hostzero.com/v1beta1",
		Object:     scope,
	}, nil
}

// TransformUser transforms a user JSON to KeycloakUser. groupPaths are the
// user's group memberships as absolute paths; when non-empty they become
// spec.groups, otherwise spec.groups is left unset so the operator does not
// manage memberships for that user.
func (t *Transformer) TransformUser(raw json.RawMessage, groupPaths []string) (ExportedResource, error) {
	var parsed struct {
		Username        string   `json:"username"`
		RequiredActions []string `json:"requiredActions"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ExportedResource{}, err
	}

	// Remove server-managed fields, secrets, and the keys that live in typed
	// spec fields: roles, groups and required actions. Keycloak returns
	// requiredActions for every user, and KeycloakUser rejects the key in
	// spec.definition.
	definition := removeServerFields(raw, "id", "createdTimestamp", "credentials", "federatedIdentities", "access", "realmRoles", "clientRoles", "groups", "requiredActions")

	user := &keycloakv1beta1.KeycloakUser{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "keycloak.hostzero.com/v1beta1",
			Kind:       "KeycloakUser",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      sanitizeName(parsed.Username),
			Namespace: t.opts.TargetNamespace,
		},
		Spec: keycloakv1beta1.KeycloakUserSpec{
			RealmRef: &keycloakv1beta1.ResourceRef{
				Name: t.opts.RealmRef,
			},
			Username:   strPtr(parsed.Username),
			Definition: &runtime.RawExtension{Raw: definition},
		},
	}
	if len(groupPaths) > 0 {
		groups := append([]string(nil), groupPaths...)
		user.Spec.Groups = &groups
	}
	// Actions the user has not completed yet are queued again when the
	// exported user is created somewhere else.
	if len(parsed.RequiredActions) > 0 {
		user.Spec.InitialRequiredActions = append([]string(nil), parsed.RequiredActions...)
	}

	return ExportedResource{
		Kind:       "KeycloakUser",
		Name:       user.Name,
		APIVersion: "keycloak.hostzero.com/v1beta1",
		Object:     user,
	}, nil
}

// TransformGroup transforms a group JSON to KeycloakGroup
func (t *Transformer) TransformGroup(raw json.RawMessage, parentGroupName string) (ExportedResource, error) {
	var parsed struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ExportedResource{}, err
	}

	// Remove server-managed fields and subgroups (exported separately).
	// parentId is the parent's Keycloak UUID (Keycloak 23+ returns it on
	// subgroups); the placement is carried by parentGroupRef instead.
	definition := removeServerFields(raw, "id", "subGroups", "path", "parentId")

	name := parsed.Name
	if parentGroupName != "" {
		name = parentGroupName + "-" + parsed.Name
	}

	group := &keycloakv1beta1.KeycloakGroup{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "keycloak.hostzero.com/v1beta1",
			Kind:       "KeycloakGroup",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      sanitizeName(name),
			Namespace: t.opts.TargetNamespace,
		},
		Spec: keycloakv1beta1.KeycloakGroupSpec{
			Name:       strPtr(parsed.Name),
			Definition: runtime.RawExtension{Raw: definition},
		},
	}

	// A group names exactly one parent: the realm for top-level groups, the
	// parent group for subgroups (the realm is derived from it).
	if parentGroupName != "" {
		group.Spec.ParentGroupRef = &keycloakv1beta1.ResourceRef{
			Name: sanitizeName(parentGroupName),
		}
	} else {
		group.Spec.RealmRef = &keycloakv1beta1.ResourceRef{
			Name: t.opts.RealmRef,
		}
	}

	return ExportedResource{
		Kind:       "KeycloakGroup",
		Name:       group.Name,
		APIVersion: "keycloak.hostzero.com/v1beta1",
		Object:     group,
	}, nil
}

// TransformRole transforms a role JSON to KeycloakRole
func (t *Transformer) TransformRole(raw json.RawMessage, clientID, clientUUID string) (ExportedResource, error) {
	var parsed struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ExportedResource{}, err
	}

	// Remove server-managed fields
	definition := removeServerFields(raw, "id", "containerId")

	name := parsed.Name
	if clientID != "" {
		name = clientID + "-" + parsed.Name
	}

	role := &keycloakv1beta1.KeycloakRole{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "keycloak.hostzero.com/v1beta1",
			Kind:       "KeycloakRole",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      sanitizeName(name),
			Namespace: t.opts.TargetNamespace,
		},
		Spec: keycloakv1beta1.KeycloakRoleSpec{
			Name:       strPtr(parsed.Name),
			Definition: runtime.RawExtension{Raw: definition},
		},
	}

	// Add client reference if this is a client role
	// A role names exactly one parent: the realm for realm roles, the client
	// for client roles (the realm is derived from it).
	if clientID != "" {
		role.Spec.ClientRef = &keycloakv1beta1.ResourceRef{
			Name: sanitizeName(clientID),
		}
	} else {
		role.Spec.RealmRef = &keycloakv1beta1.ResourceRef{
			Name: t.opts.RealmRef,
		}
	}

	return ExportedResource{
		Kind:       "KeycloakRole",
		Name:       role.Name,
		APIVersion: "keycloak.hostzero.com/v1beta1",
		Object:     role,
	}, nil
}

// TransformIdentityProvider transforms an identity provider JSON to KeycloakIdentityProvider
func (t *Transformer) TransformIdentityProvider(raw json.RawMessage) (ExportedResource, error) {
	var parsed struct {
		Alias string `json:"alias"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ExportedResource{}, err
	}

	// Remove sensitive/server-managed fields. organizationId (Keycloak < 26.8)
	// and organizationLinks (26.8+, one entry per linked organization with
	// its UUID and membership settings) carry realm-specific organization
	// UUIDs; the link is expressed as spec.organizationRef instead and the
	// controller rejects both fields in definition.
	definition := removeServerFields(raw, "internalId", "config.clientSecret", "organizationId", "organizationLinks")

	idp := &keycloakv1beta1.KeycloakIdentityProvider{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "keycloak.hostzero.com/v1beta1",
			Kind:       "KeycloakIdentityProvider",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      sanitizeName(parsed.Alias),
			Namespace: t.opts.TargetNamespace,
		},
		Spec: keycloakv1beta1.KeycloakIdentityProviderSpec{
			RealmRef: &keycloakv1beta1.ResourceRef{
				Name: t.opts.RealmRef,
			},
			Alias:      strPtr(parsed.Alias),
			Definition: runtime.RawExtension{Raw: definition},
		},
	}

	if name, ok := t.identityProviderOrganizations[parsed.Alias]; ok && name != "" {
		idp.Spec.OrganizationRef = &keycloakv1beta1.ResourceRef{Name: name}
	}

	return ExportedResource{
		Kind:       "KeycloakIdentityProvider",
		Name:       idp.Name,
		APIVersion: "keycloak.hostzero.com/v1beta1",
		Object:     idp,
	}, nil
}

// TransformIdentityProviderMapper transforms an identity provider mapper JSON
// to KeycloakIdentityProviderMapper.
func (t *Transformer) TransformIdentityProviderMapper(raw json.RawMessage, alias string) (ExportedResource, error) {
	var parsed struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ExportedResource{}, err
	}

	definition := removeServerFields(raw, "id")

	mapper := &keycloakv1beta1.KeycloakIdentityProviderMapper{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "keycloak.hostzero.com/v1beta1",
			Kind:       "KeycloakIdentityProviderMapper",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      sanitizeName(alias + "-" + parsed.Name),
			Namespace: t.opts.TargetNamespace,
		},
		Spec: keycloakv1beta1.KeycloakIdentityProviderMapperSpec{
			IdentityProviderRef: keycloakv1beta1.ResourceRef{
				Name: sanitizeName(alias),
			},
			Name:       strPtr(parsed.Name),
			Definition: runtime.RawExtension{Raw: definition},
		},
	}

	return ExportedResource{
		Kind:       "KeycloakIdentityProviderMapper",
		Name:       mapper.Name,
		APIVersion: "keycloak.hostzero.com/v1beta1",
		Object:     mapper,
	}, nil
}

// TransformComponent transforms a component JSON to KeycloakComponent
// componentResourceName returns the CR name for a component: the short
// provider type and the component name, prefixed with the parent component's
// CR name for sub-components. Mapper names repeat across providers (every
// LDAP provider has a "username" mapper), so the prefix is what keeps
// sibling sub-components apart, the same way nested groups are named.
func componentResourceName(parentResourceName, providerType, name string) string {
	if providerType != "" {
		parts := strings.Split(providerType, ".")
		name = parts[len(parts)-1] + "-" + name
	}
	if parentResourceName != "" {
		name = parentResourceName + "-" + name
	}
	return sanitizeName(name)
}

// TransformComponent transforms a component JSON to KeycloakComponent.
// parentResourceName is the CR name of the parent component for a
// sub-component (e.g. an LDAP mapper), or empty for a realm-level component.
func (t *Transformer) TransformComponent(raw json.RawMessage, parentResourceName string) (ExportedResource, error) {
	var parsed struct {
		Name         string `json:"name"`
		ProviderType string `json:"providerType"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ExportedResource{}, err
	}

	// Remove server-managed fields and sensitive config. parentId is dropped
	// for sub-components too: the controller injects it from parentComponentRef.
	definition := removeServerFields(raw, "id", "parentId", "config.bindCredential")

	component := &keycloakv1beta1.KeycloakComponent{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "keycloak.hostzero.com/v1beta1",
			Kind:       "KeycloakComponent",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      componentResourceName(parentResourceName, parsed.ProviderType, parsed.Name),
			Namespace: t.opts.TargetNamespace,
		},
		Spec: keycloakv1beta1.KeycloakComponentSpec{
			Name:       strPtr(parsed.Name),
			Definition: runtime.RawExtension{Raw: definition},
		},
	}

	// A sub-component names its parent; the realm is derived from the parent
	// chain, so realmRef must not be set alongside parentComponentRef.
	if parentResourceName != "" {
		component.Spec.ParentComponentRef = &keycloakv1beta1.ResourceRef{Name: parentResourceName}
	} else {
		component.Spec.RealmRef = &keycloakv1beta1.ResourceRef{Name: t.opts.RealmRef}
	}

	return ExportedResource{
		Kind:       "KeycloakComponent",
		Name:       component.Name,
		APIVersion: "keycloak.hostzero.com/v1beta1",
		Object:     component,
	}, nil
}

// TransformOrganization transforms an organization JSON to KeycloakOrganization
func (t *Transformer) TransformOrganization(raw json.RawMessage) (ExportedResource, error) {
	var parsed struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ExportedResource{}, err
	}

	// Remove server-managed fields
	definition := removeServerFields(raw, "id")

	org := &keycloakv1beta1.KeycloakOrganization{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "keycloak.hostzero.com/v1beta1",
			Kind:       "KeycloakOrganization",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      sanitizeName(parsed.Name),
			Namespace: t.opts.TargetNamespace,
		},
		Spec: keycloakv1beta1.KeycloakOrganizationSpec{
			RealmRef: &keycloakv1beta1.ResourceRef{
				Name: t.opts.RealmRef,
			},
			Name:       strPtr(parsed.Name),
			Definition: runtime.RawExtension{Raw: definition},
		},
	}

	return ExportedResource{
		Kind:       "KeycloakOrganization",
		Name:       org.Name,
		APIVersion: "keycloak.hostzero.com/v1beta1",
		Object:     org,
	}, nil
}

// TransformProtocolMapper transforms a protocol mapper JSON to KeycloakProtocolMapper
func (t *Transformer) TransformProtocolMapper(raw json.RawMessage, clientID, scopeName string) (ExportedResource, error) {
	var parsed struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ExportedResource{}, err
	}

	// Remove server-managed fields
	definition := removeServerFields(raw, "id")

	// Create unique name
	var name string
	var parentRef string
	if clientID != "" {
		name = clientID + "-" + parsed.Name
		parentRef = sanitizeName(clientID)
	} else {
		name = scopeName + "-" + parsed.Name
		parentRef = sanitizeName(scopeName)
	}

	mapper := &keycloakv1beta1.KeycloakProtocolMapper{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "keycloak.hostzero.com/v1beta1",
			Kind:       "KeycloakProtocolMapper",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      sanitizeName(name),
			Namespace: t.opts.TargetNamespace,
		},
		Spec: keycloakv1beta1.KeycloakProtocolMapperSpec{
			Name:       strPtr(parsed.Name),
			Definition: runtime.RawExtension{Raw: definition},
		},
	}

	if clientID != "" {
		mapper.Spec.ClientRef = &keycloakv1beta1.ResourceRef{
			Name: parentRef,
		}
	} else {
		mapper.Spec.ClientScopeRef = &keycloakv1beta1.ResourceRef{
			Name: parentRef,
		}
	}

	return ExportedResource{
		Kind:       "KeycloakProtocolMapper",
		Name:       mapper.Name,
		APIVersion: "keycloak.hostzero.com/v1beta1",
		Object:     mapper,
	}, nil
}

// TransformRoleMapping creates a KeycloakRoleMapping
func (t *Transformer) TransformRoleMapping(subjectType, subjectName, roleName, clientID, clientUUID string) (ExportedResource, error) {
	// Create unique name
	name := subjectName + "-" + roleName
	if clientID != "" {
		name = subjectName + "-" + clientID + "-" + roleName
	}

	mapping := &keycloakv1beta1.KeycloakRoleMapping{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "keycloak.hostzero.com/v1beta1",
			Kind:       "KeycloakRoleMapping",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      sanitizeName(name),
			Namespace: t.opts.TargetNamespace,
		},
		Spec: keycloakv1beta1.KeycloakRoleMappingSpec{},
	}

	// Set subject
	subjectRef := &keycloakv1beta1.ResourceRef{
		Name: sanitizeName(subjectName),
	}
	if subjectType == "user" {
		mapping.Spec.Subject = keycloakv1beta1.RoleMappingSubject{
			UserRef: subjectRef,
		}
	} else {
		mapping.Spec.Subject = keycloakv1beta1.RoleMappingSubject{
			GroupRef: subjectRef,
		}
	}

	// Set role reference
	roleRefName := roleName
	if clientID != "" {
		roleRefName = clientID + "-" + roleName
	}
	mapping.Spec.RoleRef = &keycloakv1beta1.ResourceRef{
		Name: sanitizeName(roleRefName),
	}

	return ExportedResource{
		Kind:       "KeycloakRoleMapping",
		Name:       mapping.Name,
		APIVersion: "keycloak.hostzero.com/v1beta1",
		Object:     mapping,
	}, nil
}

// sanitizeName converts a name to a valid Kubernetes resource name
func sanitizeName(name string) string {
	// Convert to lowercase
	name = strings.ToLower(name)

	// Replace invalid characters with dashes
	re := regexp.MustCompile(`[^a-z0-9-]`)
	name = re.ReplaceAllString(name, "-")

	// Remove leading/trailing dashes
	name = strings.Trim(name, "-")

	// Collapse multiple dashes
	re = regexp.MustCompile(`-+`)
	name = re.ReplaceAllString(name, "-")

	// Truncate to 63 characters (Kubernetes name limit)
	if len(name) > 63 {
		name = name[:63]
		// Remove trailing dash after truncation
		name = strings.TrimRight(name, "-")
	}

	// Ensure name is not empty
	if name == "" {
		name = "unnamed"
	}

	return name
}

// clientScopeNames returns the scope names under key in a client
// representation, sorted so that repeated exports produce the same manifest
// (Keycloak returns them in no fixed order). It returns nil when the
// representation has no such list, which leaves the spec field unset.
func clientScopeNames(raw json.RawMessage, key string) *[]string {
	var data map[string]json.RawMessage
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil
	}
	value, ok := data[key]
	if !ok || string(value) == "null" {
		return nil
	}
	names := []string{}
	if err := json.Unmarshal(value, &names); err != nil {
		return nil
	}
	sort.Strings(names)
	return &names
}

// removeServerFields removes specified fields from JSON
func removeServerFields(raw json.RawMessage, fields ...string) json.RawMessage {
	var data map[string]interface{}
	if err := json.Unmarshal(raw, &data); err != nil {
		return raw
	}

	for _, field := range fields {
		// Handle nested fields (e.g., "config.clientSecret")
		parts := strings.Split(field, ".")
		if len(parts) == 1 {
			delete(data, field)
		} else {
			// Navigate to nested field
			current := data
			for i := 0; i < len(parts)-1; i++ {
				if nested, ok := current[parts[i]].(map[string]interface{}); ok {
					current = nested
				} else {
					current = nil
					break
				}
			}
			if current != nil {
				delete(current, parts[len(parts)-1])
			}
		}
	}

	result, err := json.Marshal(data)
	if err != nil {
		return raw
	}

	return result
}

func strPtr(s string) *string {
	return &s
}
