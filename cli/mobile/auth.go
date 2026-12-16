//go:build linux

package mobile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/preview"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// deviceType is the server's device-code type for this app (server/internal/auth/device.go Authorize).
const deviceType = "app"

// session is the signed-in state: the profile, its refreshing credential source and the one peer client.
type session struct {
	profile  config.Profile
	source   *auth.Source
	tunnel   *tunnel.PeerTerminalTunnel
	private  *preview.NativePrivateTCPAccess
	issuer   string
	receiver *receiver // collects files sent to this device (inbox_receive.go)

	scopeMu   sync.Mutex
	workspace workspace // the selected workspace (workspace.go); zero is Personal
	scope     uint64    // the inventory generation of the selection (Core.scopes)
}

func (s *session) account() map[string]any {
	return map[string]any{"id": s.profile.Account.ID, "email": s.profile.Account.Email, "displayName": s.profile.Account.DisplayName}
}

func (s *session) close() {
	s.receiver.stop() // before the tunnel, and before sign-out removes the Inbox
	if s.tunnel != nil {
		_ = s.tunnel.Close()
	}
}

// client returns an API client with a fresh (refreshed when due) credential, bound to the selected workspace: every
// workspace resource request carries ?workspace=, as the console's and pb's do.
func (c *Core) client(s *session) (*api.Client, error) {
	client, _, err := c.scopedClient(s)
	return client, err
}

// scopedClient is client and the inventory generation of the workspace it is bound to.
func (c *Core) scopedClient(s *session) (*api.Client, uint64, error) {
	client, err := c.unscopedClient(s)
	if err != nil {
		return nil, 0, err
	}
	w, scope := s.selected()
	if err := client.SetWorkspace(w.ID); err != nil {
		return nil, 0, failure("internal", "Paperboat could not use the selected workspace. Choose it again.", err)
	}
	return client, scope, nil
}

// unscopedClient is for account-wide discovery (the workspace list), so a workspace left since cannot hide the others.
func (c *Core) unscopedClient(s *session) (*api.Client, error) {
	credential, err := s.source.Credential()
	if err != nil {
		if errors.Is(err, config.ErrSecretNotFound) {
			return nil, failure("signed_out", "This device is signed out. Sign in again.", err)
		}
		if errors.Is(err, errSecretUnreadable) {
			return nil, failure("busy", "This device's secure storage is not ready. Unlock the device and try again.", err)
		}
		return nil, failure("network", "Paperboat could not renew this device's sign-in. Check the connection and try again.", err)
	}
	return api.New(c.issuer, credential, c.http), nil
}

// currentSession loads the saved sign-in once and starts the peer client for it.
func (c *Core) currentSession() (*session, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session != nil {
		return c.session, nil
	}
	if c.signingOut {
		return nil, failure("signed_out", "This device is signing out.", nil)
	}
	profile, err := c.store.Load(c.issuer)
	if err != nil || profile.CLIClientSessionID == "" {
		return nil, failure("signed_out", "Sign in to use Paperboat.", err)
	}
	s, err := c.openSession(profile)
	if err != nil {
		return nil, err
	}
	c.session = s
	return s, nil
}

func (c *Core) openSession(profile config.Profile) (*session, error) {
	source := (&auth.Source{Store: c.store, Issuer: c.issuer}).WithContext(c.lifetime)
	peer, err := tunnel.NewPeerTerminalTunnel(tunnel.PeerTerminalConfig{Issuer: c.issuer, Store: c.store, Auth: source, TLS: c.tls.Clone(), HTTPClient: c.http})
	if err != nil {
		return nil, failure("internal", "Paperboat could not start its network on this device. Restart the app.", err)
	}
	s := &session{profile: profile, source: source, tunnel: peer, issuer: c.issuer, workspace: c.savedWorkspace(profile.Account.ID), scope: c.scopes.Add(1)}
	s.private, err = preview.NewNativePrivateTCPAccess(preview.NativePrivateTCPAccessConfig{Grants: grantIssuer{c, s}, DialSession: peer.DialPrivateSession})
	if err != nil {
		_ = peer.Close()
		return nil, failure("internal", "Paperboat could not start private access on this device. Restart the app.", err)
	}
	s.receiver = c.startReceiving(s)
	if s.workspace.ID != personalWorkspace.ID {
		go c.checkSavedWorkspace(s)
	}
	// Register with the peer network in the background, as the daemon does (daemoncmd/main.go:317-323); the first
	// terminal or connection builds it on demand anyway.
	go func() {
		for delay := time.Second; c.lifetime.Err() == nil; delay = min(2*delay, 5*time.Minute) {
			ctx, cancel := context.WithTimeout(c.lifetime, time.Minute)
			err := peer.RegisterNetwork(ctx)
			cancel()
			if err == nil {
				return
			}
			select {
			case <-c.lifetime.Done():
				return
			case <-time.After(delay):
			}
		}
	}()
	return s, nil
}

