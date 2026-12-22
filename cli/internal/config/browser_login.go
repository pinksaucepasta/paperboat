package config

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"time"
)

// BrowserLoginState is private durable state for one server-bound approval attempt.
// The device code never appears in terminal output or an approval URL.
type BrowserLoginState struct {
	Version           int         `json:"version"`
	Issuer            string      `json:"issuer"`
	DeviceCode        string      `json:"device_code"`
	ApprovalURL       string      `json:"approval_url"`
	ExpiresAt         time.Time   `json:"expires_at"`
	Interval          int         `json:"interval"`
	ExpectedAccountID string      `json:"expected_account_id,omitempty"`
	PreviousSessionID string      `json:"previous_session_id,omitempty"`
	Cancelled         bool        `json:"cancelled,omitempty"`
	Profile           *Profile    `json:"profile,omitempty"`
	Credential        *Credential `json:"credential,omitempty"`
	UserCode          string      `json:"user_code,omitempty"`
	// Activated: the approved sign-in is this profile's active one. Pairing then replaces its session with the
	// machine's own, so the session id alone cannot tell a resumed login that.
	Activated bool `json:"activated,omitempty"`
	// Enrollment keeps the approved login's one-shot machine enrollment until the machine has
	// paired, so a failed pairing resumes with `pb login` instead of asking for approval again.
	Enrollment *LoginEnrollment `json:"enrollment,omitempty"`
}

// ErrLoginInProgress means another sign-in on this profile held the login lock past the wait.
var ErrLoginInProgress = errors.New("another pb login is in progress for this profile")

// LoginEnrollment is the enrollment an approved login handed this device.
type LoginEnrollment struct {
	BootstrapToken string    `json:"bootstrap_token"`
	WorkspaceID    string    `json:"workspace_id"`
	Admission      string    `json:"admission,omitempty"`
	ExpiresAt      time.Time `json:"expires_at"`
	// AccountID is the account whose approval this process received itself (never stored): the account the person
	// approved in the browser, which a Windows pairing then does not ask them to confirm again. Empty after a resume.
	AccountID string `json:"-"`
}

func (s ProfileStore) WithBrowserLogin(issuer string, fn func(*BrowserLoginState, func() error) error) (resultErr error) {
	if s.Path == "" || s.Secrets == nil {
		return ErrCredentialStoreUnavailable
	}
	normalized, err := NormalizeIssuer(issuer)
	if err != nil {
		return err
	}
	path := s.profilePath(normalized)
	if err = ensureProfileDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	lock := newSharedLock(path + ".browser-login.lock")
	if err = lock.Lock(); errors.Is(err, errSharedLockTimeout) {
		return errors.Join(ErrLoginInProgress, err)
	} else if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, lock.Unlock()) }()
	ref := s.browserLoginRef(normalized)
	// A pending sign-in that cannot be read back (damaged, from another version, or in a store that is
	// unreachable now) is dropped: sign-in then asks for a new approval instead of stopping (user decision 12-07).
	state, loadErr := s.loadBrowserLogin(ref, normalized)
	if loadErr != nil {
		state = BrowserLoginState{}
		_ = s.Secrets.Delete(ref)
	}
	save := func() error {
		if state == (BrowserLoginState{}) {
			e := s.Secrets.Delete(ref)
			if e == nil || credentialAbsenceOnly(e) {
				return nil
			}
			return safeConfigCause("pending login state could not be removed", e)
		}
		if err := validateBrowserLogin(state, normalized); err != nil {
			return err
		}
		b, err := json.Marshal(state)
		if err != nil {
			return safeConfigCause("pending login state could not be encoded", err)
		}
		if len(b) > 4<<10 {
			return errors.New("pending login exceeds storage limit")
		}
		if err := s.Secrets.Set(ref, string(b)); err != nil {
			return safeConfigCause("pending login state could not be stored", err)
		}
		return nil
	}
	return fn(&state, save)
}
func validateBrowserLogin(s BrowserLoginState, issuer string) error {
	code, err := base64.RawURLEncoding.Strict().DecodeString(s.DeviceCode)
	if err != nil {
		return safeConfigCause("pending login is invalid", err)
	}
	defer clear(code)
	if len(code) != 32 || base64.RawURLEncoding.EncodeToString(code) != s.DeviceCode || s.Version != 1 || s.Issuer != issuer || s.ExpiresAt.IsZero() || s.Interval < 1 || s.Interval > 60 || len(s.ApprovalURL) > 2048 {
		return errors.New("pending login is invalid")
	}
	if (s.Profile == nil) != (s.Credential == nil) {
		return errors.New("pending login response is incomplete")
	}
	if e := s.Enrollment; e != nil && (s.Profile == nil || e.BootstrapToken == "" || len(e.BootstrapToken) > 512 || e.WorkspaceID == "" || len(e.WorkspaceID) > 64 || e.ExpiresAt.IsZero()) || len(s.UserCode) > 16 {
		return errors.New("pending login enrollment is invalid")
	}
	if s.Profile != nil {
		if s.Profile.Issuer != issuer || !validCredentialID(s.Profile.CLIClientSessionID) || s.Profile.Account.ID == "" || s.Profile.AccessExpiresAt.IsZero() || !s.Profile.AccessExpiresAt.Equal(s.Credential.ExpiresAt) || s.Credential.TokenType != "Bearer" {
			return errors.New("pending login response is invalid")
		}
		if err := validateCredential(*s.Credential); err != nil {
			return errors.New("pending login credential is invalid")
		}
	}
	return nil
}

func (s ProfileStore) loadBrowserLogin(ref, normalized string) (BrowserLoginState, error) {
	var state BrowserLoginState
	encoded, err := s.Secrets.Get(ref)
	if credentialAbsenceOnly(err) {
		return state, nil
	}
	if err != nil {
		return state, safeConfigCause("pending login state could not be loaded", err)
	}
	if len(encoded) > 4<<10 {
		return state, errors.New("pending login exceeds storage limit")
	}
	decoder := json.NewDecoder(strings.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state); err != nil {
		return BrowserLoginState{}, safeConfigCause("pending login is invalid", err)
	}
	b, err := json.Marshal(state)
	if err != nil || string(b) != encoded {
		return BrowserLoginState{}, errors.New("pending login is invalid")
	}
	if err := validateBrowserLogin(state, normalized); err != nil {
		return BrowserLoginState{}, err
	}
	return state, nil
}
