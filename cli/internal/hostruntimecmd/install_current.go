package hostruntimecmd

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

type currentCheckKey struct{}

type menuBarKey struct{}

// WithMenuBarChoice is pb install's choice of the menu bar app: off with --no-menu-bar, else on. An install without a
// choice (pb login, pb pair) keeps the one recorded.
func WithMenuBarChoice(ctx context.Context, off bool) context.Context {
	return context.WithValue(ctx, menuBarKey{}, off)
}

// menuBarChoice is (off, chosen) from WithMenuBarChoice.
func menuBarChoice(ctx context.Context) (off, chosen bool) {
	off, chosen = ctx.Value(menuBarKey{}).(bool)
	return off, chosen
}

// WithCurrentCheck gives an install the caller's check that source is already the active, healthy build: the install
// then changes nothing and restarts nothing (update-matrix 12-05). Tailscale skips the version it already runs the same
// way (~/ref/tailscale/clientupdate/clientupdate.go:334). The check lives with the caller, which can ask the updater,
// the daemon and hostd.
func WithCurrentCheck(ctx context.Context, check func(context.Context, installsource.Source) bool) context.Context {
	return context.WithValue(ctx, currentCheckKey{}, check)
}

// alreadyCurrent: no other server is selected and the caller's check finds source active and healthy.
func alreadyCurrent(ctx context.Context, source installsource.Source, selected string) bool {
	check, _ := ctx.Value(currentCheckKey{}).(func(context.Context, installsource.Source) bool)
	if check == nil || (selected != "" && !sameServer(selected, serviceServer(ctx))) {
		return false
	}
	// A changed menu bar choice is a change: the install records it and paperboatd places or removes the app.
	if off, chosen := menuBarChoice(ctx); chosen && (off && trayPlaced() || !off && trayPossible() && !trayPlaced()) {
		return false
	}
	return check(ctx, source)
}

// trayPossible and trayPlaced: the menu bar app can show here, and is in place; tests replace them.
var (
	trayPossible = hostinstall.TrayPossible
	trayPlaced   = func() bool {
		_, err := os.Stat(hostinstall.TrayExecutable())
		return err == nil
	}
)

// adminCall is adminapi.Call; tests replace it.
var adminCall = adminapi.Call

// serviceServer is the server the running installation uses, from paperboatd's status: any account may read it,
// while install.json is root's ("" when the service does not answer).
func serviceServer(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	response, err := adminCall(ctx, adminapi.Request{Op: adminapi.OpStatus})
	var status adminapi.Status
	if err != nil || !response.OK || json.Unmarshal(response.Result, &status) != nil {
		return ""
	}
	return status.ControlURL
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
