package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipeenroll"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// recipeTokenFromPair returns the recipe token `pb pair` was given: the argument, else PB_RECIPE
// when no enrollment token was given. ok is false when pairing is by enrollment token.
func recipeTokenFromPair(args []string, enrollmentGiven bool) (token string, ok bool, err error) {
	if len(args) == 1 {
		if enrollmentGiven {
			return "", false, localArgumentError("give a recipe token or an enrollment token, not both")
		}
		return args[0], true, nil
	}
	if v := strings.TrimSpace(os.Getenv("PB_RECIPE")); v != "" && !enrollmentGiven {
		return v, true, nil
	}
	return "", false, nil
}

// recipePair pairs this computer from a recipe (PLAN F26): the recipe token starts a session of the
// recipe's creator limited to this machine, then the normal `pb setup` flow adds the machine, which
// the server makes the recipe's. Nothing prompts. A machine already paired and signed in is left as it
// is, so running the same install again does nothing.
func recipePair(c *command.Context, tokenText string, setupArgs []string) error {
	token, err := recipe.ParseToken(tokenText)
	if err != nil {
		return localArgumentError(err.Error())
	}
	cfg, err := config.Load(c.String("config"))
	if err != nil {
		return err
	}
	issuer := cfg.ServerURL
	if v := strings.TrimSpace(c.String("server")); v != "" {
		issuer = v
	}
	if issuer, err = config.NormalizeServerURL(issuer); err != nil {
		return invocationError(err)
	}
	cfg.ServerURL = issuer
	store, err := loginProfileStore(c.Context, c.ErrWriter, cfg, issuer)
	if err != nil {
		return err
	}
	// A machine identity that cannot be read is not "paired": the preflight below then names the missing
	// administrator rights, which is why it is unreadable for a standard Windows user (Windows test machine, rcpwn).
	deps := authDependenciesOf(c.Context)
	machineID, identityErr := deps.localMachineID(cfg)
	if _, loadErr := store.Load(issuer); identityErr == nil && machineID != "" && loadErr == nil {
		// A machine removed since (recipe revoked, lifetime, offline) is not "paired": say how to start over.
		// The session source refreshes an expired access token, so only a rejected session counts.
		if source, err := auth.NewSource(cfg); err == nil {
			if credential, err := source.Credential(); err == nil {
				client := api.New(issuer, credential, deps.httpClient())
				client.SetCredentialSource(source)
				if _, err := client.Me(c.Context); errors.Is(err, api.ErrUnauthenticated) {
					return usageError{err: err, publicMessage: recipeMachineRemovedMessage, refusal: true}
				}
			} else if errors.Is(err, api.ErrUnauthenticated) {
				return usageError{err: err, publicMessage: recipeMachineRemovedMessage, refusal: true}
			}
		}
		_, err = fmt.Fprintln(c.Writer, "This machine is already paired; nothing to do.")
		return err
	}
	// The install steps read PB_RECIPE to never prompt; `pb pair pbr_…` gives the token as an argument.
	if err := os.Setenv("PB_RECIPE", tokenText); err != nil {
		return err
	}
	if err := deps.recipeInstallPreflight(c.Context); err != nil {
		return usageError{err: err, publicMessage: hostruntimecmd.RecipeNeedsRootMessage, refusal: true}
	}
	if identityErr != nil {
		return identityErr
	}
	label := "Recipe on " + firstNonEmpty(loginDeviceName(), runtime.GOOS)
	started, err := recipeenroll.SignIn(c.Context, cfg, store, token, label, deps.httpClient())
	if err != nil {
		return err
	}
	if _, err = recipeenroll.SaveKey(cfg, token, nil); err != nil {
		return err
	}
	if !c.Bool("json") {
		if _, err = fmt.Fprintf(c.ErrWriter, "Pairing this machine from recipe %s.\n", started.Recipe.Name); err != nil {
			return err
		}
	}
	args := []string{"setup"}
	if path := strings.TrimSpace(c.String("config")); path != "" {
		args = append([]string{"--config", path}, args...)
	}
	if code := deps.runRecipeSetup(c, append(args, setupArgs...)); code != 0 {
		return exitCodeError{code: code}
	}
	if deps.recipeConfigNeedsService && recipeHasConfig(started.Recipe.Recipe) {
		// The daemon applies [config] unelevated; on Windows the config service needs an administrator
		// once, and pairing already runs elevated (recipeInstallPreflight).
		machineID, err := deps.localMachineID(cfg)
		if err == nil {
			err = deps.recipeConfigService(c.Context, machineID, true)
		}
		if err != nil {
			return fmt.Errorf("install the config sync service; run pb config sync apply in an administrator PowerShell: %w", err)
		}
	}
	return nil
}

func recipeHasConfig(spec json.RawMessage) bool {
	var r struct {
		Config struct {
			Repository string `json:"repository"`
		} `json:"config"`
	}
	return json.Unmarshal(spec, &r) == nil && r.Config.Repository != ""
}

const recipeMachineRemovedMessage = "This machine was removed from Paperboat (its recipe was revoked, or machine_lifetime or remove_after_offline removed it). Run `pb uninstall`, then the recipe install again."
