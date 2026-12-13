package controller

import (
	"context"
	"sync"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

// deprecationWarned remembers, per object and field, the generation a
// deprecation warning was last logged for.
var deprecationWarned sync.Map

type deprecationKey struct {
	uid   types.UID
	field string
}

// warnDeprecatedField logs that obj sets a deprecated spec field. Objects are
// reconciled on every sync period, so the warning is logged once per object
// generation (and again after an operator restart) rather than every time.
// It reports whether it logged.
func warnDeprecatedField(ctx context.Context, obj client.Object, field, replacement string) bool {
	key := deprecationKey{uid: obj.GetUID(), field: field}
	if last, ok := deprecationWarned.Load(key); ok && last.(int64) == obj.GetGeneration() {
		return false
	}
	deprecationWarned.Store(key, obj.GetGeneration())

	log.FromContext(ctx).Info("deprecated field in use; it will be removed in the next API version",
		"field", field,
		"replacement", replacement,
	)
	return true
}