type grantIssuer struct {
	core    *Core
	session *session
}

func (g grantIssuer) IssueNativePrivateGrant(ctx context.Context, request api.NativePrivateGrantRequest) (api.NativePrivateGrant, error) {
	client, err := g.core.client(g.session)
	if err != nil {
		return api.NativePrivateGrant{}, err
	}
	return client.IssueNativePrivateGrant(ctx, request)
}

// pendingSignIn is one device-code approval in flight.
type pendingSignIn struct {
	authorization api.DeviceAuthorization
	expires       time.Time
	cancel        context.CancelFunc
	ctx           context.Context
	once          sync.Once
}

func (c *Core) signInStart(arguments) (any, error) {
	// One account per device at a time: switching goes through sign-out, which stops everything and wipes the Inbox,
	// so nothing of the first account runs under, or is shown to, the second.
	if profile, err := c.store.Load(c.issuer); err == nil && profile.CLIClientSessionID != "" {
		return nil, failure("invalid_request", "This device is already signed in. Sign out first to use another account.", nil)
	}
	ctx, cancel := context.WithTimeout(c.lifetime, 30*time.Second)
	defer cancel()
	authorization, err := api.DeviceAuthorize(ctx, c.issuer, c.deviceName, deviceType, "android", api.DeviceJoin{}, c.http)
	if err != nil {
		return nil, failure("network", "Paperboat could not start sign-in. Check the connection and try again.", err)
	}
	if err := authorization.Validate(); err != nil || authorization.DeviceCode == "" {
		return nil, failure("server", "Paperboat sent a sign-in link this app will not open. Try again; if it repeats, update the app.", err)
	}
	waitCtx, waitCancel := context.WithCancel(c.lifetime)
	pending := &pendingSignIn{authorization: authorization, expires: serverclock.Now().Add(time.Duration(authorization.ExpiresIn) * time.Second), ctx: waitCtx, cancel: waitCancel}
	c.mu.Lock()
	previous := c.signIn
	c.signIn = pending
	c.mu.Unlock()
	if previous != nil {
		previous.cancel()
	}
	return map[string]any{
		"userCode": authorization.UserCode, "verificationUri": authorization.VerificationURI,
		"verificationUriComplete": authorization.VerificationURIComplete, "expiresIn": authorization.ExpiresIn,
	}, nil
}

func (c *Core) signInCancel(arguments) (any, error) {
	c.mu.Lock()
	pending := c.signIn
	c.signIn = nil
	c.mu.Unlock()
	if pending != nil {
		pending.cancel()
		ctx, cancel := context.WithTimeout(c.lifetime, 5*time.Second)
		defer cancel()
		_ = api.CancelDeviceLogin(ctx, c.issuer, pending.authorization.DeviceCode, c.http)
	}
	return nil, nil
}

// signInWait polls until the approval in the browser, as `pb login` does (cli/cmd/pb/auth_browser_login.go:215-286),
// then activates the session (auth.CompleteLogin also enrolls this device's peer identity).
func (c *Core) signInWait(arguments) (any, error) {
	c.mu.Lock()
	pending := c.signIn
	c.mu.Unlock()
	if pending == nil {
		return nil, failure("cancelled", "Sign-in was cancelled. Start again.", nil)
	}
	interval := time.Duration(max(pending.authorization.Interval, 1)) * time.Second
	for {
		if pending.ctx.Err() != nil {
			return nil, failure("cancelled", "Sign-in was cancelled. Start again.", nil)
		}
		if !serverclock.Now().Before(pending.expires) {
			return nil, failure("expired", "The sign-in code expired before it was approved. Start again for a new code.", nil)
		}
		tokens, err := api.PollDeviceLogin(pending.ctx, c.issuer, pending.authorization.DeviceCode, c.http)
		if err == nil {
			return c.finishSignIn(pending, tokens.AccessToken, tokens.RefreshToken, tokens.TokenType, tokens.CLIClientSessionID, tokens.ExpiresIn)
		}
		var refused *api.APIError
		switch {
		case errors.As(err, &refused) && refused.Code == "authorization_pending":
		case errors.As(err, &refused) && refused.Code == "slow_down":
			interval = min(60*time.Second, interval+5*time.Second)
		case errors.As(err, &refused) && refused.Code == "access_denied":
			return nil, failure("access_denied", "Sign-in was denied in the browser. Start again if that was a mistake.", err)
		case errors.As(err, &refused) && (refused.Code == "expired_token" || refused.Code == "invalid_grant"):
			return nil, failure("expired", "The sign-in code expired before it was approved. Start again for a new code.", err)
		case pending.ctx.Err() != nil:
			return nil, failure("cancelled", "Sign-in was cancelled. Start again.", nil)
		default:
			// A dropped connection while waiting is retried: the approval stays valid until it expires.
		}
		select {
		case <-pending.ctx.Done():
		case <-time.After(interval):
		}
	}
}

