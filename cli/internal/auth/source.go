package auth

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

const refreshBefore = 60 * time.Second

// nextRefreshDelay is how long a failed refresh is remembered: doubling from 15 s to 5 min while the server answers
// badly, but only to 30 s (the machine event stream's own cap) when the request never reached it. The latch gates the
// daemon's inventory refresh and its event stream, so a 5 min window left `pb status` on "Control plane is
// unavailable" for up to 3m48s after a 14 min outage ended (Windows drill, F21-01 W).
func nextRefreshDelay(previous time.Duration, err error) time.Duration {
	limit := 5 * time.Minute
	var transport *url.Error
	if errors.As(err, &transport) {
		limit = 30 * time.Second
	}
	return min(max(previous*2, 15*time.Second), limit)
}

// CredentialFailure identifies account-token custody, distinct from private
// pairing custody. Its cause remains available for complete classification.
type CredentialFailure struct{ Cause error }

func (*CredentialFailure) Error() string { return "Paperboat account credentials are unavailable" }
func (e *CredentialFailure) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func accountCredentialFailure(cause error) error {
	if cause == nil {
		return nil
	}
	if _, owned := cause.(*CredentialFailure); owned {
		return cause
	}
	return &CredentialFailure{Cause: cause}
}

type Source struct {
	lifetime context.Context
	retry    *refreshRetry
	Store    config.ProfileStore
	Issuer   string
}

func NewSource(cfg *config.Config) (*Source, error) {
	store, err := config.ProfileStoreFor(cfg)
	if err != nil {
		return nil, err
	}
	return commandSource(store, cfg.ServerURL), nil
}

// commandSource remembers a failed refresh for this process, as a runtime source does: with Paperboat unreachable
// a command asked for its credential several times and each ask waited out a refresh (pb exec spent 60-90 s on
// two before the daemon opened the session offline, F21-01).
func commandSource(store config.ProfileStore, issuer string) *Source {
	return &Source{Store: store, Issuer: issuer, retry: &refreshRetry{}}
}

// WithContext binds refresh work to the owning runtime's lifetime. The returned
// source shares durable credential storage, but does not outlive daemon shutdown.
func (s *Source) WithContext(ctx context.Context) *Source {
	copy := *s
	copy.lifetime = ctx
	if copy.retry == nil {
		copy.retry = &refreshRetry{}
	}
	return &copy
}

// ServerAuthorized reports whether the signed-in session is authorized by the server per operation
// (config.Profile.ServerAuthorized).
func (s *Source) ServerAuthorized() (bool, error) {
	profile, err := s.Store.Load(s.Issuer)
	return profile.ServerAuthorized, err
}

func (s *Source) Credential() (config.Credential, error) {
	return s.credential(refreshBefore)
}

// storedCredentialMargin is how much life a saved access token must have left for StoredCredential to hand it out:
// enough for the control requests of one stream open.
const storedCredentialMargin = 10 * time.Second

// StoredCredential is the saved credential while its access token still has storedCredentialMargin left, read without
// refreshing it and without waiting for a refresh in flight (that refresh holds retry.mu and the profile lock for up to
// 30 s while Paperboat is unreachable). A session this source already knows is signed out is refused as Credential
// refuses it (signedOutLatch, read without retry.mu). An expired or unreadable token is an error: the caller then asks Credential.
func (s *Source) StoredCredential() (config.Credential, error) {
	if s.lifetime != nil && s.lifetime.Err() != nil {
		return config.Credential{}, accountCredentialFailure(s.lifetime.Err())
	}
	credential, err := s.Store.CredentialFor(s.Issuer)
	if err != nil {
		return config.Credential{}, accountCredentialFailure(err)
	}
	if s.retry != nil {
		fingerprint := credentialFingerprint(credential)
		if latched := s.retry.signedOutLatch.Load(); latched != nil && latched.fingerprint == fingerprint {
			return config.Credential{}, latched.failure
		}
	}
	if !serverclock.Now().Add(storedCredentialMargin).Before(credential.ExpiresAt) {
		return config.Credential{}, accountCredentialFailure(config.ErrNoCredentials)
	}
	return credential, nil
}

func (s *Source) Refresh() (config.Credential, error) {
	return s.credential(100 * 365 * 24 * time.Hour)
}

