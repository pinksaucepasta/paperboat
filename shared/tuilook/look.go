// Package tuilook carries the appearance and keys of pb's question boxes through a context, so shared/selector and
// shared/prompt do not depend on where a program keeps its preferences.
package tuilook

import (
	"context"
	"maps"
)

// Look is how the screens are drawn and which extra keys they answer. An empty field means the default.
type Look struct {
	Theme, Accent, Density, Mouse string
	Keys                          map[string]string
}

type contextKey struct{}

func defaults() Look {
	return Look{Theme: "terminal", Density: "comfortable", Mouse: "on", Keys: map[string]string{
		"up": "up", "down": "down", "select": "enter", "back": "esc",
		"preview_open": "o", "preview_background": "b", "preview_tunnel": "t", "preview_stop": "s",
	}}
}

// WithContext stores look, with the defaults filled in for what it leaves empty.
func WithContext(ctx context.Context, look Look) context.Context {
	result := defaults()
	if look.Theme != "" {
		result.Theme = look.Theme
	}
	result.Accent = look.Accent
	if look.Density != "" {
		result.Density = look.Density
	}
	if look.Mouse != "" {
		result.Mouse = look.Mouse
	}
	maps.Copy(result.Keys, look.Keys)
	return context.WithValue(ctx, contextKey{}, result)
}

// FromContext returns the stored look, or the defaults. The caller must not change Keys.
func FromContext(ctx context.Context) Look {
	if ctx != nil {
		if look, ok := ctx.Value(contextKey{}).(Look); ok {
			return look
		}
	}
	return defaults()
}
