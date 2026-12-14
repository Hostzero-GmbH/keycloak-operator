# KeycloakRealmLocalization

> **Identifier field:** Set the locale in the `spec.locale` field. It is required and immutable once set.

A `KeycloakRealmLocalization` manages the realm overrides of one locale: the texts shown in the admin console under *Realm settings → Localization → Realm overrides*. Keycloak uses them in place of the theme's messages, and they are what `${key}` placeholders resolve to, for example in user profile attribute display names.

`localizationTexts` in `KeycloakRealm.spec.definition` only takes effect when Keycloak creates the realm: `GET /admin/realms/{realm}` leaves it out and `PUT` ignores it. The realm therefore rejects the key (see [Nested Resources](keycloakrealm.md#nested-resources)), and this CRD manages the overrides through the dedicated localization endpoints instead, on new and existing realms alike.

## Specification

```yaml
apiVersion: keycloak.hostzero.com/v1beta1
kind: KeycloakRealmLocalization
metadata:
  name: my-realm-de
spec:
  # One of realmRef or clusterRealmRef must be specified

  # Option 1: Reference to a namespaced KeycloakRealm
  realmRef:
    name: my-realm

  # Option 2: Reference to a ClusterKeycloakRealm
  # clusterRealmRef:
  #   name: my-cluster-realm

  # Required, immutable: the locale these overrides belong to
  locale: de

  # The complete set of overrides for the locale, keyed by message key
  texts:
    hello: Welt
    birthdate: Geburtsdatum
```

`texts` is a typed map rather than a `definition`: in the other CRDs, fields left out of `definition` are left alone in Keycloak, while this resource owns every override of its locale.

## Status

```yaml
status:
  ready: true
  status: "Ready"
  locale: "de"
  message: "Realm localization synchronized"
  resourcePath: "/admin/realms/my-realm/localization/de"
  conditions:
    - type: Ready
      status: "True"
      reason: Ready
```

## Behavior

- **One resource per locale.** The resource maps to `/admin/realms/{realm}/localization/{locale}`. Declare each locale of a realm in its own resource, and only once: two resources for the same realm and locale would remove each other's keys.
- **The declared set is the whole set.** On each reconcile the operator reads the locale's overrides, writes the keys that are new or changed in one request, and deletes the keys that are no longer declared. When nothing differs it writes nothing, so an in-sync resource produces no admin events.
- **Adopting a locale removes undeclared overrides.** If the locale already has overrides in Keycloak (set in the admin console, or imported with the realm), every key not listed in `texts` is deleted on the first reconcile. Copy the existing overrides into `texts` before applying the resource, for example from the [exporter](../export.md), which emits one `KeycloakRealmLocalization` per locale.
- **An empty map clears the locale.** A resource without `texts`, or with an empty map, removes all overrides of its locale. A key with an empty string is a value and is kept.
- **Deleting the resource deletes the locale's overrides**, unless the `keycloak.hostzero.com/preserve-resource` annotation is set. A resource that never synchronized (it never became `Ready`) has not taken over the locale, so deleting it leaves Keycloak unchanged.
- **A few keys can't be removed.** Keys are sent in the request body to create or change them, so any string works. To remove a key the operator has to put it in the URL, percent-encoded. That works for spaces, punctuation and non-ASCII characters, but not for a key that contains a `/`, is empty, or is `.` or `..`: such a request could reach a different path. When a key to remove is one of these, the operator writes nothing and reports `Ready=False` with reason `UnremovableKey`, naming the keys. Declare them in `texts` again, or delete the locale's overrides in Keycloak.

## Migrating from `localizationTexts`

A `KeycloakRealm` or `ClusterKeycloakRealm` whose `definition` still contains `localizationTexts` reports `Ready=False` with reason `UnsupportedDefinitionField` and is no longer reconciled. Resources that reference the realm wait for it, including the `KeycloakRealmLocalization` resources meant to replace the field. Remove the field first:

1. Remove `localizationTexts` from the realm `definition`. The realm reconciles again. Nothing is lost in Keycloak: it ignores the field on updates, so the texts it holds stay. This step also works before upgrading the operator.
2. For each locale that was under `localizationTexts`, create a `KeycloakRealmLocalization` with that locale and its texts. Also add any overrides that were set in the admin console: applying the resource removes every override of the locale it does not list. The [exporter](../export.md) with `--include localizations` writes these resources from the realm's current overrides.
3. Apply the resources and wait until they are `Ready`.

For a realm that was created from a definition with `localizationTexts`, Keycloak already holds those texts, so step 3 changes nothing in Keycloak. For a realm that existed before its CR, Keycloak never applied them, so the texts reach Keycloak for the first time in step 3.

## Examples

### User Profile Display Names

A user profile attribute whose display name is `${birthdate}` shows the override of the user's locale:

```yaml
apiVersion: keycloak.hostzero.com/v1beta1
kind: KeycloakRealmLocalization
metadata:
  name: my-realm-en
  namespace: keycloak
spec:
  realmRef:
    name: my-realm
  locale: en
  texts:
    birthdate: Date of birth
---
apiVersion: keycloak.hostzero.com/v1beta1
kind: KeycloakRealmLocalization
metadata:
  name: my-realm-de
  namespace: keycloak
spec:
  realmRef:
    name: my-realm
  locale: de
  texts:
    birthdate: Geburtsdatum
```

### Login Page Texts

```yaml
apiVersion: keycloak.hostzero.com/v1beta1
kind: KeycloakRealmLocalization
metadata:
  name: my-realm-de
  namespace: keycloak
spec:
  realmRef:
    name: my-realm
  locale: de
  texts:
    loginAccountTitle: Bei Ihrem Konto anmelden
    doLogIn: Anmelden
```

### With ClusterKeycloakRealm

```yaml
apiVersion: keycloak.hostzero.com/v1beta1
kind: KeycloakRealmLocalization
metadata:
  name: my-cluster-realm-pt-br
  namespace: keycloak
spec:
  clusterRealmRef:
    name: my-cluster-realm
  locale: pt-BR
  texts:
    birthdate: Data de nascimento
```

## Short Names

| Alias | Full Name |
|-------|-----------|
| `kcrl` | `keycloakrealmlocalizations` |

```bash
kubectl get kcrl
```

## Notes

- Keycloak renders the overrides of a locale only when it uses that locale. For any locale other than the realm's default, enable `internationalizationEnabled` and list the locale in `supportedLocales` in the realm `definition`.
- `locale` takes a language tag such as `de`, `pt-BR` or `zh-CN`; it must be usable as a single URL path segment.
