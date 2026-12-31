//go:build linux

package mobile

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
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
	private  *tunnellease.NativePrivateTCPAccess
	issuer   string
	receiver *receiver      // collects files sent to this device (inbox_receive.go)
	events   *accountEvents // the account long poll (account_events.go)

	scopeMu   sync.Mutex
	workspace workspace // the selected workspace (workspace.go); zero is Personal
	scope     uint64    // the inventory generation of the selection (Core.scopes)

	confirming atomic.Bool // a refused request's renewal is checking whether the sign-in was revoked (confirmSignedOut)
}

func (s *session) account() map[string]any {
	return map[string]any{"id": s.profile.Account.ID, "email": s.profile.Account.Email, "displayName": s.profile.Account.DisplayName}
}

func (s *session) close() {
	s.events.stop()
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
func (c *Core) unscopedClient(s *session) (*api.Client, error) { return c.clientOver(s, c.http) }

// clientOver is unscopedClient over another HTTP client (the account events wait has no overall timeout).
func (c *Core) clientOver(s *session, httpClient *http.Client) (*api.Client, error) {
	credential, err := s.source.Credential()
	if err != nil {
		var signedOut *auth.SignedOutError
		switch {
		case errors.As(err, &signedOut): // Paperboat refused the renewal for good (auth.Source): the session was revoked
			go c.revoked(s)
			return nil, failure("signed_out", revokedText, err)
		case errors.Is(err, config.ErrSecretNotFound):
			return nil, failure("signed_out", "This phone is signed out. Sign in again.", err)
		case errors.Is(err, errSecretUnreadable):
			return nil, failure("busy", "This phone's secure storage is not ready. Unlock the phone and try again.", err)
		}
		if refused := versionFailure("Paperboat could not renew this phone's sign-in", err); refused != nil {
			return nil, refused
		}
		return nil, failure("network", "Paperboat could not renew this phone's sign-in. Check the connection and try again.", err)
	}
	return api.New(c.issuer, credential, httpClient), nil
}

const revokedText = "This phone was signed out of Paperboat, in the console or by an administrator. Sign in again."

// confirmSignedOut renews the sign-in after a request was refused as unauthenticated: a session revoked on the server
// keeps its unexpired access token here, so only the renewal can tell (auth.Source confirms a lasting refusal).
func (c *Core) confirmSignedOut() {
	c.mu.Lock()
	s := c.session
	c.mu.Unlock()
	if s == nil || !s.confirming.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.confirming.Store(false)
		var signedOut *auth.SignedOutError
		if _, err := s.source.Refresh(); errors.As(err, &signedOut) {
			c.revoked(s)
		}
	}()
}

// revoked ends s once Paperboat confirmed it no longer accepts this device's sign-in: everything of the account stops
// and is removed from the device as at sign-out (its secrets, keys and files; the other saved accounts stay), and the
// app is told to show sign-in with the reason (a session event; CONTRACT.md). As NetBird's session-expired banner
// (HomeFragment.java:867-940) and Tailscale's NeedsLogin state.
func (c *Core) revoked(s *session) {
	if _, err := c.endSession(s, false); errors.Is(err, errSessionGone) {
		return // signed out or switched meanwhile: nothing of s is left to end
	} // a failed removal still ended the session: the app must leave it either way
	c.emit("session", map[string]any{"signedIn": false, "message": revokedText})
}

const updateText = "This version of the Paperboat app is no longer supported. Update the app, then try again."

// versionFailure is a server's refusal of this app version, or nil. The server's own sentence tells pb's users to run
// `pb update` (api/errors.go), which means nothing in an app.
func versionFailure(step string, err error) error {
	var incompatible *api.ErrIncompatibleVersion
	var refused *api.APIError
	if errors.As(err, &incompatible) || errors.As(err, &refused) && (refused.Code == "update_required" || refused.Status == http.StatusUpgradeRequired) {
		return failure("update_required", step+". "+updateText, err)
	}
	return nil
}

