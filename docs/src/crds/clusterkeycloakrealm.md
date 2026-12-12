# ClusterKeycloakRealm

> **Identifier field:** Set the realm name in the `spec.realmName` field. It is required and immutable once set. A `realm` key inside `spec.definition` is tolerated only when it matches `spec.realmName`; a conflicting value is rejected.

> **`spec.realmName` is immutable once set.** A realm rename in Keycloak is destructive and would orphan the realm, so the value is locked after the first time it is set (the one-time migration from unset to a value is permitted).

The `ClusterKeycloakRealm` resource defines a Keycloak realm at the **cluster level**, making it accessible to resources in any namespace, or only in the namespaces listed in [`spec.allowedNamespaces`](#restricting-namespaces).

## Overview

This is the cluster-scoped equivalent of `KeycloakRealm`. Use it when:
- You need a realm that can be referenced from multiple namespaces
- You're using `ClusterKeycloakInstance` for your Keycloak server
- You want centralized realm management with distributed client/user definitions

## Examples

### Basic Cluster Realm

```yaml
apiVersion: keycloak.hostzero.com/v1beta1
kind: ClusterKeycloakRealm
metadata:
  name: shared-realm
spec:
  clusterInstanceRef:
    name: central-keycloak
  realmName: shared
  definition:
    enabled: true
    displayName: Shared Platform Realm
```

### With Namespaced Instance

```yaml
apiVersion: keycloak.hostzero.com/v1beta1
kind: ClusterKeycloakRealm
metadata:
  name: company-realm
spec:
  instanceRef:
    name: keycloak-instance
    namespace: keycloak-system
  realmName: company
  definition:
    enabled: true
    loginWithEmailAllowed: true
    registrationAllowed: false
```

### Full Configuration

```yaml
apiVersion: keycloak.hostzero.com/v1beta1
kind: ClusterKeycloakRealm
metadata:
  name: production-realm
spec:
  clusterInstanceRef:
    name: production-keycloak
  realmName: prod  # Override the Keycloak realm name
  definition:
    enabled: true
    displayName: Production
    sslRequired: external
    registrationAllowed: false
    loginWithEmailAllowed: true
    duplicateEmailsAllowed: false
    resetPasswordAllowed: true
    verifyEmail: true
    bruteForceProtected: true
    accessTokenLifespan: 300
    ssoSessionIdleTimeout: 1800
    ssoSessionMaxLifespan: 36000
    loginTheme: keycloak
    accountTheme: keycloak
    adminTheme: keycloak
    emailTheme: keycloak
```

## Spec

| Field | Type | Description | Required |
|-------|------|-------------|----------|
| `clusterInstanceRef.name` | string | Reference to ClusterKeycloakInstance | One of these |
| `instanceRef.name` | string | Reference to namespaced KeycloakInstance | One of these |
| `instanceRef.namespace` | string | Namespace of the KeycloakInstance | Required if instanceRef |
| `realmName` | string | Realm name in Keycloak (must not conflict with a `realm` key in definition) | Yes |
| `managementPolicy` | string | `Manage` (default) or `Observe`. `Observe` only reads the realm and never creates, updates or deletes it. See [Management Policy](../crds.md#management-policy) | No |
| `definition` | object | Keycloak RealmRepresentation | Yes |
| `allowedNamespaces` | []string | Namespaces whose resources may reference this realm. Omitted: every namespace. Empty list: none. See [Restricting namespaces](#restricting-namespaces) | No |

### Definition Fields

The `definition` field accepts any valid Keycloak RealmRepresentation. Common fields include:

| Field | Type | Description |
|-------|------|-------------|
| `realm` | string | Realm identifier (required) |
| `enabled` | boolean | Whether realm is enabled |
| `displayName` | string | Display name |
| `sslRequired` | string | SSL requirement: all, external, none |
| `registrationAllowed` | boolean | Allow user self-registration |
| `loginWithEmailAllowed` | boolean | Allow login with email |
| `verifyEmail` | boolean | Require email verification |
| `resetPasswordAllowed` | boolean | Enable password reset |
| `bruteForceProtected` | boolean | Enable brute force protection |
| `accessTokenLifespan` | integer | Access token lifetime (seconds) |
| `ssoSessionIdleTimeout` | integer | SSO session idle timeout (seconds) |
| `loginTheme` | string | Login page theme |

## Status

| Field | Type | Description |
|-------|------|-------------|
| `ready` | boolean | Whether the realm is synced |
| `status` | string | Current status (Ready, InstanceNotReady, CreateFailed, etc.) |
| `message` | string | Additional status information |
| `resourcePath` | string | Keycloak API path for this realm |
| `realmName` | string | Actual realm name in Keycloak |
| `instance` | object | Resolved instance reference |
| `conditions` | []Condition | Kubernetes conditions |

## Behavior

### Instance Resolution

The controller supports two instance reference types:

1. **clusterInstanceRef**: References a `ClusterKeycloakInstance` by name
2. **instanceRef**: References a namespaced `KeycloakInstance` by name and namespace

One of these must be specified.

### Realm Synchronization

On each reconciliation:
1. Connect to Keycloak using the referenced instance
2. Check if the realm exists
3. Create or update the realm with the specified definition
4. Update status with the resource path

### Cleanup

When a `ClusterKeycloakRealm` is deleted:
1. The finalizer removes the realm from Keycloak
2. All resources in Keycloak (clients, users, etc.) within that realm are deleted
3. The Kubernetes resource is then removed

## Use Cases

### Multi-Tenant Platform

```yaml
# Central Keycloak instance
apiVersion: keycloak.hostzero.com/v1beta1
kind: ClusterKeycloakInstance
metadata:
  name: platform-keycloak
spec:
  baseUrl: https://auth.example.com
  auth:
    passwordGrant:
      secretRef:
        name: admin-creds
        namespace: auth-system
---
# Realm for each tenant (cluster-scoped)
apiVersion: keycloak.hostzero.com/v1beta1
kind: ClusterKeycloakRealm
metadata:
  name: tenant-acme
spec:
  clusterInstanceRef:
    name: platform-keycloak
  realmName: acme
  definition:
    enabled: true
    displayName: ACME Corporation
---
# Clients can be in any namespace, unless the realm sets allowedNamespaces
apiVersion: keycloak.hostzero.com/v1beta1
kind: KeycloakClient
metadata:
  name: acme-web-app
  namespace: acme-apps
spec:
  clusterRealmRef:
    name: tenant-acme
  clientId: acme-web-app
  definition:
    protocol: openid-connect
    publicClient: true
    redirectUris:
      - https://app.acme.example.com/*
```

### Environment-Specific Realms

```yaml
# Development realm
apiVersion: keycloak.hostzero.com/v1beta1
kind: ClusterKeycloakRealm
metadata:
  name: app-dev
spec:
  clusterInstanceRef:
    name: keycloak-dev
  realmName: app-dev
  definition:
    enabled: true
    registrationAllowed: true  # Allow in dev
    sslRequired: none  # Relaxed for dev
---
# Production realm
apiVersion: keycloak.hostzero.com/v1beta1
kind: ClusterKeycloakRealm
metadata:
  name: app-prod
spec:
  clusterInstanceRef:
    name: keycloak-prod
  realmName: app-prod
  definition:
    enabled: true
    registrationAllowed: false
    sslRequired: external
    bruteForceProtected: true
    verifyEmail: true
```

## Referencing from Namespaced Resources

Resources in any namespace can reference a `ClusterKeycloakRealm`, unless it [restricts namespaces](#restricting-namespaces):

```yaml
# KeycloakClient in namespace-a
apiVersion: keycloak.hostzero.com/v1beta1
kind: KeycloakClient
metadata:
  name: my-client
  namespace: namespace-a
spec:
  clusterRealmRef:
    name: shared-realm  # References ClusterKeycloakRealm
  clientId: my-client
  definition:
    # ...
---
# KeycloakUser in namespace-b
apiVersion: keycloak.hostzero.com/v1beta1
kind: KeycloakUser
metadata:
  name: my-user
  namespace: namespace-b
spec:
  clusterRealmRef:
    name: shared-realm  # Same ClusterKeycloakRealm
  username: myuser
  definition:
    # ...
```

## Restricting namespaces

By default, a resource in **any** namespace can reference a `ClusterKeycloakRealm` through `clusterRealmRef`. That is more access than it looks like. The operator acts on Keycloak with its own admin credentials, so whoever can create its resources against a realm is in practice an administrator of that realm:

- a `KeycloakUser` plus a `KeycloakRoleMapping` creates a user and grants it any role, including the `realm-management` roles such as `realm-admin`
- a `KeycloakRoleMapping` on a group grants a role to every member of that group
- a `KeycloakGroup` or `KeycloakClient` that names a group or client already present in the realm takes over managing it, and deleting the resource deletes that object

Namespace-scoped RBAC does not limit this, because the reference crosses the namespace boundary. Unless everyone who can create these resources in any namespace of the cluster is trusted with the realm, list the namespaces that may use it:

```yaml
apiVersion: keycloak.hostzero.com/v1beta1
kind: ClusterKeycloakRealm
metadata:
  name: shared-realm
spec:
  clusterInstanceRef:
    name: central-keycloak
  realmName: shared
  allowedNamespaces:
    - team-a
    - team-b
  definition:
    enabled: true
```

| `allowedNamespaces` | Who may use `clusterRealmRef` |
|---------------------|-------------------------------|
| omitted | Resources in every namespace (the default, for backward compatibility) |
| `[team-a, team-b]` | Resources in `team-a` and `team-b` only |
| `[]` | No namespace |

A resource in a namespace that is not listed is not reconciled: it reports `Ready: false` with a message saying that its namespace is not allowed to reference the realm, and nothing is created, changed or deleted in Keycloak on its behalf. This also applies to a resource that was reconciled before its namespace was removed from the list; the objects it created stay in Keycloak, and deleting the resource afterwards does not remove them.

The list is only as strong as the RBAC around it. Combine it with these rules:

- Grant `create`/`update` on `ClusterKeycloakRealm` and `ClusterKeycloakInstance` to cluster administrators only. Whoever can edit the list can lift the restriction.
- Grant the namespaced kinds through a `RoleBinding` in each allowed namespace, and only to the users who should administer the realm. Avoid a `ClusterRoleBinding` for them.
- Remember that a subject who can create namespaces, or create these resources in an allowed namespace, is inside the boundary.

A namespaced [`KeycloakRealm`](keycloakrealm.md) can only be referenced from its own namespace and needs no list.

## Comparison with KeycloakRealm

| Aspect | KeycloakRealm | ClusterKeycloakRealm |
|--------|---------------|----------------------|
| Scope | Namespaced | Cluster |
| Instance ref | Same namespace or cross-namespace | Cluster or any namespaced |
| Accessible from | Same namespace | Any namespace, or those in `allowedNamespaces` |
| Short name | `kcrm` | `ckcrm` |
| Use case | Single namespace | Multi-namespace/platform |

## Notes

- Only one `ClusterKeycloakRealm` with a given name can exist
- Deleting the realm will delete all Keycloak resources within it
- The referenced instance must be ready before the realm can be created
- Changes to the `definition` are applied on each reconciliation
