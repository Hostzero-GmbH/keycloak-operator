package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// getReferencedSecret fetches the Secret a CR references. what names the
// reference in the error ("SMTP secret", "initial password secret").
func getReferencedSecret(ctx context.Context, c client.Client, namespace, name, what string) (*corev1.Secret, error) {
	secret := &corev1.Secret{}
	if err := c.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, secret); err != nil {
		return nil, fmt.Errorf("failed to get %s %s/%s: %w", what, namespace, name, err)
	}
	return secret, nil
}

// secretValue returns the value stored under key in secret, falling back to
// defaultKey when the reference leaves the key empty. CRD defaults fill the
// key in on admission, but objects built in code or stored before a default
// existed can still carry an empty one.
func secretValue(secret *corev1.Secret, key, defaultKey, what string) (string, error) {
	if key == "" {
		key = defaultKey
	}
	value, ok := secret.Data[key]
	if !ok {
		return "", fmt.Errorf("key %q not found in %s %s/%s", key, what, secret.Namespace, secret.Name)
	}
	return string(value), nil
}

// readSecretKey fetches a referenced Secret and returns a single key from it.
func readSecretKey(ctx context.Context, c client.Client, namespace, name, key, defaultKey, what string) (string, error) {
	secret, err := getReferencedSecret(ctx, c, namespace, name, what)
	if err != nil {
		return "", err
	}
	return secretValue(secret, key, defaultKey, what)
}
