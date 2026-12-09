// Package recipeenroll completes a recipe pairing in the host child (PLAN F26): paperboatd, as root, started the
// recipe session from the token (a session of the recipe's creator limited to pairing this machine) and hands it over
// with root's recipe key on the work socket (POST /v1/local/recipe/enroll). This login-user process makes the
// session this computer's sign-in and saves the key as is; the machine itself is then added by the normal setup.
package recipeenroll

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// CompleteSignIn saves the recipe session t as the sign-in for cfg.ServerURL in store and saves cfg. Errors name the
// step and say to pair again.
func CompleteSignIn(ctx context.Context, cfg *config.Config, store config.ProfileStore, t clientapi.TokenSet, httpClient *http.Client) error {
	issuer := cfg.ServerURL
	if t.TokenType != "Bearer" || t.AccessToken == "" || t.RefreshToken == "" || t.CLIClientSessionID == "" || t.ExpiresIn <= 0 || t.ExpiresIn > 86400 {
		return errors.New("the recipe session is invalid; run the same sudo pb pair again")
	}
	credential := config.Credential{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, TokenType: t.TokenType, ExpiresAt: serverclock.Now().UTC().Add(time.Duration(t.ExpiresIn) * time.Second)}
	client := api.New(issuer, credential, httpClient)
	me, err := client.Me(ctx)
	if err != nil {
		return fmt.Errorf("check the recipe's account: %w", err)
	}
	previous := ""
	if old, e := store.Load(issuer); e == nil {
		previous = old.CLIClientSessionID
	} else if !errors.Is(e, config.ErrNoCredentials) {
		return e
	}
	if _, err = auth.CompleteLogin(ctx, auth.LoginCompletion{Store: store, Client: client, Issuer: issuer, Credential: credential, SessionID: t.CLIClientSessionID, ExpectedAccountID: me.ID, PreviousSessionID: &previous, AllowAccountChange: true, ServerAuthorized: true}); err != nil {
		return fmt.Errorf("save the recipe session; run the same sudo pb pair again: %w", err)
	}
	if err = cfg.Save(); err != nil {
		return fmt.Errorf("save the configuration; run the same sudo pb pair again: %w", err)
	}
	return nil
}

// signOutLimit bounds revoking a failed pairing's session at the server.
const signOutLimit = 10 * time.Second

// SignOut undoes CompleteSignIn after the pairing failed: it removes the recipe session from store, revokes it at the
// server and saves cfg (the caller restored what the sign-in changed in it).
func SignOut(ctx context.Context, cfg *config.Config, store config.ProfileStore, httpClient *http.Client) error {
	credential, err := store.Remove(cfg.ServerURL)
	switch {
	case errors.Is(err, config.ErrNoCredentials):
		err = nil
	case err != nil:
		err = fmt.Errorf("remove the recipe sign-in: %w", err)
	case credential.RefreshToken != "":
		// The pairing's own deadline may have run out; the revocation gets its own bound.
		revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), signOutLimit)
		defer cancel()
		if err = api.RevokeToken(revokeCtx, cfg.ServerURL, credential.RefreshToken, httpClient); err != nil {
			err = fmt.Errorf("revoke the recipe session: %w", err)
		}
	}
	if saveErr := cfg.Save(); saveErr != nil {
		err = errors.Join(err, fmt.Errorf("save the configuration: %w", saveErr))
	}
	return err
}

// SaveKey writes root's recipe key file next to cfg as is (it opens the vaults the recipe reads; a rotate seals to a
// key both copies hold) and returns the machine key's public half.
func SaveKey(cfg *config.Config, key recipekey.File) ([]byte, error) {
	public, err := key.MachinePublic()
	if err != nil {
		return nil, fmt.Errorf("read the recipe machine key: %w", err)
	}
	return public, recipekey.Save(cfg.Path(), key)
}
