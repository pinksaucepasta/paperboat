package machineguard

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
)

// RunInProcess runs the machine guard inside paperboatd (root / SYSTEM) until ctx ends (L9 P8; paperboatd's shared
// supervisor calls it on every OS). The guard has no unit, launch job, task or account of its own any more: the
// protected names, loopback addresses, ports, trust and default-deny rules behave exactly as before, served on the
// same control socket / pipe. cfg.TCPListeners is the caller's machineservices.GuardLister() (machineservices
// imports this package). A Serve failure is returned; paperboatd logs it and restarts the guard with its backoff.
func RunInProcess(ctx context.Context, cfg Config) error {
	if cfg.Socket == "" {
		cfg.Socket = DefaultSocket()
	}
	if cfg.StateDir == "" {
		cfg.StateDir = DefaultStateDir
	}
	if strings.TrimSpace(cfg.LoopbackCIDR) == "" {
		cfg.LoopbackCIDR = machineloopback.DefaultCIDR
	}
	// Fail closed before any guard socket is bound and again after the guard stopped, however it stopped (L9 D1). A
	// container without nft or CAP_NET_ADMIN has no rules at all; Serve says so once (applyRules).
	closeRules := func(ctx context.Context) error {
		if err := failClosed(ctx); err != nil && !cfg.Container {
			return err
		}
		return nil
	}
	if err := closeRules(ctx); err != nil {
		return fmt.Errorf("machine guard: load the fail-closed rules: %w", err)
	}
	if cfg.BrowserDomain == "" && cfg.ControlURL != "" {
		// A restart reuses the recorded domain: no network call before the socket opens.
		domains, err := loadBrowserDomains(cfg.StateDir)
		if err == nil && domains.Default == "" {
			discoverCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			cfg.BrowserDomain, err = discoverDomain(discoverCtx, cfg.ControlURL)
			cancel()
		}
		if err != nil {
			return fmt.Errorf("machine guard: local access domain: %w", err)
		}
	}
	err := serveInProcess(ctx, cfg)
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return errors.Join(err, closeRules(stopCtx))
}

// serveInProcess and failClosed are Serve and FailClosed; tests replace them.
var (
	serveInProcess = Serve
	failClosed     = FailClosed
	discoverDomain = DiscoverBrowserDomain
)
