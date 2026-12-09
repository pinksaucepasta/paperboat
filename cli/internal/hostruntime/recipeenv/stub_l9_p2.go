// Package recipeenv is paperboatd's recipe binding and machine-wide ENV (P8). P2 stubs; L9 removes at integration.
package recipeenv

import "context"

// Deps is what paperboatd gives the recipe loop. TODO(l9-p8): P8 owns the real fields.
type Deps struct {
	ControlURL string
}

func Run(ctx context.Context, deps Deps) error     { <-ctx.Done(); return nil } // TODO(l9-p8)
func Bind(ctx context.Context, token string) error { return nil }               // TODO(l9-p8)
func Remove(ctx context.Context) error             { return nil }               // TODO(l9-p8)
