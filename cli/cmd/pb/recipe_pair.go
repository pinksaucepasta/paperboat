package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recipeenv"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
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

// startContainerSupervisor starts paperboatd the container way (`pb daemon --foreground`, detached); a test seam.
var startContainerSupervisor = func(ctx context.Context, configPath string) error {
	return daemoncmd.StartContainerSupervisor(ctx, configPath)
}

// recipePair hands the recipe token to paperboatd (OpRecipeBind, administrator only; ARCH-SIMPLIFY 1.6): it
// writes root/recipe-binding.json and has the host child enroll this machine with the token. The login user's pb
// re-runs itself with sudo/UAC; nothing else prompts. The CLI itself starts no session and writes no file. name is
// pb pair --name, the machine name setup gives (empty: the host name).
func recipePair(c *command.Context, tokenText, name string) error {
	if _, err := recipe.ParseToken(tokenText); err != nil {
		return localArgumentError(err.Error())
	}
	if name != "" && !recipeenv.ValidName(name) {
		return localArgumentError("--name must be one line of at most 128 bytes")
	}
	if cfg, err := config.Load(c.String("config")); err == nil && cfg.ServerURL != "" {
		if err := takeServerVersion(c.Context, c.ErrWriter, cfg.ServerURL); err != nil {
			return err
		}
	}
	args, err := json.Marshal(adminapi.RecipeBindArgs{Token: tokenText, Name: name})
	if err != nil {
		return err
	}
	// No deadline here: the admin call waits for recipe-bind's own bound, longer than the host child's enroll.
	request := adminapi.Request{Op: adminapi.OpRecipeBind, Args: args}
	response, err := adminDo(c.Context, request)
	if errors.Is(err, adminapi.ErrUnavailable) && hostruntimecmd.NoSystemd() {
		// A container without an init has no service until something starts it: the recipe pairing does, as the
		// installed service would already be running elsewhere.
		if err = startContainerSupervisor(c.Context, c.String("config")); err == nil {
			response, err = adminDo(c.Context, request)
		}
	}
	if err != nil {
		return err
	}
	var bound adminapi.RecipeBound
	if len(response.Result) > 0 {
		if err := json.Unmarshal(response.Result, &bound); err != nil {
			return fmt.Errorf("read the pairing result: %w", err)
		}
	}
	if c.Bool("json") {
		return writeCLIJSON(c.Writer, map[string]any{"paired": true, "recipe": true})
	}
	if _, err := fmt.Fprintln(c.Writer, "This machine is paired from the recipe."); err != nil || bound.OwnerAccountID == "" {
		return err
	}
	// The recipe's account, which root learnt from the session it started itself: shown so the person sees it.
	_, err = fmt.Fprintf(c.Writer, "Managed SSH on this machine trusts account %s.\n", bound.OwnerAccountID)
	return err
}