// currentSession loads the saved sign-in once and starts the peer client for it.
func (c *Core) currentSession() (*session, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session != nil {
		return c.session, nil
	}
	if c.signingOut {
		return nil, failure("signed_out", "This phone is signing out.", nil)
	}
	profile, err := c.store.Load(c.issuer)
	if err != nil || profile.MachineID == "" {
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
		return nil, failure("internal", "Paperboat could not start its network on this phone. Restart the app.", err)
	}
	s := &session{profile: profile, source: source, tunnel: peer, issuer: c.issuer, workspace: c.savedWorkspace(profile.Account.ID), scope: c.scopes.Add(1)}
	s.private, err = tunnellease.NewNativePrivateTCPAccess(tunnellease.NativePrivateTCPAccessConfig{Grants: grantIssuer{c, s}, DialSession: peer.DialPrivateSession, DialPackets: peer.DialPrivatePackets})
	if err != nil {
		_ = peer.Close()
		return nil, failure("internal", "Paperboat could not start private access on this phone. Restart the app.", err)
	}
	s.receiver = c.startReceiving(s)
	s.events = c.startAccountEvents(s)
	if s.workspace.ID != personalWorkspace.ID {
		go c.checkSavedWorkspace(s)
	}
	// Register with the peer network in the background, as the daemon does (daemoncmd/main.go:317-323); the first
	// terminal or connection builds it on demand anyway.
	go c.untilDone(peer.RegisterNetwork)
	if device := c.device.Load(); device != nil {
		go c.untilDone(func(ctx context.Context) error { return c.reportDevice(ctx, s, *device) })
	}
	return s, nil
}

