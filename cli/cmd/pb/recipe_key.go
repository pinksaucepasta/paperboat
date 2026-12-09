package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
	"github.com/spf13/cobra"
)

// saveRecipeKey writes this machine's recipe key file (internal/recipekey) for a fresh pairing.
func saveRecipeKey(cfg *config.Config, token recipe.Token) error {
	f, err := recipekey.New(token)
	if err != nil {
		return err
	}
	return recipekey.Save(cfg.Path(), f)
}

// recipeMachineEnvironment reads the vaults this machine's recipe reads with the recipe key: the
// values, the recipe itself, and whether this machine was paired from a recipe at all.
func recipeMachineEnvironment(ctx context.Context, command *cobra.Command) (map[string]string, json.RawMessage, bool, error) {
	cfg, err := config.Load(configPathFlag(command))
	if err != nil {
		return nil, nil, false, err
	}
	key, ok, err := recipekey.Load(cfg.Path())
	if err != nil || !ok {
		return nil, nil, false, err
	}
	client, err := backendClient(actionContext(command, nil))
	if err != nil {
		return nil, nil, true, err
	}
	state, err := client.RecipeMachine(ctx)
	if errors.Is(err, api.ErrUnauthenticated) {
		// A bare 401 is also what a server swap answers for a while; the refresh's answer (invalid_grant for
		// a revoked recipe session) is final, so `pb env hook --install --system` can drop the values (P-21).
		if d, depsErr := buildDeps(actionContext(command, nil)); depsErr == nil {
			if refresher, ok := d.auth.(interface {
				Refresh() (config.Credential, error)
			}); ok {
				if _, refreshErr := refresher.Refresh(); refreshErr != nil {
					err = errors.Join(err, refreshErr)
				}
			}
		}
	}
	if err != nil {
		return nil, nil, true, fmt.Errorf("read the recipe's vaults: %w", friendlyCommandError(err))
	}
	// After a rotate, the recipe's new key arrives sealed to this machine.
	if len(state.MachineKey) > 0 {
		if key, _, err = recipekey.Rotated(cfg.Path(), key, state.MachineKey); err != nil {
			return nil, nil, true, err
		}
	}
	out := map[string]string{}
	for _, v := range state.Vaults {
		vaultKey, err := recipe.UnwrapWithPrivate(key.PrivateKey, recipe.RecipeVaultInfo(v.Name, key.TokenID), v.Wrapped)
		if err != nil {
			return nil, nil, true, fmt.Errorf("open vault %s with this machine's recipe key: %w", v.Name, err)
		}
		values, err := recipe.OpenValues(vaultKey, v.Name, v.KeyEpoch, v.Envelope)
		clear(vaultKey)
		if err != nil {
			return nil, nil, true, fmt.Errorf("open the values of vault %s: %w", v.Name, err)
		}
		for name, value := range values {
			if envHookName(name) && !strings.ContainsRune(value, 0) {
				out[name] = value
			}
		}
	}
	return out, state.Recipe, true, nil
}

// recipeVaultEnvironment is NAME=value for every value of the vaults this machine's recipe reads; on
// a machine not paired from a recipe it is empty.
var recipeVaultEnvironment = func(ctx context.Context, command *cobra.Command) ([]string, error) {
	values, _, _, err := recipeMachineEnvironment(ctx, command)
	if err != nil || len(values) == 0 {
		return nil, err
	}
	out := make([]string, 0, len(values))
	for name, value := range values {
		out = append(out, name+"="+value)
	}
	sort.Strings(out)
	return out, nil
}

// withRecipeVaultValues adds the recipe's vault values under names the runtime did not set.
func withRecipeVaultValues(ctx context.Context, command *cobra.Command, values []string) ([]string, error) {
	extra, err := recipeVaultEnvironment(ctx, command)
	// A user who cannot read the recipe key (the pairing user's, 0600) or has none of their own gets
	// the recipe part from the machine-wide record the daemon keeps; their own values load either way.
	// A final refusal joined with a permission error still wins.
	if denied := errors.Is(err, fs.ErrPermission) && !sessionauth.RecipeAccessEnded(err); denied || err == nil && extra == nil {
		extra, err = envHookSystemEnv().Values(), nil
	}
	if err != nil || len(extra) == 0 {
		return values, err
	}
	seen := map[string]bool{}
	for _, entry := range values {
		name, _, _ := strings.Cut(entry, "=")
		seen[name] = true
	}
	for _, entry := range extra {
		name, _, _ := strings.Cut(entry, "=")
		if !seen[name] {
			values = append(values, entry)
		}
	}
	return values, nil
}
