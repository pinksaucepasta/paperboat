package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// apiTokenLogin signs this computer in with an API token instead of browser approval (PLAN
// F18-06): the server turns the token into a CLI session of its creator that carries the token,
// so pb works as usual within the token's scope. The token comes from --api-token (- reads stdin) or
// PAPERBOAT_API_TOKEN and is never saved; the session ends when the token is revoked or expires.
func apiTokenLogin(c *command.Context, token string) error {
	if token == "-" { // like docker login --password-stdin: keeps the token out of argv
		data, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
		if err != nil {
			return fmt.Errorf("read the API token from stdin: %w", err)
		}
		token = strings.TrimSpace(string(data))
	}
	if !strings.HasPrefix(token, "pbat_") || strings.ContainsAny(token, " \t\r\n") || len(token) > 256 {
		return localArgumentError("the API token must be one token (pbat_…), as printed by pb api-token create")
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
	// A headless machine (SSH or CI, no unlocked Keychain) keeps the session in owner-only files, as a
	// browser sign-in and a recipe pairing do (a test Mac over SSH: Keychain exit 36).
	store, err := loginProfileStore(c.Context, c.ErrWriter, cfg, issuer)
	if err != nil {
		return err
	}
	// The browser-login lock serializes every sign-in on this profile, so two logins never interleave their writes.
	return loginInProgressFailure(store.WithBrowserLogin(issuer, func(*config.BrowserLoginState, func() error) error {
		return apiTokenSignIn(c, cfg, store, issuer, token)
	}))
}

func apiTokenSignIn(c *command.Context, cfg *config.Config, store config.ProfileStore, issuer, token string) error {
	label := "API token on " + firstNonEmpty(loginDeviceName(), runtime.GOOS)
	// On a paired machine the session becomes that machine's login, as a browser login there (F18-06).
	deps := authDependenciesOf(c.Context)
	machineID, err := deps.localMachineID(cfg)
	if err != nil {
		return err
	}
	t, err := api.StartAPITokenSession(c.Context, issuer, token, label, apiTokenDeviceType(), runtime.GOOS, machineID, deps.httpClient())
	if err != nil {
		return fmt.Errorf("sign in with the API token: %w", friendlyCommandError(err))
	}
	if t.TokenType != "Bearer" || t.AccessToken == "" || t.RefreshToken == "" || t.CLIClientSessionID == "" || t.ExpiresIn <= 0 || t.ExpiresIn > 86400 {
		return errors.New("the server returned an invalid session for the API token")
	}
	credential := config.Credential{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, TokenType: t.TokenType, ExpiresAt: serverclock.Now().UTC().Add(time.Duration(t.ExpiresIn) * time.Second)}
	client := api.New(issuer, credential, deps.httpClient())
	me, err := client.Me(c.Context)
	if err != nil {
		return fmt.Errorf("check the API token's account: %w", friendlyCommandError(err))
	}
	if me.ID == "" || me.Status != "active" {
		return errors.New("the API token's account is not active")
	}
	previous, previousAccount := "", ""
	if old, e := store.Load(issuer); e == nil {
		previous, previousAccount = old.CLIClientSessionID, old.Account.ID
	} else if !errors.Is(e, config.ErrNoCredentials) {
		return e
	}
	if _, err = auth.CompleteLogin(c.Context, auth.LoginCompletion{Store: store, Client: client, Issuer: issuer, Credential: credential, SessionID: t.CLIClientSessionID, ExpectedAccountID: me.ID, PreviousSessionID: &previous, AllowAccountChange: true, ServerAuthorized: true}); err != nil {
		return fmt.Errorf("activate the API token session; retry `pb login --api-token`: %w", err)
	}
	if err = cfg.Save(); err != nil {
		return fmt.Errorf("signed in; retry `pb login --api-token` to finish configuration: %w", err)
	}
	if err = refreshSignedInDaemon(c.Context, cfg, previous != "" && signInChanged(previousAccount, previous, me.ID, t.CLIClientSessionID)); err != nil {
		return browserLoginFailure{message: "Signed in with the API token, but the installed daemon could not refresh. Run the same pb login again, or pb doctor to check recovery.", cause: err}
	}
	if c.Bool("json") {
		return writeCLIJSON(c.Writer, map[string]any{"signed_in": true, "with_api_token": true, "account": config.Account{ID: me.ID, Email: me.Email, DisplayName: me.DisplayName}})
	}
	_, err = fmt.Fprintf(c.Writer, "Signed in as %s with an API token. This computer can do only what the token allows.\n", firstNonEmpty(me.Email, me.DisplayName, me.ID))
	return err
}

func apiTokenDeviceType() string {
	if runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return "server"
	}
	return "desktop"
}
