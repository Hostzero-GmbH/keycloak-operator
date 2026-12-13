package v1beta1

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func TestCRDReferenceChoiceValidation(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatalf("add client-go scheme: %v", err)
	}
	if err := AddToScheme(scheme); err != nil {
		t.Fatalf("add keycloak scheme: %v", err)
	}

	testEnv := &envtest.Environment{
		CRDDirectoryPaths: []string{filepath.Join("..", "..", "config", "crd", "bases")},
	}
	cfg, err := testEnv.Start()
	if err != nil {
		t.Fatalf("start envtest: %v", err)
	}
	t.Cleanup(func() {
		if err := testEnv.Stop(); err != nil {
			t.Fatalf("stop envtest: %v", err)
		}
	})

	k8sClient, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatalf("create client: %v", err)
	}

	const namespace = "crd-validation"
	if err := k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	clientRef := &ResourceRef{Name: "client"}
	clientID := "client-id"
	mapperName := "mapper"
	groupName := "group"

	tests := []struct {
		name        string
		object      client.Object
		wantErrText string
	}{
		{
			name: "KeycloakClient accepts exactly one realm reference",
			object: &KeycloakClient{
				ObjectMeta: metav1.ObjectMeta{Name: "client-valid", Namespace: namespace},
				Spec:       KeycloakClientSpec{ClientId: &clientID, RealmRef: &ResourceRef{Name: "realm"}},
			},
		},
		{
			name: "KeycloakClient rejects missing realm reference",
			object: &KeycloakClient{
				ObjectMeta: metav1.ObjectMeta{Name: "client-missing", Namespace: namespace},
				Spec:       KeycloakClientSpec{ClientId: &clientID},
			},
			wantErrText: "exactly one of realmRef or clusterRealmRef must be set",
		},
		{
			name: "KeycloakClient rejects both realm references",
			object: &KeycloakClient{
				ObjectMeta: metav1.ObjectMeta{Name: "client-both", Namespace: namespace},
				Spec: KeycloakClientSpec{
					ClientId:        &clientID,
					RealmRef:        &ResourceRef{Name: "realm"},
					ClusterRealmRef: &ClusterResourceRef{Name: "cluster-realm"},
				},
			},
			wantErrText: "exactly one of realmRef or clusterRealmRef must be set",
		},
		{
			name: "KeycloakUser accepts exactly one user target",
			object: &KeycloakUser{
				ObjectMeta: metav1.ObjectMeta{Name: "user-valid", Namespace: namespace},
				Spec:       KeycloakUserSpec{ClientRef: clientRef},
			},
		},
		{
			name: "KeycloakUser rejects multiple user targets",
			object: &KeycloakUser{
				ObjectMeta: metav1.ObjectMeta{Name: "user-both", Namespace: namespace},
				Spec: KeycloakUserSpec{
					RealmRef:  &ResourceRef{Name: "realm"},
					ClientRef: clientRef,
				},
			},
			wantErrText: "exactly one of realmRef, clusterRealmRef, or clientRef must be set",
		},
		{
			name: "KeycloakProtocolMapper rejects both parents",
			object: &KeycloakProtocolMapper{
				ObjectMeta: metav1.ObjectMeta{Name: "mapper-both", Namespace: namespace},
				Spec: KeycloakProtocolMapperSpec{
					Name:           &mapperName,
					ClientRef:      clientRef,
					ClientScopeRef: &ResourceRef{Name: "scope"},
					Definition:     runtime.RawExtension{Raw: []byte(`{"name":"mapper"}`)},
				},
			},
			wantErrText: "exactly one of clientRef or clientScopeRef must be set",
		},
		{
			name: "KeycloakRoleMapping rejects both role sources",
			object: &KeycloakRoleMapping{
				ObjectMeta: metav1.ObjectMeta{Name: "mapping-both-role", Namespace: namespace},
				Spec: KeycloakRoleMappingSpec{
					Subject: RoleMappingSubject{UserRef: &ResourceRef{Name: "user"}},
					Role:    &RoleDefinition{Name: "role"},
					RoleRef: &ResourceRef{Name: "role"},
				},
			},
			wantErrText: "exactly one of role or roleRef must be set",
		},
		{
			name: "KeycloakRoleMapping rejects both subject sources",
			object: &KeycloakRoleMapping{
				ObjectMeta: metav1.ObjectMeta{Name: "mapping-both-subject", Namespace: namespace},
				Spec: KeycloakRoleMappingSpec{
					Subject: RoleMappingSubject{
						UserRef:  &ResourceRef{Name: "user"},
						GroupRef: &ResourceRef{Name: "group"},
					},
					Role: &RoleDefinition{Name: "role"},
				},
			},
			wantErrText: "exactly one of userRef, groupRef, or serviceAccountRef must be set",
		},
		{
			name: "KeycloakRoleMapping accepts a service account subject alone",
			object: &KeycloakRoleMapping{
				ObjectMeta: metav1.ObjectMeta{Name: "mapping-sa-subject", Namespace: namespace},
				Spec: KeycloakRoleMappingSpec{
					Subject: RoleMappingSubject{ServiceAccountRef: clientRef},
					Role:    &RoleDefinition{Name: "role"},
				},
			},
		},
		{
			name: "KeycloakRoleMapping rejects a subject with no reference",
			object: &KeycloakRoleMapping{
				ObjectMeta: metav1.ObjectMeta{Name: "mapping-no-subject", Namespace: namespace},
				Spec: KeycloakRoleMappingSpec{
					Role: &RoleDefinition{Name: "role"},
				},
			},
			wantErrText: "exactly one of userRef, groupRef, or serviceAccountRef must be set",
		},
		{
			name: "KeycloakGroup accepts a parent group alone",
			object: &KeycloakGroup{
				ObjectMeta: metav1.ObjectMeta{Name: "group-nested", Namespace: namespace},
				Spec: KeycloakGroupSpec{
					Name:           &groupName,
					ParentGroupRef: &ResourceRef{Name: "parent"},
					Definition:     runtime.RawExtension{Raw: []byte(`{}`)},
				},
			},
		},
		{
			name: "KeycloakGroup rejects a parent group beside a realm reference",
			object: &KeycloakGroup{
				ObjectMeta: metav1.ObjectMeta{Name: "group-both", Namespace: namespace},
				Spec: KeycloakGroupSpec{
					Name:           &groupName,
					RealmRef:       &ResourceRef{Name: "realm"},
					ParentGroupRef: &ResourceRef{Name: "parent"},
					Definition:     runtime.RawExtension{Raw: []byte(`{}`)},
				},
			},
			wantErrText: "exactly one of realmRef, clusterRealmRef, or parentGroupRef must be set",
		},
		{
			name: "KeycloakGroup rejects no parent reference",
			object: &KeycloakGroup{
				ObjectMeta: metav1.ObjectMeta{Name: "group-none", Namespace: namespace},
				Spec: KeycloakGroupSpec{
					Name:       &groupName,
					Definition: runtime.RawExtension{Raw: []byte(`{}`)},
				},
			},
			wantErrText: "exactly one of realmRef, clusterRealmRef, or parentGroupRef must be set",
		},
		{
			name: "RoleDefinition rejects both client selectors",
			object: &KeycloakRoleMapping{
				ObjectMeta: metav1.ObjectMeta{Name: "mapping-both-client-role", Namespace: namespace},
				Spec: KeycloakRoleMappingSpec{
					Subject: RoleMappingSubject{UserRef: &ResourceRef{Name: "user"}},
					Role: &RoleDefinition{
						Name:      "role",
						ClientRef: clientRef,
						ClientID:  &clientID,
					},
				},
			},
			wantErrText: "at most one of clientRef or clientId may be set",
		},
		{
			name: "KeycloakUserCredential accepts consistent password generation rules",
			object: credentialWithGeneration("cred-valid", namespace, &PasswordGenerationSpec{
				Length:         12,
				IncludeSymbols: ptrTo(false),
				MinLowercase:   ptrTo(4),
				MinUppercase:   ptrTo(4),
				MinNumbers:     ptrTo(4),
				MinSymbols:     ptrTo(0),
			}),
		},
		{
			name: "KeycloakUserCredential accepts minimums up to the default length",
			object: credentialWithGeneration("cred-default-length", namespace, &PasswordGenerationSpec{
				MinNumbers: ptrTo(12),
				MinSymbols: ptrTo(12),
			}),
		},
		{
			name: "KeycloakUserCredential rejects minNumbers without numbers",
			object: credentialWithGeneration("cred-min-numbers", namespace, &PasswordGenerationSpec{
				IncludeNumbers: ptrTo(false),
				MinNumbers:     ptrTo(1),
			}),
			wantErrText: "minNumbers must be unset or 0 when includeNumbers is false",
		},
		{
			name: "KeycloakUserCredential rejects minSymbols without symbols",
			object: credentialWithGeneration("cred-min-symbols", namespace, &PasswordGenerationSpec{
				IncludeSymbols: ptrTo(false),
				MinSymbols:     ptrTo(2),
			}),
			wantErrText: "minSymbols must be unset or 0 when includeSymbols is false",
		},
		{
			name: "KeycloakUserCredential rejects minimums above the length",
			object: credentialWithGeneration("cred-min-sum", namespace, &PasswordGenerationSpec{
				Length:     8,
				MinNumbers: ptrTo(5),
				MinSymbols: ptrTo(4),
			}),
			wantErrText: "minimum character counts must not add up to more than length",
		},
		{
			name: "KeycloakUserCredential rejects minimums above the default length",
			object: credentialWithGeneration("cred-min-sum-default", namespace, &PasswordGenerationSpec{
				MinNumbers: ptrTo(13),
				MinSymbols: ptrTo(12),
			}),
			wantErrText: "minimum character counts must not add up to more than length",
		},
		{
			name: "KeycloakUserCredential rejects a negative minimum",
			object: credentialWithGeneration("cred-min-negative", namespace, &PasswordGenerationSpec{
				MinNumbers: ptrTo(-1),
			}),
			wantErrText: "should be greater than or equal to 0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := k8sClient.Create(ctx, tt.object)
			if tt.wantErrText == "" {
				if err != nil {
					t.Fatalf("create valid object: %v", err)
				}
				return
			}

			if err == nil {
				t.Fatalf("expected create to fail with %q", tt.wantErrText)
			}
			if !strings.Contains(err.Error(), tt.wantErrText) {
				t.Fatalf("error %q does not contain %q", err.Error(), tt.wantErrText)
			}
		})
	}
}

func ptrTo[T any](v T) *T { return &v }

func credentialWithGeneration(name, namespace string, rules *PasswordGenerationSpec) *KeycloakUserCredential {
	return &KeycloakUserCredential{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: KeycloakUserCredentialSpec{
			UserRef: ResourceRef{Name: "user"},
			UserSecret: CredentialSecretSpec{
				SecretName:         name,
				Create:             true,
				PasswordGeneration: rules,
			},
		},
	}
}
