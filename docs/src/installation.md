# Installation

There are several ways to install the Keycloak Config Operator:

## Helm Chart (Recommended)

The preferred way to install the Keycloak Config Operator is using the provided Helm chart from our OCI registry.

```shell
helm install keycloak-operator oci://ghcr.io/hostzero-gmbh/charts/keycloak-operator \
  --namespace keycloak-operator \
  --create-namespace
```

To install a specific version:

```shell
helm install keycloak-operator oci://ghcr.io/hostzero-gmbh/charts/keycloak-operator \
  --version 0.1.0 \
  --namespace keycloak-operator \
  --create-namespace
```

For detailed Helm configuration options, see the [Helm Chart documentation](./installation/helm.md).

## OpenShift / OKD

The operator is listed in the community catalog that ships with OpenShift and OKD. Install it from the console under OperatorHub or via a `Subscription` to the `hostzero-keycloak-operator` package on the `stable` channel. Plain Kubernetes clusters running OLM find it on [OperatorHub.io](https://operatorhub.io/operator/hostzero-keycloak-operator).

## Air-Gapped

Mirror the image and chart (or the OLM catalog entry on OpenShift) into an internal registry. See [Air-Gapped Installation](./installation/air-gapped.md).

## Kustomize

You can also deploy using kustomize:

```shell
# Install CRDs
kubectl apply -k config/crd

# Deploy the operator
kubectl apply -k config/default
```

## From Source

For development or customization:

```shell
# Clone the repository
git clone https://github.com/Hostzero-GmbH/keycloak-config-operator.git
cd keycloak-config-operator

# Install CRDs
make install

# Run the operator locally
make run
```

## Next Steps

After installation, proceed to the [Quick Start](./installation/quick-start.md) guide to create your first Keycloak resources.
