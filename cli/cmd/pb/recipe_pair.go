package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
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
	// No deadline here: the admin call waits for recipe-bind's own bound, longer than the host child's enroll.
	if _, err := adminDo(c.Context, adminapi.Request{Op: adminapi.OpRecipeBind, Args: args}); err != nil {
		return err
	}
	if c.Bool("json") {
		return writeCLIJSON(c.Writer, map[string]any{"paired": true, "recipe": true})
	}
	_, err = fmt.Fprintln(c.Writer, "This machine is paired from the recipe.")
	return err
}
