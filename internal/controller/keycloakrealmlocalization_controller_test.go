package controller

import (
	"reflect"
	"testing"
)

func TestDiffLocalizationTexts(t *testing.T) {
	tests := []struct {
		name       string
		desired    map[string]string
		current    map[string]string
		wantUpsert map[string]string
		wantRemove []string
	}{
		{
			name:       "in sync writes nothing",
			desired:    map[string]string{"hello": "Welt", "bye": "Tschüss"},
			current:    map[string]string{"bye": "Tschüss", "hello": "Welt"},
			wantUpsert: map[string]string{},
		},
		{
			name:       "added and changed keys are upserted",
			desired:    map[string]string{"hello": "Hallo", "new": "Neu", "same": "x"},
			current:    map[string]string{"hello": "Welt", "same": "x"},
			wantUpsert: map[string]string{"hello": "Hallo", "new": "Neu"},
		},
		{
			name:       "undeclared keys are removed in sorted order",
			desired:    map[string]string{"keep": "x"},
			current:    map[string]string{"keep": "x", "zeta": "z", "alpha": "a"},
			wantUpsert: map[string]string{},
			wantRemove: []string{"alpha", "zeta"},
		},
		{
			name:       "no declared texts removes every override",
			desired:    nil,
			current:    map[string]string{"hello": "Welt"},
			wantUpsert: map[string]string{},
			wantRemove: []string{"hello"},
		},
		{
			name:       "an empty text is a value, not a removal",
			desired:    map[string]string{"hello": ""},
			current:    map[string]string{"hello": "Welt"},
			wantUpsert: map[string]string{"hello": ""},
		},
		{
			name:       "nothing declared and nothing held",
			wantUpsert: map[string]string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upsert, remove := diffLocalizationTexts(tt.desired, tt.current)
			if !reflect.DeepEqual(upsert, tt.wantUpsert) {
				t.Errorf("upsert = %v, want %v", upsert, tt.wantUpsert)
			}
			if !reflect.DeepEqual(remove, tt.wantRemove) {
				t.Errorf("remove = %v, want %v", remove, tt.wantRemove)
			}
		})
	}
}

func TestUnremovableKeys(t *testing.T) {
	tests := []struct {
		name   string
		remove []string
		want   []string
	}{
		{name: "nothing to remove", remove: nil, want: nil},
		{name: "plain message keys", remove: []string{"birthdate", "loginTitle", "user.attribute-name_1", "a~b"}, want: nil},
		{name: "slash", remove: []string{"ok", "a/b"}, want: []string{"a/b"}},
		{name: "dot segment", remove: []string{".."}, want: []string{".."}},
		{name: "single dot", remove: []string{"."}, want: []string{"."}},
		{name: "slash only", remove: []string{"/"}, want: []string{"/"}},
		{name: "dots inside a longer key", remove: []string{"...", "a..b", ".hidden"}, want: nil},
		{name: "characters that are percent-encoded", remove: []string{"100%", "two words", "why?", "a#b", "a;b", "a:b", "a+b", "${x}", `a\b`, "größe"}, want: nil},
		{name: "empty key", remove: []string{""}, want: []string{""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := unremovableKeys(tt.remove); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("unremovableKeys(%q) = %q, want %q", tt.remove, got, tt.want)
			}
		})
	}
}
