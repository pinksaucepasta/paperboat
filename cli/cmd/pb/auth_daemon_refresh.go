package main

import (
	"context"
	"fmt"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// signedInDaemonRefreshTimeout bounds starting the daemon and its first inventory refresh after a
// sign-in. The refresh walks the account's machines, which takes several seconds on a large account
// when the control plane is slow; a timeout here leaves the sign-in saved but the login failed.
const signedInDaemonRefreshTimeout = 60 * time.Second

// refreshSignedInDaemon starts the daemon for cfg's sign-in. newSignIn (another account or session than the one the
// running daemon started with) restarts it first: the managed SSH identity is bound at daemon start.
func refreshSignedInDaemon(ctx context.Context, cfg *config.Config, newSignIn bool) error {
	matches, err := localDaemonRegistrationMatches(cfg)
	if err != nil || !matches {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, signedInDaemonRefreshTimeout)
	defer cancel()
	if newSignIn {
		if err := restartDaemonForNewSignIn(ctx, cfg); err != nil {
			// The sign-in stands; the old identity stays until the daemon restarts.
			return fmt.Errorf("signed in, but the running daemon could not restart for the new sign-in; run `pb daemon restart`: %w", err)
		}
	}
	_, _, err = startLocalDaemonAndWait(ctx, cfg, installDependenciesOf(ctx).installService)
	if err != nil {
		return err
	}
	paths, err := hostDependenciesOf(ctx).daemonPaths()
	if err != nil {
		return err
	}
	client, err := localapi.NewClient(paths.SocketPath, signedInDaemonRefreshTimeout)
	if err != nil {
		return err
	}
	return client.RefreshInventory(ctx)
}

// stopDaemonForNewSignIn is a seam for tests.
var stopDaemonForNewSignIn = daemoncmd.StopForNewSignIn

// signInChanged reports a sign-in for another account or session than the previous one.
func signInChanged(previousAccount, previousSession, account, session string) bool {
	return previousAccount != account || previousSession != session
}

// renameInventoryRefreshTimeout bounds the refresh after a rename; the rename itself is already done.
const renameInventoryRefreshTimeout = 20 * time.Second

// refreshLocalInventory asks the running daemon to re-read the account's machines, so `pb status`
// shows a change this command just made. Without a running daemon there is nothing to refresh.
func refreshLocalInventory(ctx context.Context) error {
	return askLocalInventory(ctx, (*localapi.Client).RefreshInventory)
}

// applyLocalWorkspace has the running daemon name local machines after the workspace just saved.
func applyLocalWorkspace(ctx context.Context) error {
	return askLocalInventory(ctx, (*localapi.Client).WorkspaceChanged)
}

func askLocalInventory(ctx context.Context, ask func(*localapi.Client, context.Context) error) error {
	paths, err := hostDependenciesOf(ctx).daemonPaths()
	if err != nil {
		return err
	}
	client, err := localapi.NewClient(paths.SocketPath, renameInventoryRefreshTimeout)
	if err != nil {
		return err
	}
	return ask(client, ctx)
}
