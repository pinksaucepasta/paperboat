package machineguard

import (
	"context"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
)

// RunInProcess runs the machine guard inside paperboatd (root / SYSTEM) until ctx ends (L9 P8; paperboatd's shared
// supervisor calls it on every OS). The guard has no unit, launch job, task or account of its own any more: the
// protected names, loopback addresses, ports, trust and default-deny rules behave exactly as before, served on the
// same control socket / pipe. cfg.TCPListeners is the caller's machineservices.GuardLister() (machineservices
// imports this package). A Serve failure is returned; paperboatd logs it and restarts the guard with its backoff.
func RunInProcess(ctx context.Context, cfg Config) error {
	if cfg.Socket == "" {
		cfg.Socket = DefaultSocket
	}
	if cfg.StateDir == "" {
		cfg.StateDir = DefaultStateDir
	}
	if strings.TrimSpace(cfg.LoopbackCIDR) == "" {
		cfg.LoopbackCIDR = machineloopback.DefaultCIDR
	}
	return serveInProcess(ctx, cfg)
}

// serveInProcess is Serve; tests replace it.
var serveInProcess = Serve
