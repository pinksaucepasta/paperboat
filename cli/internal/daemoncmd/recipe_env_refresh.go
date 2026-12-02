package daemoncmd

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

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
