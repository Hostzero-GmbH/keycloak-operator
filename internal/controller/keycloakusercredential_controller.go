package controller

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	keycloakv1beta1 "github.com/Hostzero-GmbH/keycloak-operator/api/v1beta1"
	"github.com/Hostzero-GmbH/keycloak-operator/internal/keycloak"
	"github.com/Hostzero-GmbH/keycloak-operator/internal/telemetry"
)

// KeycloakUserCredentialReconciler reconciles a KeycloakUserCredential object
type KeycloakUserCredentialReconciler struct {
	client.Client
	Scheme        *runtime.Scheme
	ClientManager *keycloak.ClientManager
}

// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakusercredentials,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakusercredentials/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakusercredentials/finalizers,verbs=update
// +kubebuilder:rbac:groups=keycloak.hostzero.com,resources=keycloakusers,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;patch;delete

// Reconcile handles KeycloakUserCredential reconciliation
func (r *KeycloakUserCredentialReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)
	startTime := time.Now()
	controllerName := "KeycloakUserCredential"

	// Fetch the KeycloakUserCredential
	cred := &keycloakv1beta1.KeycloakUserCredential{}
	if err := r.Get(ctx, req.NamespacedName, cred); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		log.Error(err, "unable to fetch KeycloakUserCredential")
		RecordReconcile(controllerName, false, time.Since(startTime).Seconds())
		RecordError(controllerName, "fetch_error")
		return ctrl.Result{}, err
	}

	// Defer metrics recording
	defer func() {
		RecordReconcile(controllerName, cred.Status.Ready, time.Since(startTime).Seconds())
	}()

	// Handle deletion
	if !cred.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(cred, FinalizerName) {
			// Optionally delete the secret if we created it
			if cred.Status.SecretCreated {
				secret := &corev1.Secret{}
				secretName := types.NamespacedName{
					Name:      cred.Spec.UserSecret.SecretRefName(),
					Namespace: cred.Namespace,
				}
				if err := r.Get(ctx, secretName, secret); err == nil {
					if err := r.Delete(ctx, secret); err != nil {
						log.Error(err, "failed to delete secret")
					}
				}
			}

			controllerutil.RemoveFinalizer(cred, FinalizerName)
			if err := r.Update(ctx, cred); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	// Add finalizer if not present
	if !controllerutil.ContainsFinalizer(cred, FinalizerName) {
		controllerutil.AddFinalizer(cred, FinalizerName)
		if err := r.Update(ctx, cred); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	if cred.Spec.UserSecret.UsesDeprecatedSecretName() {
		warnDeprecatedField(ctx, cred, "spec.userSecret.secretName", "spec.userSecret.name")
	}
	if cred.Spec.UserSecret.UsesDeprecatedPasswordPolicy() {
		warnDeprecatedField(ctx, cred, "spec.userSecret.passwordPolicy", "spec.userSecret.passwordGeneration")
	}

	// Get the referenced user
	user, err := r.getReferencedUser(ctx, cred)
	if err != nil {
		RecordError(controllerName, "user_not_ready")
		return r.updateStatus(ctx, cred, false, "UserNotReady", err.Error(), "", 0)
	}

	// Check if user is ready
	if !user.Status.Ready || user.Status.UserID == "" {
		return r.updateStatus(ctx, cred, false, "UserNotReady", "Referenced user is not ready", "", 0)
	}

	// Get Keycloak client
	kc, realmName, err := r.getKeycloakClient(ctx, user)
	if err != nil {
		RecordError(controllerName, "instance_not_ready")
		return r.updateStatus(ctx, cred, false, "InstanceNotReady", err.Error(), "", 0)
	}

	// Get or create the secret
	secret, created, err := r.ensureSecret(ctx, cred, user)
	if err != nil {
		RecordError(controllerName, "secret_error")
		return r.updateStatus(ctx, cred, false, "SecretError", err.Error(), "", 0)
	}

	// Get password from secret
	passwordKey := cred.Spec.UserSecret.PasswordKey
	if passwordKey == "" {
		passwordKey = "password"
	}

	password, ok := secret.Data[passwordKey]
	if !ok || len(password) == 0 {
		RecordError(controllerName, "invalid_secret")
		return r.updateStatus(ctx, cred, false, "InvalidSecret", fmt.Sprintf("Secret missing key: %s", passwordKey), "", 0)
	}

	// Calculate password hash to detect changes
	passwordHash := hashPassword(password)

	// Check if password has changed since last sync
	needsSync := cred.Status.PasswordHash != passwordHash ||
		cred.Status.ObservedGeneration != cred.Generation ||
		!cred.Status.Ready

	if needsSync {
		// Set the password in Keycloak
		if err := kc.SetPassword(ctx, realmName, user.Status.UserID, string(password), false); err != nil {
			RecordError(controllerName, "keycloak_api_error")
			return r.updateStatus(ctx, cred, false, "PasswordSyncFailed", fmt.Sprintf("Failed to set password: %v", err), "", 0)
		}
		log.Info("password synchronized", "user", user.Name, "secret", secret.Name, "hashChanged", cred.Status.PasswordHash != passwordHash)
	} else {
		log.V(1).Info("password unchanged, skipping sync", "user", user.Name)
	}

	// Update status - only set SecretCreated to true if we created it,
	// but don't reset it to false if it was already created previously
	if created {
		cred.Status.SecretCreated = true
	}
	cred.Status.ResourcePath = user.Status.ResourcePath
	cred.Status.PasswordHash = passwordHash
	cred.Status.SecretResourceVersion = secret.ResourceVersion
	return r.updateStatus(ctx, cred, true, "Ready", "Credentials synchronized", passwordHash, cred.Generation)
}

func (r *KeycloakUserCredentialReconciler) getReferencedUser(ctx context.Context, cred *keycloakv1beta1.KeycloakUserCredential) (*keycloakv1beta1.KeycloakUser, error) {
	user := &keycloakv1beta1.KeycloakUser{}
	if err := r.Get(ctx, types.NamespacedName{
		Name:      cred.Spec.UserRef.Name,
		Namespace: cred.Namespace,
	}, user); err != nil {
		return nil, fmt.Errorf("failed to get KeycloakUser %s/%s: %w", cred.Namespace, cred.Spec.UserRef.Name, err)
	}

	return user, nil
}

func (r *KeycloakUserCredentialReconciler) getKeycloakClient(ctx context.Context, user *keycloakv1beta1.KeycloakUser) (*keycloak.Client, string, error) {
	res, err := ResolveRealm(ctx, r.Client, r.ClientManager, user.Namespace, user.Spec.RealmRef, user.Spec.ClusterRealmRef)
	if err != nil {
		return nil, "", err
	}
	return res.Client, res.RealmName, nil
}

func (r *KeycloakUserCredentialReconciler) ensureSecret(ctx context.Context, cred *keycloakv1beta1.KeycloakUserCredential, user *keycloakv1beta1.KeycloakUser) (*corev1.Secret, bool, error) {
	secretName := types.NamespacedName{
		Name:      cred.Spec.UserSecret.SecretRefName(),
		Namespace: cred.Namespace,
	}

	secret := &corev1.Secret{}
	err := r.Get(ctx, secretName, secret)

	if err == nil {
		// Secret exists
		return secret, false, nil
	}

	if !errors.IsNotFound(err) {
		return nil, false, err
	}

	// Secret doesn't exist
	if !cred.Spec.UserSecret.Create {
		return nil, false, fmt.Errorf("secret %s not found and create=false", secretName)
	}

	// Create the secret
	password, err := r.generatePassword(cred.Spec.UserSecret.GenerationRules())
	if err != nil {
		return nil, false, fmt.Errorf("failed to generate password: %w", err)
	}

	usernameKey := cred.Spec.UserSecret.UsernameKey
	if usernameKey == "" {
		usernameKey = "username"
	}
	passwordKey := cred.Spec.UserSecret.PasswordKey
	if passwordKey == "" {
		passwordKey = "password"
	}

	// Prefer the resolved username from status; it also covers service-account
	// users, whose username is derived by Keycloak and absent from spec.
	username := user.Status.Username
	if username == "" {
		username = identifierValue(user.Spec.Username)
	}

	secret = &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cred.Spec.UserSecret.SecretRefName(),
			Namespace: cred.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "keycloak-operator",
				"keycloak.hostzero.com/user":   user.Name,
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			usernameKey: []byte(username),
			passwordKey: []byte(password),
		},
	}

	// Add email if key is specified
	if cred.Spec.UserSecret.EmailKey != "" {
		// Would need to extract email from user definition
		secret.Data[cred.Spec.UserSecret.EmailKey] = []byte("")
	}

	// Set owner reference
	if err := controllerutil.SetControllerReference(cred, secret, r.Scheme); err != nil {
		return nil, false, err
	}

	if err := r.Create(ctx, secret); err != nil {
		return nil, false, err
	}

	return secret, true, nil
}