func (s *Source) credential(refreshWindow time.Duration) (result config.Credential, resultErr error) {
	var credential config.Credential
	var err error
	refreshAttempted := false
	if s.lifetime != nil && s.lifetime.Err() != nil {
		return credential, accountCredentialFailure(s.lifetime.Err())
	}
	if s.retry != nil {
		s.retry.mu.Lock()
		defer s.retry.mu.Unlock()
		current, readErr := s.Store.CredentialFor(s.Issuer)
		if readErr != nil {
			return credential, accountCredentialFailure(readErr)
		}
		fingerprint := credentialFingerprint(current)
		if fingerprint != s.retry.fingerprint {
			s.retry.fingerprint = fingerprint
			s.retry.failure, s.retry.delay = nil, 0
			s.retry.setSignedOut(false)
			s.retry.rejectedSince = time.Time{}
		}
		if s.retry.failure != nil && (s.retry.signedOut || time.Now().Before(s.retry.next)) {
			return credential, s.retry.failure
		}
		defer func() {
			if err == nil {
				s.retry.failure, s.retry.delay = nil, 0
				s.retry.setSignedOut(false)
				s.retry.rejectedSince = time.Time{}
				return
			}
			if !refreshAttempted {
				// A failure of the local credential store never reached Paperboat, so there is nothing to back off from.
				// Remembering it gave one lost lock race to every peer operation of the daemon for 15 s to 5 min
				// (Windows test machine 2026-11-10: pb ping and pb exec to every machine failed until the service restarted).
				return
			}
			failure := accountCredentialFailure(err)
			signedOut := s.retry.confirmedRejection(err)
			if signedOut {
				failure = &SignedOutError{Cause: failure}
			}
			s.retry.failure = failure
			s.retry.setSignedOut(signedOut)
			resultErr = failure
			s.retry.delay = nextRefreshDelay(s.retry.delay, err)
			s.retry.next = time.Now().Add(s.retry.delay)
		}()
	}
	for range 2 {
		credential, err = s.Store.CredentialWithRefresh(s.Issuer, refreshWindow, func(current config.Credential, attemptID string) (config.Credential, string, error) {
			refreshAttempted = true
			parent := s.lifetime
			if parent == nil {
				parent = context.Background()
			}
			ctx, cancel := context.WithTimeout(parent, 30*time.Second)
			defer cancel()
			tokens, err := api.RefreshToken(ctx, s.Issuer, current.RefreshToken, attemptID, nil)
			if err != nil {
				return config.Credential{}, "", fmt.Errorf("refresh Paperboat session: %w", err)
			}
			expires := serverclock.Now().UTC().Add(time.Duration(tokens.ExpiresIn) * time.Second)
			return config.Credential{AccessToken: tokens.AccessToken, RefreshToken: tokens.RefreshToken, TokenType: tokens.TokenType, ExpiresAt: expires}, tokens.CLIClientSessionID, nil
		})
		if err != nil || serverclock.Now().Before(credential.ExpiresAt) {
			break
		}
		// An offline interrupted rotation can recover an expired access token with
		// its still-valid successor refresh. Commit it first, then rotate normally.
	}
	if err == nil && !serverclock.Now().Before(credential.ExpiresAt) {
		err = config.ErrNoCredentials
		return config.Credential{}, accountCredentialFailure(err)
	}
	return credential, accountCredentialFailure(err)
}

type signedOutLatch struct {
	fingerprint [32]byte
	failure     error
}

// setSignedOut records signedOut for the current fingerprint and failure; mu must be held.
func (r *refreshRetry) setSignedOut(signedOut bool) {
	r.signedOut = signedOut
	if !signedOut {
		r.signedOutLatch.Store(nil)
		return
	}
	r.signedOutLatch.Store(&signedOutLatch{fingerprint: r.fingerprint, failure: r.failure})
}

func credentialFingerprint(credential config.Credential) [32]byte {
	return sha256.Sum256([]byte(credential.AccessToken + "\x00" + credential.RefreshToken + "\x00" + credential.ExpiresAt.UTC().Format(time.RFC3339Nano)))
}

// SignedOutError requires a changed saved credential before the runtime retries.
// Only the stable message is public; the original typed cause remains inspectable.
type SignedOutError struct{ Cause error }

func (*SignedOutError) Error() string   { return "Paperboat is signed out; sign in again" }
func (e *SignedOutError) Unwrap() error { return e.Cause }

// refreshRevocationConfirmation is how long a refresh must keep answering 401 before the session counts as signed
// out. A server swap or rollback can refuse a valid session for a while, and signed out stops all retries until the
// credential changes (2026-11-12: a Windows machine's CLI session died while idle across several swaps and stayed
// down). invalid_grant is the server's own typed answer and is final at once.
var refreshRevocationConfirmation = 2 * time.Minute

type refreshRetry struct {
	rejectedSince time.Time
	mu            sync.Mutex
	fingerprint   [32]byte
	failure       error
	signedOut     bool
	// signedOutLatch mirrors signedOut (with the credential it is about) for StoredCredential, which must not wait
	// for mu: a refresh holds mu for up to 30 s while Paperboat does not answer.
	signedOutLatch atomic.Pointer[signedOutLatch]
	delay          time.Duration
	next           time.Time
}

// confirmedRejection reports whether the refresh failure ends the session: invalid_grant at once, a bare 401 once
// 401s have lasted refreshRevocationConfirmation; any other answer resets the clock only on success (see credential).
func (r *refreshRetry) confirmedRejection(err error) bool {
	if !permanentRefreshRejection(err) {
		return false
	}
	var rejection *api.APIError
	if errors.As(err, &rejection) && rejection.Status == http.StatusBadRequest {
		return true
	}
	if r.rejectedSince.IsZero() {
		r.rejectedSince = time.Now()
	}
	return time.Since(r.rejectedSince) >= refreshRevocationConfirmation
}

func permanentRefreshRejection(err error) bool {
	var rejection *api.APIError
	if !errors.As(err, &rejection) {
		return false
	}
	fault := errorreport.ProjectFault(context.Background(), "paperboatd", "machine_control", "control_request", "control_request_failed", err)
	if fault.Outcome != "rejected" {
		return false
	}
	return rejection.Status == http.StatusUnauthorized || rejection.Status == http.StatusBadRequest && rejection.Code == "invalid_grant"
}