// untilDone runs call until it succeeds or the core closes, a minute at most each time.
func (c *Core) untilDone(call func(context.Context) error) {
	for delay := time.Second; c.lifetime.Err() == nil; delay = min(2*delay, 5*time.Minute) {
		ctx, cancel := context.WithTimeout(c.lifetime, time.Minute)
		err := call(ctx)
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
}

// reportDevice tells the server what this app runs on. An answer that refuses it is final until the next start.
func (c *Core) reportDevice(ctx context.Context, s *session, device api.AppDevice) error {
	client, err := c.client(s)
	if err != nil {
		return err
	}
	err = client.SetAppDevice(ctx, s.profile.MachineID, device)
	if refused := (*api.APIError)(nil); errors.As(err, &refused) && refused.Status < 500 {
		return nil
	}
	return err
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

// maxDeviceName is the server's bound on a device's name (cli_auth.max_client_label_length, 120 bytes).
const maxDeviceName = 120

// deviceNameFrom is the name a person typed for this device, or the model name the app started with when they typed none.
func (c *Core) deviceNameFrom(a arguments) (string, error) {
	name := a.str("deviceName")
	if name == "" {
		return c.deviceName, nil
	}
	if len(name) > maxDeviceName || strings.ContainsAny(name, "\r\n\x00") {
		return "", failure("invalid_request", "Use a shorter name without line breaks.", nil)
	}
	return name, nil
}

func (c *Core) signInStart(a arguments) (any, error) {
	// One account per slot: another account signs in to a slot of its own (account.switch {id: ""}), so nothing of the
	// first runs under, or is shown to, the second.
	if profile, err := c.store.Load(c.issuer); err == nil && profile.MachineID != "" {
		return nil, failure("invalid_request", "This phone is already signed in. Add another account from the account list.", nil)
	}
	name, err := c.deviceNameFrom(a)
	if err != nil {
		return nil, err
	}
	// Kept in the app's data folder, outside every account slot: signing in again replaces this phone's older session.
	installation, err := config.InstallationID(c.dataDir)
	if err != nil {
		return nil, failure("internal", "Paperboat could not start sign-in: this phone's app data could not be read. Restart the app.", err)
	}
	ctx, cancel := context.WithTimeout(c.lifetime, 30*time.Second)
	defer cancel()
	authorization, err := api.DeviceAuthorize(ctx, c.issuer, name, deviceType, "android", api.DeviceJoin{Installation: installation}, c.http)
	if refused := versionFailure("Paperboat could not start sign-in", err); refused != nil {
		return nil, refused
	}
	if old := c.tooOld(err); old != nil {
		return nil, old
	}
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
		asked := time.Now()
		tokens, err := api.PollDeviceLogin(pending.ctx, c.issuer, pending.authorization.DeviceCode, c.http)
		if err == nil {
			return c.finishSignIn(pending, tokens.AccessToken, tokens.RefreshToken, tokens.TokenType, tokens.CLIClientSessionID, tokens.MachineID, tokens.ExpiresIn)
		}
		if old := c.tooOld(err); old != nil {
			return nil, old
		}
		var refused *api.APIError
		switch {
		case errors.As(err, &refused) && refused.Code == "authorization_pending":
		case errors.As(err, &refused) && refused.Code == "slow_down":
			interval = min(60*time.Second, interval+5*time.Second)
		case errors.As(err, &refused) && refused.Code == "access_denied":
			return nil, failure("access_denied", "Sign-in was denied in the browser. Start again if that was a mistake.", err)
		case errors.As(err, &refused) && refused.Code == api.WaitingForApprovalCode:
			return nil, failure(refused.Code, refused.Message, err)
		case errors.As(err, &refused) && (refused.Code == "expired_token" || refused.Code == "invalid_grant"):
			return nil, failure("expired", "The sign-in code expired before it was approved. Start again for a new code.", err)
		case pending.ctx.Err() != nil:
			return nil, failure("cancelled", "Sign-in was cancelled. Start again.", nil)
		default:
			// A dropped connection while waiting is retried: the approval stays valid until it expires.
		}
		select {
		case <-pending.ctx.Done():
		case <-time.After(api.DeviceLoginDelay(interval, time.Since(asked))):
		}
	}
}

func (c *Core) finishSignIn(pending *pendingSignIn, access, refresh, tokenType, sessionID, machineID string, expiresIn int) (any, error) {
	pending.once.Do(pending.cancel)
	if tokenType != "Bearer" || access == "" || refresh == "" || sessionID == "" || machineID == "" || expiresIn <= 0 || expiresIn > 86400 {
		return nil, failure("network", "Paperboat sent an invalid sign-in. Start again.", nil)
	}
	credential := config.Credential{AccessToken: access, RefreshToken: refresh, TokenType: tokenType, ExpiresAt: serverclock.Now().UTC().Add(time.Duration(expiresIn) * time.Second)}
	// The slot's server first: a slot whose sign-in lands is always found again on its own server (accounts.go).
	if err := os.WriteFile(filepath.Join(slotDir(c.dataDir, c.slot), slotServer), []byte(c.issuer+"\n"), 0o600); err != nil {
		return nil, failure("internal", "This phone was approved but could not save the sign-in. Restart the app and try again.", err)
	}
	ctx, cancel := context.WithTimeout(c.lifetime, 2*time.Minute)
	defer cancel()
	profile, err := auth.CompleteLogin(ctx, auth.LoginCompletion{Store: c.store, Client: api.New(c.issuer, credential, c.http), Issuer: c.issuer, Credential: credential, SessionID: sessionID, MachineID: machineID, AllowAccountChange: true})
	if refused := versionFailure("This phone was approved but could not finish signing in", err); refused != nil {
		return nil, refused
	}
	if old := c.tooOld(err); old != nil {
		return nil, old
	}
	if err != nil {
		return nil, failure("network", "This phone was approved but could not finish signing in. Try again.", err)
	}
	c.replaceDuplicates(profile)
	c.decideReports()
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

// replaceDuplicates removes every other slot signed in to the same account on the same server: signing in again
// replaces that account's older sign-in instead of listing it twice. Its session is revoked in the background.
func (c *Core) replaceDuplicates(profile config.Profile) {
	for _, other := range savedAccounts(c.dataDir, c.platform) {
		if other.slot == c.slot || other.issuer != c.issuer || other.profile.Account.ID != profile.Account.ID {
			continue
		}
		credential, err := slotStore(c.dataDir, c.platform, other.slot).CredentialFor(other.issuer)
		if removeSlot(c.dataDir, c.platform, other.slot) != nil || err != nil || credential.RefreshToken == "" {
			continue
		}
		go func() {
			ctx, cancel := context.WithTimeout(c.lifetime, 15*time.Second)
			defer cancel()
			_ = api.RevokeToken(ctx, other.issuer, credential.RefreshToken, c.http)
		}()
	}
}

// errSessionGone: the session an ending was for is no longer the signed-in one.
var errSessionGone = errors.New("the session already ended")

// endSession stops everything of the signed-in account (only: when it is still that session) and removes it from the
// device: its credentials, peer keys, received files, workspace choice and pinned domain, and every secret of its slot
// (no other account's). revoke first revokes the session on the server; a failure to reach it is returned apart, as
// the device is signed out either way. The slot stays current and empty, ready to sign in again.
func (c *Core) endSession(only *session, revoke bool) (revokeErr, err error) {
	defer c.decideReports()
	c.mu.Lock()
	s := c.session
	if only != nil && (s != only || c.signingOut) {
		c.mu.Unlock()
		return nil, errSessionGone
	}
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
	// resolves after it ends.
	c.inventory.clear(scope, false)
	c.StopVPN()
	c.closeAllTerminals("")
	c.cancelAllTransfers("")
	if s != nil {
		s.close()
		s.receiver.stop() // a second budget: the receiver writes into the Inbox, which is wiped below
		if credential, err := c.store.CredentialFor(c.issuer); err == nil && credential.RefreshToken != "" && revoke {
			ctx, cancel := context.WithTimeout(c.lifetime, 15*time.Second)
			revokeErr = api.RevokeToken(ctx, c.issuer, credential.RefreshToken, c.http)
			cancel()
		}
	}
	c.told.Store(nil)
	c.emit("terminal.attention", map[string]any{"terminals": []map[string]any{}}) // the account's notices go with it
	c.mu.Lock()
	c.receiveFailure = "" // after the receiver stopped: it named this account's machines
	c.mu.Unlock()
	_, removeErr := c.store.Remove(c.issuer)
	if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) && !errors.Is(removeErr, config.ErrSecretNotFound) && !errors.Is(removeErr, config.ErrNoCredentials) {
		return revokeErr, failure("internal", "This phone could not remove its sign-in. Clear the app's storage in Android settings.", removeErr)
	}
	// c.session went above: no save or pin of this session lands after these removals (filesMu, as they write).
	c.filesMu.Lock()
	removeErr = removeSlot(c.dataDir, c.platform, c.slot) // peer keys and the other secrets, the Inbox, domain, workspace
	_ = os.MkdirAll(filepath.Join(slotDir(c.dataDir, c.slot), "profiles"), 0o700)
	c.filesMu.Unlock()
	if removeErr != nil {
		return revokeErr, failure("internal", "This phone could not remove its sign-in. Clear the app's storage in Android settings.", removeErr)
	}
	return revokeErr, nil
}

// signOut revokes this device's session on the server and removes the account from the device (endSession). The
// device then moves to the account used last, or stays in its empty slot to sign in; Kotlin reopens the core there,
// and wipes the Keystore only when {accounts: 0} are left. The server chosen for sign-in is kept, as Tailscale keeps
// its alternate server. The local CA stays: it is the device's, not an account's, and may still be installed in Android.
func (c *Core) signOut(arguments) (any, error) {
	revokeErr, err := c.endSession(nil, true)
	if err != nil {
		return nil, err
	}
	left := savedAccounts(c.dataDir, c.platform)
	if len(left) > 0 {
		if err := chooseSlot(c.dataDir, left[0].slot); err != nil {
			return nil, failure("internal", "This phone is signed out, but could not open your other account. Restart the app.", err)
		}
	}
	out := map[string]any{"accounts": len(left)}
	if revokeErr != nil {
		where := "the console"
		if c.customServer {
			where = "your server's console"
		}
		out["message"] = "This phone is signed out, but its server was unreachable. Sign it out in " + where + " under Account."
	}
	return out, nil
}
