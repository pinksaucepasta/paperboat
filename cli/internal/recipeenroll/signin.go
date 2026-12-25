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

// SignIn is the recipe sign-in CompleteSignIn saved and the sign-in it replaced, so that a pairing the server refused
// can put the previous one back (Undo).
type SignIn struct {
	store      config.ProfileStore
	issuer     string
	session    string
	accountID  string
	credential config.Credential
	// previous is the replaced sign-in; hadPrevious is false when there was none or its credential was unreadable.
	previous           config.Profile
	previousCredential config.Credential
	hadPrevious        bool
}

// CompleteSignIn saves the recipe session t as the sign-in for cfg.ServerURL in store and saves cfg. Errors name the
// step and say to pair again. When only saving cfg failed, the sign-in is already switched: the SignIn comes back with
// the error so the caller can Undo it.
func CompleteSignIn(ctx context.Context, cfg *config.Config, store config.ProfileStore, t clientapi.TokenSet, httpClient *http.Client) (*SignIn, error) {
	issuer := cfg.ServerURL
	if t.TokenType != "Bearer" || t.AccessToken == "" || t.RefreshToken == "" || t.CLIClientSessionID == "" || t.ExpiresIn <= 0 || t.ExpiresIn > 86400 {
		return nil, errors.New("the recipe session is invalid; run the same pb pair again")
	}
	credential := config.Credential{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, TokenType: t.TokenType, ExpiresAt: serverclock.Now().UTC().Add(time.Duration(t.ExpiresIn) * time.Second)}
	client := api.New(issuer, credential, httpClient)
	me, err := client.Me(ctx)
	if err != nil {
		return nil, fmt.Errorf("check the recipe's account: %w", err)
	}
	signIn := &SignIn{store: store, issuer: issuer, session: t.CLIClientSessionID, accountID: me.ID, credential: credential}
	previous := ""
	if old, e := store.Load(issuer); e == nil {
		previous = old.CLIClientSessionID
		if oldCredential, e := store.CredentialFor(issuer); e == nil {
			signIn.previous, signIn.previousCredential, signIn.hadPrevious = old, oldCredential, true
		}
	} else if !errors.Is(e, config.ErrNoCredentials) {
		return nil, e
	}
	if _, err = auth.CompleteLogin(ctx, auth.LoginCompletion{Store: store, Client: client, Issuer: issuer, Credential: credential, SessionID: t.CLIClientSessionID, ExpectedAccountID: me.ID, PreviousSessionID: &previous, AllowAccountChange: true, ServerAuthorized: true, Me: &me}); err != nil {
		return nil, fmt.Errorf("save the recipe session; run the same pb pair again: %w", err)
	}
	cfg.SetServer(issuer)
	if err = cfg.Save(); err != nil {
		return signIn, fmt.Errorf("save the configuration; run the same pb pair again: %w", err)
	}
	return signIn, nil
}

// revokeLimit bounds revoking a refused pairing's session at the server.
const revokeLimit = 10 * time.Second

// Undo puts back the sign-in CompleteSignIn replaced (or removes the recipe one) after the server refused the pairing,
// and revokes the recipe session: queued first, then revoked now when the server answers, so a revocation the server
// misses is retried by the queue. A sign-in that changed since is left alone. Known gap: with no previous sign-in,
// removing the recipe one also removes this account's peer root.
func (s *SignIn) Undo(ctx context.Context, httpClient *http.Client) error {
	if active, err := s.store.Load(s.issuer); err != nil || active.CLIClientSessionID != s.session {
		return errors.New("the sign-in changed since this pairing started; left it as it is")
	}
	var err error
	if s.hadPrevious {
		// Switch queues the recipe session for revocation; the restored session must not be revoked.
		if err = s.store.Switch(s.session, s.previous, s.previousCredential); err != nil {
			return fmt.Errorf("put the previous sign-in back: %w", err)
		}
		err = s.store.DiscardRevocation(s.issuer, s.previous.CLIClientSessionID)
	} else {
		if err = s.store.QueueRevocation(s.issuer, s.session, s.credential.RefreshToken, s.accountID); err != nil {
			return fmt.Errorf("queue the recipe session's revocation: %w", err)
		}
		if err = s.store.Delete(s.issuer); err != nil {
			err = fmt.Errorf("remove the recipe sign-in: %w", err)
		}
	}
	// The pairing's own deadline may have run out; the revocation gets its own bound.
	revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeLimit)
	defer cancel()
	if api.RevokeToken(revokeCtx, s.issuer, s.credential.RefreshToken, httpClient) != nil {
		return err // stays queued
	}
	records, pendingErr := s.store.PendingRevocations(s.issuer)
	err = errors.Join(err, pendingErr)
	for _, record := range records {
		if record.CLIClientSessionID != s.session {
			continue
		}
		done, markErr := s.store.MarkRevocationSucceeded(record)
		if markErr == nil {
			markErr = s.store.CompleteRevocation(done)
		}
		err = errors.Join(err, markErr)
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
