// Package recipeenroll signs this computer in with a recipe token (PLAN F26): the token starts a session of the
// recipe's creator limited to this machine, which becomes this computer's sign-in, and the recipe key is saved. The
// machine itself is then added by the normal setup. `pb pair pbr_…` and the host child's work-socket
// POST /v1/local/recipe/enroll both use it.
package recipeenroll

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// SignIn starts the recipe session for this computer (label names it), saves it as the sign-in for cfg.ServerURL in
// store and saves cfg. Errors name the step and say to run the same pairing again.
func SignIn(ctx context.Context, cfg *config.Config, store config.ProfileStore, token recipe.Token, label string, httpClient *http.Client) (clientapi.RecipeSession, error) {
	issuer := cfg.ServerURL
	started, err := api.StartRecipeSession(ctx, issuer, token, label, DeviceType(), runtime.GOOS, httpClient)
	if err != nil {
		return started, fmt.Errorf("start pairing from the recipe: %w", err)
	}
	t := started.TokenSet
	if t.TokenType != "Bearer" || t.AccessToken == "" || t.RefreshToken == "" || t.CLIClientSessionID == "" || t.ExpiresIn <= 0 || t.ExpiresIn > 86400 {
		return started, errors.New("the server returned an invalid session for the recipe")
	}
	credential := config.Credential{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, TokenType: t.TokenType, ExpiresAt: serverclock.Now().UTC().Add(time.Duration(t.ExpiresIn) * time.Second)}
	client := api.New(issuer, credential, httpClient)
	me, err := client.Me(ctx)
	if err != nil {
		return started, fmt.Errorf("check the recipe's account: %w", err)
	}
	previous := ""
	if old, e := store.Load(issuer); e == nil {
		previous = old.CLIClientSessionID
	} else if !errors.Is(e, config.ErrNoCredentials) {
		return started, e
	}
	if _, err = auth.CompleteLogin(ctx, auth.LoginCompletion{Store: store, Client: client, Issuer: issuer, Credential: credential, SessionID: t.CLIClientSessionID, ExpectedAccountID: me.ID, PreviousSessionID: &previous, AllowAccountChange: true, ServerAuthorized: true}); err != nil {
		return started, fmt.Errorf("save the recipe session; run the same pb pair again: %w", err)
	}
	if err = cfg.Save(); err != nil {
		return started, fmt.Errorf("save the configuration; run the same pb pair again: %w", err)
	}
	return started, nil
}

// SaveKey writes the recipe key file next to cfg, which opens the vaults the recipe reads, and returns the machine
// key's public half. machineKey nil makes a fresh machine key (pb pair); paperboatd's bind gives the one root keeps,
// stored as is, so a rotate seals to a key both copies hold.
func SaveKey(cfg *config.Config, token recipe.Token, machineKey []byte) ([]byte, error) {
	key, err := recipekey.New(token)
	if err != nil {
		return nil, err
	}
	if machineKey != nil {
		key.Machine = machineKey
	}
	public, err := key.MachinePublic()
	if err != nil {
		return nil, fmt.Errorf("read the recipe machine key: %w", err)
	}
	return public, recipekey.Save(cfg.Path(), key)
}

// DeviceType is the kind of computer the recipe session names: container, server or desktop.
func DeviceType() string {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return "container"
	}
	if runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return "server"
	}
	return "desktop"
}
