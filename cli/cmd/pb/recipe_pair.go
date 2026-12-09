package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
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
	started, err := recipeSessionStart(c, issuer, token, label)
	if err != nil {
		return fmt.Errorf("start pairing from the recipe: %w", friendlyCommandError(err))
	}
	t := started.TokenSet
	if t.TokenType != "Bearer" || t.AccessToken == "" || t.RefreshToken == "" || t.CLIClientSessionID == "" || t.ExpiresIn <= 0 || t.ExpiresIn > 86400 {
		return errors.New("the server returned an invalid session for the recipe")
	}
	credential := config.Credential{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, TokenType: t.TokenType, ExpiresAt: serverclock.Now().UTC().Add(time.Duration(t.ExpiresIn) * time.Second)}
	client := api.New(issuer, credential, deps.httpClient())
	me, err := client.Me(c.Context)
	if err != nil {
		return fmt.Errorf("check the recipe's account: %w", friendlyCommandError(err))
	}
	previous := ""
	var undo recipePairingUndo
	if old, e := store.Load(issuer); e == nil {
		previous = old.CLIClientSessionID
		if credential, e := store.CredentialFor(issuer); e == nil {
			undo.profile, undo.credential, undo.hadProfile = old, credential, true
		}
	} else if !errors.Is(e, config.ErrNoCredentials) {
		return e
	}
	// The recipe key this attempt may replace: put back if setup is refused. One that cannot be read stops here,
	// before anything changes, so the undo never deletes a file it could not read.
	if undo.keyPath, err = filepath.Abs(recipekey.Path(cfg.Path())); err != nil {
		return err
	}
	if undo.key, err = os.ReadFile(undo.keyPath); err == nil {
		undo.hadKey = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read the recipe key: %w", err)
	}
	if _, err = auth.CompleteLogin(c.Context, auth.LoginCompletion{Store: store, Client: client, Issuer: issuer, Credential: credential, SessionID: t.CLIClientSessionID, ExpectedAccountID: me.ID, PreviousSessionID: &previous, AllowAccountChange: true, ServerAuthorized: true}); err != nil {
		return fmt.Errorf("save the recipe session; run the same pb pair again: %w", err)
	}
	if err = cfg.Save(); err != nil {
		return fmt.Errorf("save the configuration; run the same pb pair again: %w", err)
	}
	// The recipe key opens the vaults the recipe reads.
	if err = saveRecipeKey(cfg, token); err != nil {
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
	outcome := &recipeSetupOutcome{}
	setupContext := *c
	setupContext.Context = context.WithValue(c.Context, recipeSetupOutcomeKey{}, outcome)
	if code := deps.runRecipeSetup(&setupContext, append(args, setupArgs...)); code != 0 {
		if outcome.refused {
			// Refused before anything changed on the server: put the previous sign-in and recipe key back and end
			// the recipe session, so the next run is not "already paired" and gets the same refusal.
			if err := undo.restore(c.Context, store, issuer, t.CLIClientSessionID, me.ID, credential, deps.httpClient()); err != nil {
				_, _ = fmt.Fprintf(c.ErrWriter, "pb: could not undo the recipe sign-in: %v\n", err)
			}
		}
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

// recipeSetupOutcome is how the setup pb pair runs reports back that the server refused it.
type recipeSetupOutcome struct{ refused bool }

type recipeSetupOutcomeKey struct{}

// recipeSetupRefused reports whether err is a final refusal of POST /v1/machines/setup (a 4xx other than
// timeout and rate limit: the server committed nothing) in a setup pb pair runs, and tells pb pair so.
func recipeSetupRefused(ctx context.Context, err error) bool {
	outcome, ok := ctx.Value(recipeSetupOutcomeKey{}).(*recipeSetupOutcome)
	var apiErr *api.APIError
	if !ok || !errors.As(err, &apiErr) || apiErr.Status < 400 || apiErr.Status > 499 || apiErr.Status == http.StatusRequestTimeout || apiErr.Status == http.StatusTooManyRequests {
		return false
	}
	outcome.refused = true
	return true
}

// recipePairingUndo is the sign-in and recipe key pb pair replaced, to put back when setup is refused.
type recipePairingUndo struct {
	profile    config.Profile
	credential config.Credential
	hadProfile bool
	keyPath    string
	key        []byte
	hadKey     bool
}

// restore puts back the previous sign-in (or removes the recipe one) and recipe key, and revokes the refused
// recipe session: queued first, then revoked now when the server answers. A sign-in that changed since this
// pb pair (another sign-in) is left alone, key included. Known gap: with no previous sign-in, removing the
// recipe sign-in also removes this account's peer root.
func (u recipePairingUndo) restore(ctx context.Context, store config.ProfileStore, issuer, recipeSession, accountID string, recipeCredential config.Credential, hc *http.Client) error {
	if active, err := store.Load(issuer); err != nil || active.CLIClientSessionID != recipeSession {
		return errors.New("the sign-in changed since this pb pair started; left it as it is")
	}
	var err error
	if u.hadProfile {
		// Switch fails if the sign-in changed meanwhile and queues the recipe session for revocation; the
		// restored session must not be revoked.
		if err = store.Switch(recipeSession, u.profile, u.credential); err != nil {
			return err
		}
		err = store.DiscardRevocation(issuer, u.profile.CLIClientSessionID)
	} else {
		if err = store.QueueRevocation(issuer, recipeSession, recipeCredential.RefreshToken, accountID); err != nil {
			return err
		}
		err = store.Delete(issuer)
	}
	if api.RevokeToken(ctx, issuer, recipeCredential.RefreshToken, hc) == nil {
		if records, e := store.PendingRevocations(issuer); e == nil {
			for _, record := range records {
				if record.CLIClientSessionID == recipeSession {
					if record, e = store.MarkRevocationSucceeded(record); e == nil {
						e = store.CompleteRevocation(record)
					}
					err = errors.Join(err, e)
				}
			}
		}
	}
	if u.hadKey {
		err = errors.Join(err, atomicfile.Write(u.keyPath, u.key, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1}))
	} else if e := os.Remove(u.keyPath); e != nil && !errors.Is(e, os.ErrNotExist) {
		err = errors.Join(err, e)
	}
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
