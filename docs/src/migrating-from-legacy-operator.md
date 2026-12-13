# Migrating from the legacy Keycloak operator

The legacy operator ([keycloak/keycloak-operator](https://github.com/keycloak/keycloak-operator), API group `keycloak.org/v1alpha1`) was archived when Keycloak 20 dropped the WildFly distribution. It had `KeycloakRealm`, `KeycloakClient` and `KeycloakUser` resources. The official operator that replaced it (API group `k8s.keycloak.org`) deploys Keycloak and can import a realm once with `KeycloakRealmImport`. That import [only creates new realms and does not update or delete them](https://www.keycloak.org/operator/realm-import), and there are no client or user resources.

The Keycloak Config Operator manages what is inside a running Keycloak: realms, clients, users and the objects around them. It does not deploy Keycloak. After the migration you typically run the official operator (or Helm) for the server and this operator for the configuration.

If you already moved to the official operator and are looking for a replacement for the old realm, client and user resources, start at [Migration steps](#migration-steps).

## Before you start

This operator needs Keycloak 20 or later. The legacy operator ran the WildFly distribution, so upgrade Keycloak first. Keycloak documents that in [Migrating to the Quarkus distribution](https://www.keycloak.org/migration/migrating-to-quarkus).

Realms, clients and users live in the Keycloak database and survive the upgrade if you keep the database. What you migrate with this guide is the description of that configuration in Kubernetes. The data stays where it is.

The two operators can be installed side by side. Their API groups differ (`keycloak.org` and `keycloak.hostzero.com`), but three kinds share a name. While both sets of CRDs exist, `kubectl get keycloakrealm` lists only one of the two kinds. Use the full resource name:

```bash
kubectl get keycloakrealms.keycloak.org              # legacy
kubectl get keycloakrealms.keycloak.hostzero.com     # this operator
```

## How the resources map

| Legacy (`keycloak.org/v1alpha1`) | Keycloak Config Operator (`keycloak.hostzero.com/v1beta1`) |
|---|---|
| `Keycloak` | Not covered. Deploy Keycloak with the [official operator](https://www.keycloak.org/operator/installation) or Helm, then describe the connection in a [`KeycloakInstance`](./crds/keycloakinstance.md). |
| `Keycloak` with `external.enabled: true` | [`KeycloakInstance`](./crds/keycloakinstance.md) with `baseUrl` and `auth` |
| `KeycloakRealm` | [`KeycloakRealm`](./crds/keycloakrealm.md). `spec.realm.realm` becomes `spec.realmName`, the rest of `spec.realm` goes into `spec.definition`. |
| `clients`, `users`, `roles`, `clientScopes`, `identityProviders`, `identityProviderMappers` and `authenticationFlows` inside `spec.realm` | One resource each: [`KeycloakClient`](./crds/keycloakclient.md), [`KeycloakUser`](./crds/keycloakuser.md), [`KeycloakRole`](./crds/keycloakrole.md), [`KeycloakClientScope`](./crds/keycloakclientscope.md), [`KeycloakIdentityProvider`](./crds/keycloakidentityprovider.md), [`KeycloakIdentityProviderMapper`](./crds/keycloakidentityprovidermapper.md), [`KeycloakAuthenticationFlow`](./crds/keycloakauthenticationflow.md). These keys are rejected inside a realm's `definition`. |
| `userFederationProviders` and `userFederationMappers` inside `spec.realm` | [`KeycloakComponent`](./crds/keycloakcomponent.md) |
| `KeycloakClient` | [`KeycloakClient`](./crds/keycloakclient.md). `spec.client.clientId` becomes `spec.clientId`, the rest of `spec.client` goes into `spec.definition`. |
| `spec.client.secret` | `spec.clientSecretRef`, see [Client secrets](#client-secrets) |
| `spec.roles` on a client | [`KeycloakRole`](./crds/keycloakrole.md) with `clientRef` |
| `serviceAccountRealmRoles`, `serviceAccountClientRoles` | [`KeycloakRoleMapping`](./crds/keycloakrolemapping.md) with `subject.serviceAccountRef` |
| `KeycloakUser` | [`KeycloakUser`](./crds/keycloakuser.md). `spec.user.username` becomes `spec.username`. `realmRoles`, `clientRoles` and `groups` are fields of `spec`, and the remaining user properties go into `spec.definition`. |
| `spec.user.credentials` | `spec.initialPassword`, or a [`KeycloakUserCredential`](./crds/keycloakusercredential.md) to keep the password in a Secret |
| `spec.user.requiredActions` | `spec.initialRequiredActions` |
| `KeycloakBackup` | No equivalent. Back up the Keycloak database with your database tooling. |

Some things work differently:

- Resources point at their parent by name (`instanceRef`, `realmRef`, `clientRef`) where the legacy operator used label selectors (`instanceSelector`, `realmSelector`). See [Placement references](./crds.md#placement-references).
- The legacy operator created a realm and then never updated it. This operator compares each resource with Keycloak and writes the differences. A legacy `KeycloakRealm` manifest that nobody touched for years may no longer describe the realm, which is why the steps below generate the new resources from Keycloak and not from the old manifests.
- `unmanaged: true` has no counterpart. To reference a realm without changing it, declare a `KeycloakRealm` with a small `definition`. Keycloak only applies the fields you list, see [Partial updates](./crds/keycloakrealm.md#partial-updates).
- Deleting a resource deletes the object in Keycloak. Set the [`keycloak.hostzero.com/preserve-resource`](./crds.md#preserving-resources-on-deletion) annotation to keep it.

## Migration steps

### 1. Install the operator and connect it

Install the operator as described in [Installation](./installation.md). Then create a `KeycloakInstance` for your Keycloak:

```bash
kubectl create secret generic keycloak-admin \
  --namespace keycloak \
  --from-literal=username=admin \
  --from-literal=password="$KEYCLOAK_PASSWORD"
```

```yaml
apiVersion: keycloak.hostzero.com/v1beta1
kind: KeycloakInstance
metadata:
  name: keycloak
  namespace: keycloak
spec:
  baseUrl: https://keycloak.example.com
  auth:
    passwordGrant:
      secretRef:
        name: keycloak-admin
```

A `KeycloakInstance` on its own changes nothing in Keycloak.

### 2. Generate the resources from Keycloak

The [`export` command](./export.md) reads a realm from Keycloak and writes one manifest per object:

```bash
docker run --rm -e KEYCLOAK_PASSWORD -v $(pwd)/manifests:/output \
  ghcr.io/hostzero-gmbh/keycloak-operator export \
  --url https://keycloak.example.com \
  --username admin \
  --password "$KEYCLOAK_PASSWORD" \
  --realm my-realm \
  --target-namespace keycloak \
  --instance-ref keycloak \
  --output-dir /output
```

Run it once per realm. The command writes the manifests into one subdirectory per kind.

Roles assigned to a client's service account are not exported. They stay in Keycloak. To manage them, add a [`KeycloakRoleMapping`](./crds/keycloakrolemapping.md) with `subject.serviceAccountRef`.

You can also translate the legacy manifests by hand with the table above, but check the result against Keycloak before you apply it.

### 3. Add the secrets

The export never contains client secrets, user passwords, identity provider secrets or LDAP bind credentials. Create those Secrets yourself and reference them, as described in [Secret references](./crds/secrets.md).

#### Client secrets

An exported `KeycloakClient` names a Secret in `spec.clientSecretRef` that does not exist yet. You can apply it as it is: the operator reads the client's current secret from Keycloak and writes it to that Secret under the keys `client-id` and `client-secret`. The secret in Keycloak does not change.

The legacy operator wrote each client secret to a Secret whose name starts with `keycloak-client-secret-`, with the keys `CLIENT_ID` and `CLIENT_SECRET`. If your applications read those keys, keep them. Copy the Secret under a new name, so it does not depend on the legacy resources, and point the client at the copy:

```yaml
apiVersion: keycloak.hostzero.com/v1beta1
kind: KeycloakClient
metadata:
  name: my-app
  namespace: keycloak
spec:
  realmRef:
    name: my-realm
  clientId: my-app
  clientSecretRef:
    name: my-app-credentials
    clientIdKey: CLIENT_ID
    clientSecretKey: CLIENT_SECRET
    create: false
  definition:
    enabled: true
```

When the Secret exists, the operator reads the client secret from it and sets it in Keycloak, so the value your applications already use stays valid.

### 4. Apply and check

```bash
kubectl apply -R -f manifests/
kubectl get keycloakrealms.keycloak.hostzero.com,keycloakclients.keycloak.hostzero.com -n keycloak
```

Realms, clients and users that already exist in Keycloak are matched by realm name, client ID and username. The operator takes them over and does not create duplicates, and user passwords stay as they are. Every resource should reach `Ready`. If one does not, its status message names the reason.

### 5. Remove the legacy resources

Skip this step if you never ran the legacy operator against the Keycloak you are keeping.

Legacy `KeycloakRealm`, `KeycloakClient` and `KeycloakUser` resources carry cleanup finalizers (`realm.cleanup`, `client.cleanup`, `user.cleanup`). While the legacy operator is running, deleting such a resource also deletes the object in the Keycloak it points at. If that is the Keycloak you now manage with this operator, stop the legacy operator first and remove the finalizers before you delete anything:

```bash
kubectl scale deployment <legacy-operator-deployment> --replicas=0 -n <namespace>

kubectl patch keycloakrealms.keycloak.org <name> -n <namespace> \
  --type=merge -p '{"metadata":{"finalizers":[]}}'
kubectl delete keycloakrealms.keycloak.org <name> -n <namespace>
```

Do the same for `keycloakclients.keycloak.org` and `keycloakusers.keycloak.org`. When no legacy resources are left, you can remove the `keycloak.org` CRDs.