// Character classes used to build the password alphabet. The default symbol
// set is restricted to punctuation that survives shell quoting and connection
// strings unescaped, since these passwords are consumed by applications
// reading the generated Secret.
const (
	passwordLowercase      = "abcdefghijklmnopqrstuvwxyz"
	passwordUppercase      = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	passwordNumbers        = "0123456789"
	passwordDefaultSymbols = "!#%*+-.:=?@_"
)

// passwordClass is one character class of a generated password together with
// the number of characters that must come from it.
type passwordClass struct {
	chars []rune
	min   int
}

// passwordRules resolves the generation rules: the password length
// and the enabled character classes with their minimum counts. The rules are
// applied as given. Whether the result satisfies the realm's password policy
// is up to whoever writes the spec.
func passwordRules(rules *keycloakv1beta1.PasswordGenerationSpec) (int, []passwordClass, error) {
	if rules == nil {
		rules = &keycloakv1beta1.PasswordGenerationSpec{}
	}

	length := 24
	if rules.Length > 0 {
		length = rules.Length
	}
	symbols := passwordDefaultSymbols
	if rules.Symbols != "" {
		symbols = rules.Symbols
	}

	candidates := []struct {
		name    string
		chars   string
		enabled bool
		min     *int
	}{
		{"minLowercase", passwordLowercase, true, rules.MinLowercase},
		{"minUppercase", passwordUppercase, true, rules.MinUppercase},
		{"minNumbers", passwordNumbers, rules.IncludeNumbers == nil || *rules.IncludeNumbers, rules.MinNumbers},
		{"minSymbols", symbols, rules.IncludeSymbols == nil || *rules.IncludeSymbols, rules.MinSymbols},
	}

	var classes []passwordClass
	var unset []int
	required := 0
	for _, c := range candidates {
		if !c.enabled {
			if c.min != nil && *c.min > 0 {
				return 0, nil, fmt.Errorf("%s is %d but the character class is not included", c.name, *c.min)
			}
			continue
		}
		class := passwordClass{chars: []rune(c.chars)}
		if c.min == nil {
			unset = append(unset, len(classes))
		} else if *c.min > 0 {
			class.min = *c.min
			required += class.min
		}
		classes = append(classes, class)
	}
	if required > length {
		return 0, nil, fmt.Errorf("minimum character counts add up to %d, more than the password length %d", required, length)
	}

	// A minimum that was not set defaults to 1, as far as the length allows.
	for _, i := range unset {
		if required == length {
			break
		}
		classes[i].min = 1
		required++
	}

	return length, classes, nil
}

