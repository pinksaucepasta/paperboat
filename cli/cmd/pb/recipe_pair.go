package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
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

// recipePair hands the recipe token to paperboatd (OpRecipeBind, administrator only; ARCH-SIMPLIFY 1.6): it
// writes root/recipe-binding.json and has the host child enroll this machine with the token. The login user's pb
// re-runs itself with sudo/UAC; nothing else prompts. The CLI itself starts no session and writes no file.
func recipePair(c *command.Context, tokenText string, _ []string) error {
	if _, err := recipe.ParseToken(tokenText); err != nil {
		return localArgumentError(err.Error())
	}
	args, err := json.Marshal(adminapi.RecipeBindArgs{Token: tokenText})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(c.Context, 6*time.Minute)
	defer cancel()
	if _, err := adminDo(ctx, adminapi.Request{Op: adminapi.OpRecipeBind, Args: args}); err != nil {
		return err
	}
	if c.Bool("json") {
		return writeCLIJSON(c.Writer, map[string]any{"paired": true, "recipe": true})
	}
	_, err = fmt.Fprintln(c.Writer, "This machine is paired from the recipe.")
	return err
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

func recipeSessionStart(c *command.Context, issuer string, token recipe.Token, label string) (clientapi.RecipeSession, error) {
	return api.StartRecipeSession(c.Context, issuer, token, label, recipeDeviceType(), runtime.GOOS, authDependenciesOf(c.Context).httpClient())
}

func recipeDeviceType() string {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return "container"
	}
	if runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return "server"
	}
	return "desktop"
}
