package machineguard

import "context"

// Stubs mirroring P8's origin/l9/p8 signatures so P2 compiles; L9 removes this file at integration.

// RunInProcess runs the machine guard inside paperboatd until ctx ends (P8: in_process.go).
func RunInProcess(ctx context.Context, cfg Config) error { <-ctx.Done(); return nil }

// FailClosed loads the guard's block-only rules (P8: server_*.go).
func FailClosed(context.Context) error { return nil }
