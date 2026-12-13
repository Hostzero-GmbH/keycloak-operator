# ClusterKeycloakInstance

`ClusterKeycloakInstance` is the cluster-scoped counterpart of
[`KeycloakInstance`](keycloakinstance.md). Resources in any namespace can
reference it, making it useful for a shared Keycloak server on a multi-tenant
platform. Use [`spec.allowedNamespaces`](#restricting-namespaces) to limit
which namespaces may do so.

## Example

### Password grant

```yaml
apiVersion: keycloak.hostzero.com/v1beta1
kind: ClusterKeycloakInstance
metadata:
  name: central-keycloak
spec:
  baseUrl: https://keycloak.example.com
  auth:
    passwordGrant:
      secretRef:
        name: keycloak-admin
        namespace: keycloak-system
```

### Service-account client

```yaml
apiVersion: keycloak.hostzero.com/v1beta1
kind: ClusterKeycloakInstance
metadata:
  name: central-keycloak
spec:
  baseUrl: https://keycloak.example.com
  auth:
    clientCredentials:
      secretRef:
        name: keycloak-operator-client
        namespace: keycloak-system
```

## Authentication

Same rules as [`KeycloakInstance`](keycloakinstance.md): exactly one of
`auth.passwordGrant` / `auth.clientCredentials`; passwords and client secrets
always live in a Secret; `username` / `clientId` may be inlined.
The notes on [Keycloak 26.8.2 and later](keycloakinstance.md#keycloak-2682-and-later)
apply here too.

The only difference: `secretRef.namespace` is **required** because the resource
is cluster-scoped. Since the credential is sent to `baseUrl`, the right to
create a `ClusterKeycloakInstance` is equivalent to reading any Secret in the
cluster; grant it only to cluster administrators.

## TLS

`spec.tls` mirrors the namespaced `KeycloakInstance.spec.tls` shape, with one
difference: `secretRef` / `configMapRef` carry a **required** `namespace`.

```yaml
spec:
  tls:
    caCert:
      configMapRef:
        name: keycloak-ca
        namespace: keycloak-system
        # key defaults to "ca.crt"
    # insecureSkipVerify: true  # disables verification, ignores caCert
```

Exactly one of `caCert.secretRef` / `caCert.configMapRef` may be set; setting
both is rejected by admission.

## Spec

| Field | Type | Description | Required |
|-------|------|-------------|----------|
| `baseUrl` | string | URL of the Keycloak server | Yes |
| `auth.passwordGrant` / `auth.clientCredentials` | object | Authentication method (exactly one) | Yes |
| `auth.passwordGrant.username` | string | Inline admin username (overrides `secretRef.usernameKey`) | No |
| `auth.passwordGrant.secretRef.name` | string | Name of the credentials Secret | Yes |
| `auth.passwordGrant.secretRef.namespace` | string | Namespace of the credentials Secret | Yes |
| `auth.passwordGrant.secretRef.usernameKey` | string | Secret key for the username | No (default `username`) |
| `auth.passwordGrant.secretRef.passwordKey` | string | Secret key for the password | No (default `password`) |
| `auth.clientCredentials.clientId` | string | Inline client id (overrides `secretRef.clientIdKey`) | No |
| `auth.clientCredentials.secretRef.name` | string | Name of the client-credentials Secret | Yes |
| `auth.clientCredentials.secretRef.namespace` | string | Namespace of the client-credentials Secret | Yes |
| `auth.clientCredentials.secretRef.clientIdKey` | string | Secret key for the client id | No (default `client-id`) |
| `auth.clientCredentials.secretRef.clientSecretKey` | string | Secret key for the client secret | No (default `client-secret`) |
| `realm` | string | Admin realm name | No (default `master`) |
| `tls.caCert.secretRef` / `tls.caCert.configMapRef` | object | PEM-encoded CA bundle source (exactly one) | No |
| `tls.insecureSkipVerify` | bool | Disable TLS verification (overrides `caCert`) | No (default `false`) |
| `token.*` | object | Token cache configuration | No |
| `allowedNamespaces` | []string | Namespaces whose `KeycloakRealm` resources may reference this instance. Omitted: every namespace. Empty list: none. See [Restricting namespaces](#restricting-namespaces) | No |

## Restricting namespaces

By default, a `KeycloakRealm` in **any** namespace can reference a
`ClusterKeycloakInstance` through `clusterInstanceRef`. The operator then
manages that realm with the instance's admin credentials. A `KeycloakRealm`
whose `spec.realmName` names a realm that already exists on the server takes
over managing it, and deleting the resource deletes the realm. Whoever can
create a `KeycloakRealm` in any namespace is therefore in practice an
administrator of every realm on that Keycloak server, including the admin
realm.

Unless everyone who can create a `KeycloakRealm` in any namespace of the
cluster is trusted with the whole server, list the namespaces that may use the
instance:

```yaml
apiVersion: keycloak.hostzero.com/v1beta1
kind: ClusterKeycloakInstance
metadata:
  name: central-keycloak
spec:
  baseUrl: https://keycloak.example.com
  allowedNamespaces:
    - keycloak-system
  auth:
    clientCredentials:
      secretRef:
        name: keycloak-operator-client
        namespace: keycloak-system
```

When the field is omitted, every namespace is allowed (the default, for
backward compatibility). An empty list (`allowedNamespaces: []`) allows none,
which fits an instance that is only used by `ClusterKeycloakRealm` resources.

A `KeycloakRealm` in a namespace that is not listed reports `Ready: false`
with a message saying that its namespace is not allowed to reference the
instance, and the operator does not create, change or delete the realm. The
resources that reference such a `KeycloakRealm` are refused in the same way.

The list applies to namespaced `KeycloakRealm` resources only. A
[`ClusterKeycloakRealm`](clusterkeycloakrealm.md) is cluster-scoped, is created
by a cluster administrator, and carries
[its own `allowedNamespaces`](clusterkeycloakrealm.md#restricting-namespaces)
for the resources that reference it. A common setup is an instance with
`allowedNamespaces: []` and one `ClusterKeycloakRealm` per team, each listing
that team's namespaces.

As with the realm, the list is only as strong as the RBAC around it: grant
`create`/`update` on the cluster-scoped kinds to cluster administrators only,
and grant the namespaced kinds through a `RoleBinding` in each allowed
namespace.

## Comparison with KeycloakInstance

| Aspect | KeycloakInstance | ClusterKeycloakInstance |
|--------|------------------|-------------------------|
| Scope | Namespaced | Cluster |
| Secret namespace | Always the resource namespace (no field) | Required |
| Accessible from | Same namespace only | Any namespace, or those in `allowedNamespaces` |
| Short name | `kci` | `ckci` |

## Migrating from the pre-`auth` shape

The legacy `spec.credentials` / `spec.client` blocks have been replaced by
`spec.auth`. Migrate existing manifests as shown in the
[KeycloakInstance migration guide](keycloakinstance.md#migrating-from-the-pre-auth-shape);
the only difference is that `secretRef.namespace` must always be set for
cluster-scoped resources.
