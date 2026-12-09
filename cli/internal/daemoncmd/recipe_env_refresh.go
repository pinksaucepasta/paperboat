package daemoncmd

import (
	"context"
	"runtime"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// removeMachineRecipeEnv takes the recipe's vault ENV out of every file, the service manager and the
// record of this daemon's scope, and records that there is none, so `pb env run` neither reads the old
// values nor waits for new ones (P-21). A plain user's daemon cannot change root's machine-wide copy (the
// root host service removes that one); it removes its own copy, if any.
func removeMachineRecipeEnv() error {
	env := systemenv.Host(runtime.GOOS)
	if env.UserHome != "" {
		own := env
		own.Home, own.UserHome = env.UserHome, ""
		_, err := own.Remove(systemenv.HostManager(own)) // Windows: the user's HKCU names; Unix: none
		return err
	}
	_, err := env.Decline(systemenv.HostManager(env))
	return err
}

// recipeEnvRefreshInterval is how soon changed or removed vault values reach the machine-wide ENV
// when no recipe event arrives (a value edit does not change the recipe).
const recipeEnvRefreshInterval = 5 * time.Minute

// refreshRecipeEnvironment rewrites the machine-wide recipe ENV now (at boot it re-applies launchctl
// setenv and systemd set-environment) and then every interval, while the recipe wants it. pb decides
// from the recipe itself, so a recipe that declines removes it.
func refreshRecipeEnvironment(ctx context.Context, applier *recipeApplier, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if applier.load().SystemHook {
			if _, err := applier.run(ctx, "env", "hook", "--install", "--system"); err != nil && ctx.Err() == nil {
				diagnosticlog.TryWarn("machine-wide recipe ENV refresh failed", "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
