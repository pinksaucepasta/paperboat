// Package rootupdate is paperboatd's self-update (P7). This file mirrors P7's signatures on origin/l9/p7 so P2
// compiles; L9 removes it at integration.
package rootupdate

import (
	"context"
	"encoding/json"
)

// Deps is the subset of P7's Deps that paperboatd sets.
type Deps struct {
	MachineID    func(context.Context) (string, error)
	Eligible     func(context.Context) bool
	LoginUserSID string
	Restart      func(context.Context) error
}

func Run(ctx context.Context, deps Deps) error                                      { <-ctx.Done(); return nil }
func Now(ctx context.Context) (json.RawMessage, error)                              { return json.RawMessage(`{}`), nil }
func State() (json.RawMessage, error)                                               { return json.RawMessage(`{}`), nil }
func ConfirmOrRollback(ctx context.Context, ready func(context.Context) bool) error { return nil }
func EarlyStart(ctx context.Context, restart func(context.Context) error) error     { return nil }
func SetChannel(channel string) error                                               { return nil }