func (r *KeycloakUserCredentialReconciler) generatePassword(rules *keycloakv1beta1.PasswordGenerationSpec) (string, error) {
	length, classes, err := passwordRules(rules)
	if err != nil {
		return "", err
	}

	var alphabet []rune
	password := make([]rune, 0, length)
	for _, class := range classes {
		alphabet = append(alphabet, class.chars...)
		for i := 0; i < class.min; i++ {
			c, err := randomChar(class.chars)
			if err != nil {
				return "", err
			}
			password = append(password, c)
		}
	}

	for len(password) < length {
		c, err := randomChar(alphabet)
		if err != nil {
			return "", err
		}
		password = append(password, c)
	}

	// The minimum characters are at fixed positions until shuffled.
	if err := shuffle(password); err != nil {
		return "", err
	}

	return string(password), nil
}

// randomChar returns one uniformly chosen character of s. rand.Int is used
// rather than reducing a random byte modulo len(s), which would bias the
// result toward the start of the alphabet.
func randomChar(s []rune) (rune, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(int64(len(s))))
	if err != nil {
		return 0, err
	}
	return s[n.Int64()], nil
}

// shuffle performs a Fisher-Yates shuffle using crypto/rand.
func shuffle(b []rune) error {
	for i := len(b) - 1; i > 0; i-- {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return err
		}
		j := int(n.Int64())
		b[i], b[j] = b[j], b[i]
	}
	return nil
}

