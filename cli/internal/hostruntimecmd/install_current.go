package hostruntimecmd

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

type currentCheckKey struct{}

// WithCurrentCheck gives an install the caller's check that source is already the active, healthy build: the install
// then changes nothing and restarts nothing (update-matrix 12-05). Tailscale skips the version it already runs the same
// way (~/ref/tailscale/clientupdate/clientupdate.go:334). The check lives with the caller, which can ask the updater,
// the daemon and hostd.
func WithCurrentCheck(ctx context.Context, check func(context.Context, installsource.Source) bool) context.Context {
	return context.WithValue(ctx, currentCheckKey{}, check)
}

// alreadyCurrent: nothing forces a reinstall (--force, an offline bundle, another server) and the caller's check
// finds source active and healthy.
func alreadyCurrent(ctx context.Context, source installsource.Source, force bool, bundlePath, selected, installed string) bool {
	check, _ := ctx.Value(currentCheckKey{}).(func(context.Context, installsource.Source) bool)
	if check == nil || force || bundlePath != "" || !sameServer(selected, installed) {
		return false
	}
	return check(ctx, source)
}

// sameServer: no server was selected, or it is the one the installation already uses.
func sameServer(selected, installed string) bool {
	if selected == "" {
		return true
	}
	normalized, err := config.NormalizeServerURL(installed)
	return err == nil && normalized == selected
}

// installServer is --server, else the configured server.
func installServer(selected string) (string, error) {
	if selected != "" {
		return selected, nil
	}
	cfg, err := config.Load("")
	if err != nil {
		return "", err
	}
	return cfg.ServerURL, nil
}