func (c *Core) finishSignIn(pending *pendingSignIn, access, refresh, tokenType, sessionID string, expiresIn int) (any, error) {
	pending.once.Do(pending.cancel)
	if tokenType != "Bearer" || access == "" || refresh == "" || sessionID == "" || expiresIn <= 0 || expiresIn > 86400 {
		return nil, failure("network", "Paperboat sent an invalid sign-in. Start again.", nil)
	}
	credential := config.Credential{AccessToken: access, RefreshToken: refresh, TokenType: tokenType, ExpiresAt: serverclock.Now().UTC().Add(time.Duration(expiresIn) * time.Second)}
	ctx, cancel := context.WithTimeout(c.lifetime, 2*time.Minute)
	defer cancel()
	profile, err := auth.CompleteLogin(ctx, auth.LoginCompletion{Store: c.store, Client: api.New(c.issuer, credential, c.http), Issuer: c.issuer, Credential: credential, SessionID: sessionID, AllowAccountChange: true})
	if err != nil {
		return nil, failure("network", "This device was approved but could not finish signing in. Try again.", err)
	}
	s, err := c.openSession(profile)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	old := c.session // only a session this same sign-in already loaded (signInStart refuses a signed-in device)
	c.session, c.signIn = s, nil
	c.mu.Unlock()
	if old != nil {
		old.close()
	}
	return map[string]any{"account": s.account()}, nil
}

// signOut revokes this device's session on the server, then removes its credentials, peer keys, received files and the
// pinned local domain. The local CA stays: it is per domain, not per account, and may still be installed in Android.
func (c *Core) signOut(arguments) (any, error) {
	c.mu.Lock()
	s := c.session
	c.session, c.signingOut = nil, true
	// Drawn with the decision that ends the session, as a switch draws its own (workspace.go): a switch either drew
	// earlier (this generation is newer and wins) or now finds the session gone and draws nothing.
	scope := c.scopes.Add(1)
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.signingOut = false
		c.mu.Unlock()
	}()
	// As a workspace switch: the account's machines, names, addresses, routes and the pinned domain stop answering at
	// once (before the VPN's flows end), and a refresh still in flight for it is dropped, so nothing of this account
	// resolves after sign-out.
	c.inventory.clear(scope, false)
	c.StopVPN()
	c.closeAllTerminals("")
	c.cancelAllTransfers("")
	var revokeErr error
	if s != nil {
		s.close()
		s.receiver.stop() // a second budget: the receiver writes into Inbox/, which is wiped below
		if credential, err := c.store.CredentialFor(c.issuer); err == nil && credential.RefreshToken != "" {
			ctx, cancel := context.WithTimeout(c.lifetime, 15*time.Second)
			revokeErr = api.RevokeToken(ctx, c.issuer, credential.RefreshToken, c.http)
			cancel()
		}
	}
	c.mu.Lock()
	c.receiveFailure = "" // after the receiver stopped: it named this account's machines
	c.mu.Unlock()
	_, removeErr := c.store.Remove(c.issuer)
	if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) && !errors.Is(removeErr, config.ErrSecretNotFound) && !errors.Is(removeErr, config.ErrNoCredentials) {
		return nil, failure("internal", "This device could not remove its sign-in. Clear the app's storage in Android settings.", removeErr)
	}
	// Peer identity keys and network state sit beside the profile; a new sign-in makes fresh ones.
	_ = os.RemoveAll(filepath.Join(c.dataDir, "profiles"))
	_ = os.MkdirAll(filepath.Join(c.dataDir, "profiles"), 0o700)
	_ = os.RemoveAll(c.inboxDir()) // the next account must not see this one's files
	// c.session went above: no save or pin of this session lands after these removals.
	c.filesMu.Lock()
	_ = os.Remove(c.domainFile())
	_ = os.Remove(c.workspaceFile())
	c.filesMu.Unlock()
	_ = os.Remove(filepath.Join(c.dataDir, serverFile)) // back to the build's server; Kotlin reopens the core
	if revokeErr != nil {
		where := "the console"
		if c.customServer {
			where = "your server's console"
		}
		return nil, failure("network", "This device is signed out, but its server was unreachable. Sign it out in "+where+" under Account.", revokeErr)
	}
	return nil, nil
}