func (r *KeycloakUserCredentialReconciler) updateStatus(ctx context.Context, cred *keycloakv1beta1.KeycloakUserCredential, ready bool, status, message, passwordHash string, observedGeneration int64) (ctrl.Result, error) {
	cred.Status.Ready = ready
	cred.Status.Status = status
	cred.Status.Message = message
	if passwordHash != "" {
		cred.Status.PasswordHash = passwordHash
	}
	if observedGeneration > 0 {
		cred.Status.ObservedGeneration = observedGeneration
	}

	cred.Status.Conditions = setReadyCondition(cred.Status.Conditions, ready, status, message)

	return writeStatusIfChanged(ctx, r.Client, cred, ready)
}

// hashPassword creates a SHA256 hash of the password for change detection
func hashPassword(password []byte) string {
	hash := sha256.Sum256(password)
	return hex.EncodeToString(hash[:])
}

// SetupWithManager sets up the controller with the Manager
func (r *KeycloakUserCredentialReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&keycloakv1beta1.KeycloakUserCredential{}).
		Owns(&corev1.Secret{}).
		// Watch for changes to referenced Secrets (for existing secrets not created by us)
		Watches(
			&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.findCredentialsForSecret),
		).
		Complete(telemetry.WrapReconciler("KeycloakUserCredential", r))
}

// findCredentialsForSecret maps a Secret to the KeycloakUserCredential that references it
func (r *KeycloakUserCredentialReconciler) findCredentialsForSecret(ctx context.Context, obj client.Object) []reconcile.Request {
	secret := obj.(*corev1.Secret)
	log := log.FromContext(ctx)

	// List all KeycloakUserCredentials in the same namespace
	var credList keycloakv1beta1.KeycloakUserCredentialList
	if err := r.List(ctx, &credList, client.InNamespace(secret.Namespace)); err != nil {
		log.Error(err, "failed to list KeycloakUserCredentials")
		return nil
	}

	var requests []reconcile.Request
	for _, cred := range credList.Items {
		// Check if this credential references this secret
		if cred.Spec.UserSecret.SecretRefName() == secret.Name {
			log.V(1).Info("secret changed, triggering reconcile",
				"secret", secret.Name,
				"credential", cred.Name,
				"resourceVersion", secret.ResourceVersion,
			)
			requests = append(requests, reconcile.Request{
				NamespacedName: types.NamespacedName{
					Name:      cred.Name,
					Namespace: cred.Namespace,
				},
			})
		}
	}

	return requests
}
