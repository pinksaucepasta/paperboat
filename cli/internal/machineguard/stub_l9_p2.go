package machineguard

import "context"

// Stub for P8 so P2 compiles; L9 removes this file at integration.

// InProcessConfig is what paperboatd passes to the in-process guard. TODO(l9-p8): P8 owns the real fields.
type InProcessConfig struct {
	ControlURL string
	Container  bool // no service manager (container): serve without nft rules when they cannot apply
}

// RunInProcess runs the machine guard inside paperboatd until ctx ends. TODO(l9-p8).
func RunInProcess(ctx context.Context, cfg InProcessConfig) error { <-ctx.Done(); return nil }
