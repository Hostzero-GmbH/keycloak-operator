# KeycloakUserCredential

The `KeycloakUserCredential` resource manages user credentials (passwords) in Keycloak via Kubernetes Secrets.

## Overview

This CRD provides a way to:
- Store user passwords in Kubernetes Secrets
- Automatically create secrets with generated passwords
- Sync passwords to Keycloak users
- Control how passwords are generated

## Example

### Using an existing Secret

```yaml
apiVersion: keycloak.hostzero.com/v1beta1
kind: KeycloakUserCredential
metadata:
  name: user-credential
spec:
  userRef:
    name: my-user
  userSecret:
    name: my-user-credentials
    usernameKey: username
    passwordKey: password
```

### Auto-creating a Secret

```yaml
apiVersion: keycloak.hostzero.com/v1beta1
kind: KeycloakUserCredential
metadata:
  name: user-credential
spec:
  userRef:
    name: my-user
  userSecret:
    name: my-user-credentials
    create: true
    usernameKey: username
    passwordKey: password
    passwordGeneration:
      length: 24
      includeSymbols: true
      includeNumbers: true
```

## Spec

| Field | Type | Description | Required |
|-------|------|-------------|----------|
| `userRef` | ResourceRef | Reference to the KeycloakUser resource | Yes |
| `userSecret.name` | string | Name of the Kubernetes Secret | Yes |
| `userSecret.secretName` | string | Deprecated: former name of `userSecret.name`. Exactly one of the two must be set | No |
| `userSecret.create` | boolean | Create secret if it doesn't exist | No (default: false) |
| `userSecret.usernameKey` | string | Key in secret for username | No (default: "username") |
| `userSecret.passwordKey` | string | Key in secret for password | No (default: "password") |
| `userSecret.emailKey` | string | Key in secret for email | No |
| `userSecret.passwordGeneration.length` | int | Length of generated password | No (default: 24) |
| `userSecret.passwordGeneration.includeNumbers` | boolean | Include numbers in password | No (default: true) |
| `userSecret.passwordGeneration.includeSymbols` | boolean | Include symbols in password | No (default: true) |
| `userSecret.passwordGeneration.symbols` | string | Characters used as symbols | No (default: `!#%*+-.:=?@_`) |
| `userSecret.passwordGeneration.minLowercase` | int | Minimum number of lowercase letters | No (default: 1) |
| `userSecret.passwordGeneration.minUppercase` | int | Minimum number of uppercase letters | No (default: 1) |
| `userSecret.passwordGeneration.minNumbers` | int | Minimum number of numbers | No (default: 1 if `includeNumbers`) |
| `userSecret.passwordGeneration.minSymbols` | int | Minimum number of symbols | No (default: 1 if `includeSymbols`) |

`passwordGeneration` only controls how the operator generates a password. The operator does not read
the realm's password policy, so set these fields to produce passwords the realm accepts. If
Keycloak rejects a generated password, the credential reports the error in its status; adjust the
rules and delete the generated Secret to have a new password generated.

For a realm policy of `length(12) and digits(2) and specialChars(2)`:

```yaml
passwordGeneration:
  length: 24
  minNumbers: 2
  minSymbols: 2
```

A minimum for a class that is not included, or minimums that add up to more than `length`, are
rejected when the resource is applied.

`userSecret.passwordPolicy` is the deprecated former name of this block. It still accepts `length`,
`includeNumbers` and `includeSymbols`, and is ignored when `passwordGeneration` is set.

## Status

| Field | Type | Description |
|-------|------|-------------|
| `ready` | boolean | Whether the credential is synced |
| `status` | string | Current status (Synced, Error, SecretError) |
| `message` | string | Additional status information |
| `resourcePath` | string | Keycloak API path for the user |
| `secretCreated` | boolean | Whether the secret was created by the operator |
| `passwordHash` | string | Hash of the last synchronized password |
| `secretResourceVersion` | string | Resource version of the secret when last synced |
| `instance` | object | Resolved instance reference |
| `realm` | object | Resolved realm reference |
| `observedGeneration` | integer | Last observed generation |
| `conditions` | []Condition | Kubernetes conditions |

## Behavior

### Secret Creation

When `create: true` is set:
1. The operator creates a new Secret if it doesn't exist
2. A password is generated according to `passwordGeneration`
3. The username is set to match the Keycloak user's username

### Password Sync

When the Secret exists (created or pre-existing):
1. The operator reads the password from the Secret
2. The password is set in Keycloak for the referenced user
3. The `passwordHash` is updated for change detection

### Cleanup

When the `KeycloakUserCredential` is deleted:
- If `secretCreated: true` in status, the Secret is also deleted (via owner references)
- Pre-existing secrets are not deleted

## Use Cases

### Initial User Setup

Create users with auto-generated passwords:

```yaml
apiVersion: keycloak.hostzero.com/v1beta1
kind: KeycloakUser
metadata:
  name: new-user
spec:
  realmRef:
    name: my-realm
  username: new-user
  definition:
    email: user@example.com
    enabled: true
---
apiVersion: keycloak.hostzero.com/v1beta1
kind: KeycloakUserCredential
metadata:
  name: new-user-creds
spec:
  userRef:
    name: new-user
  userSecret:
    name: new-user-password
    create: true
```

### Service Account Passwords

Manage service account credentials that can be mounted into pods:

```yaml
apiVersion: keycloak.hostzero.com/v1beta1
kind: KeycloakUserCredential
metadata:
  name: service-account-creds
spec:
  userRef:
    name: service-account-user
  userSecret:
    name: app-keycloak-credentials
    create: true
    passwordGeneration:
      length: 32
      includeSymbols: false
```
