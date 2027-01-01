// Package auth owns the control plane's sign-in and credential logic: browser sessions backed by a sign-in provider,
// the CLI device-authorization flow and its session rotation and recovery, API-token and recipe
// sessions, team sign-in and sign-up policy, and registration aliases. It stores keyed hashes of
// secrets, never the secrets themselves.
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"golang.org/x/sync/singleflight"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/ipblocks"
	"github.com/pinksaucepasta/paperboat/server/internal/posthogcapture"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
)

const (
	SessionCookieName       = "__Host-pb-session"
	CSRFCookieName          = "__Host-pb-csrf"
	OAuthStateCookieName    = "__Host-pb-oauth-state"
	SetupCookieName         = "__Host-pb-team-setup"
	DevSetupCookieName      = "pb-dev-team-setup"
	DevSessionCookieName    = "pb-dev-session"
	DevCSRFCookieName       = "pb-dev-csrf"
	DevOAuthStateCookieName = "pb-dev-oauth-state"
	CSRFHeaderName          = "X-CSRF-Token"
)

type Role string

const (
	RoleSupport    Role = "support"
	RoleAdmin      Role = "admin"
	RoleBilling    Role = "billing"
	RoleOperations Role = "operations"
)

type User struct {
	ID              string
	ProviderSubject string
	PrimaryEmail    string
	EmailVerified   bool
	DisplayName     string
	Status          string
	Role            Role
	CreatedAt       time.Time
}

type Session struct {
	ID        string
	UserID    string
	Token     string
	CSRFToken string
	ExpiresAt time.Time
	// SignedInAt is when the user signed in to create this browser session. Rotation keeps it:
	// token refreshes do not sign anyone in again.
	SignedInAt              time.Time
	OperatorAuthenticatedAt time.Time
	ProviderSessionID       string
}

type SignInProfile struct {
	Subject              string
	Email                string
	EmailVerified        bool
	DisplayName          string
	AuthenticationMethod string
	// OrganizationID is the provider's organization the user signed in to (SSO).
	OrganizationID  string
	Impersonator    bool
	SessionID       string
	RefreshToken    string
	AccessExpiresAt time.Time
}

type SignInVerifier interface {
	VerifyCallback(context.Context, CallbackInput) (SignInProfile, error)
}

type CallbackInput struct {
	// Session is the one that is open in this browser, or empty.
	Session      string
	Code         string
	RedirectURI  string
	State        string
	CodeVerifier string
}

type Service struct {
	sessionPolicy         config.BrowserSessions
	db                    *db.DB
	audit                 *audit.Writer
	verifier              SignInVerifier
	sessionKeys           []string
	cookieSecure          bool
	trustedOrigins        []string
	now                   func() time.Time
	providerEncryptionKey string
	analytics             *posthogcapture.Client // optional: a new account is reported as signed_up
	providerRefresh       *singleflight.Group    // one in-process provider refresh per session
	ownAccounts           bool
}

// SetAnalytics reports each newly created account to product analytics (nil: off).
func (s *Service) SetAnalytics(c *posthogcapture.Client) { s.analytics = c }

// RequireProviderSessions binds browser authorization to live provider refresh credentials.
// Existing sessions without provider credentials must sign in again.
func (s *Service) RequireProviderSessions(encryptionKey string) {
	s.providerEncryptionKey = encryptionKey
}

func NewService(store *db.DB, auditWriter *audit.Writer, verifier SignInVerifier, sessionKeys []string, cookieSecure bool, trustedOrigin ...string) *Service {
	if auditWriter == nil && store != nil {
		auditWriter = audit.NewWriter(store)
	}
	var origins []string
	for _, o := range trustedOrigin {
		if o = strings.TrimSuffix(strings.TrimSpace(o), "/"); o != "" {
			origins = append(origins, o)
		}
	}
	return &Service{
		providerRefresh: new(singleflight.Group),
		sessionPolicy:   config.DefaultBrowserSessions(),
		db:              store,
		audit:           auditWriter,
		verifier:        verifier,
		sessionKeys:     sessionKeys,
		cookieSecure:    cookieSecure,
		trustedOrigins:  origins,
		now:             func() time.Time { return time.Now().UTC() },
	}
}

func (s *Service) VerifyCallback(ctx context.Context, input CallbackInput) (User, Session, error) {
	if s.verifier == nil {
		return User{}, Session{}, ErrNoSignInProvider
	}
	profile, err := s.verifier.VerifyCallback(ctx, input)
	if err != nil {
		return User{}, Session{}, err
	}
	if strings.TrimSpace(profile.Subject) == "" || strings.TrimSpace(profile.Email) == "" {
		return User{}, Session{}, &SignInError{Reason: "profile_incomplete"}
	}
	if profile.Impersonator || profile.AuthenticationMethod == "Impersonation" {
		return User{}, Session{}, ErrImpersonation
	}
	var refreshCiphertext []byte
	if s.providerEncryptionKey != "" {
		if profile.SessionID == "" || profile.RefreshToken == "" || !s.now().Before(profile.AccessExpiresAt) {
			return User{}, Session{}, &SignInError{Reason: "session_credentials_missing"}
		}
		refreshCiphertext, err = secrets.Encrypt(s.providerEncryptionKey, profile.RefreshToken)
		if err != nil {
			return User{}, Session{}, err
		}
	}
	var user User
	sessionToken := newToken()
	csrfToken := newToken()
	sessionHash := tokenHash(sessionToken)
	csrfHash := tokenHash(csrfToken)
	expiresAt := s.now().Add(s.sessionPolicy.LoginLifetime)
	sessionID := newID("session")
	var created bool
	var known string // the account a refused sign-in was for
	company := profile.AuthenticationMethod == methodSSO
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		q := tx.Queries()
		if err := ipblocks.Check(ctx, tx, audit.ClientFrom(ctx).IP); err != nil {
			return mapIPBlocked(err)
		}
		canonical, accountID, err := resolveProviderIdentity(ctx, tx, profile)
		known = accountID
		var taken *EmailAlreadyRegisteredError
		var unverified *SignInError
		if errors.As(err, &taken) || (errors.As(err, &unverified) && canonical != "") {
			// A banned account stays banned for every new identity of its address, and a banned caller learns
			// nothing else (not that the address has an account, not that it must verify first).
			if banErr := checkNotBanned(ctx, tx, accountID, canonical, profile.Subject); banErr != nil {
				return banErr
			}
			if company && taken != nil {
				return ErrCompanyAccountFirst
			}
			return err
		}
		if err != nil {
			return err
		}
		if err = checkNotBanned(ctx, tx, accountID, canonical, profile.Subject); err != nil {
			return err
		}
		// resolveProviderIdentity names an id that does not exist yet for a first sign-in: this is where an account is created.
		// canonical_email is unique: a legacy account without it keeps it NULL (as
		// refresh does), and so does an account whose canonical address another
		// account already holds (a legacy duplicate from before F13-07 first-sign-up-wins).
		var existed, legacy bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.users WHERE id=$1),
 EXISTS(SELECT 1 FROM paperboat.users WHERE id=$1 AND canonical_email IS NULL)
 OR EXISTS(SELECT 1 FROM paperboat.users WHERE id<>$1 AND canonical_email=$2)`, accountID, canonical).Scan(&existed, &legacy); err != nil {
			return err
		}
		created = !existed
		var connection string
		said := canonical // the address the provider named; a company's never replaces the account's
		if company {
			if connection, err = companyConnectionTx(ctx, tx, profile.OrganizationID); err != nil {
				return err
			}
			if existed {
				if err = companyOpensTx(ctx, tx, accountID, input.Session, connection); err != nil {
					return err
				}
				// The company's word proves no mailbox: the account keeps its own address.
				if err = tx.QueryRow(ctx, `SELECT email_verified,primary_email,coalesce(canonical_email,canonical_email_address(primary_email)) FROM users WHERE id=$1`, accountID).Scan(&profile.EmailVerified, &profile.Email, &canonical); err != nil {
					return err
				}
			} else {
				profile.EmailVerified = false
			}
		}
		row, err := q.UpsertProviderUser(ctx, dbsqlc.UpsertProviderUserParams{CanonicalEmail: sql.NullString{String: canonical, Valid: !legacy}, UserID: accountID, WorkosSubject: profile.Subject, PrimaryEmail: strings.ToLower(strings.TrimSpace(profile.Email)), EmailVerified: profile.EmailVerified, DisplayName: profile.DisplayName})
		if err != nil {
			return err
		}
		user = User{ID: row.ID, ProviderSubject: row.WorkosSubject, PrimaryEmail: row.PrimaryEmail, EmailVerified: row.EmailVerified, DisplayName: row.DisplayName, Status: row.Status, Role: Role(row.Role), CreatedAt: row.CreatedAt}
		if company && created {
			if _, err = tx.Exec(ctx, `UPDATE users SET made_by_company=$2 WHERE id=$1`, user.ID, connection); err != nil {
				return err
			}
		} else if !company && profile.EmailVerified {
			if err = claimAccountTx(ctx, tx, user.ID); err != nil {
				return err
			}
		}
		if err = recordTeamSignInTx(ctx, tx, user.ID, said, profile); err != nil {
			return err
		}
		err = q.CreateBrowserSession(ctx, dbsqlc.CreateBrowserSessionParams{ID: sessionID, UserID: user.ID, SessionHash: sessionHash, CsrfHash: csrfHash, ExpiresAt: expiresAt, WorkosSessionID: sql.NullString{String: profile.SessionID, Valid: profile.SessionID != ""}, WorkosSubject: sql.NullString{String: profile.Subject, Valid: true}, WorkosRefreshTokenCiphertext: refreshCiphertext, WorkosAccessExpiresAt: sql.NullTime{Time: profile.AccessExpiresAt, Valid: !profile.AccessExpiresAt.IsZero()}})
		if err == nil && company {
			if _, err = tx.Exec(ctx, `UPDATE sessions SET by_company=true WHERE id=$1`, sessionID); err == nil {
				_, err = tx.Exec(ctx, `UPDATE users SET saml_reaches=true WHERE id=$1 AND NOT saml_reaches`, user.ID)
			}
		}
		if err != nil {
			return err
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{
			ActorUserID:    user.ID,
			ActorType:      audit.ActorUser,
			EventType:      "user.signed_in",
			ResourceType:   "user",
			ResourceID:     user.ID,
			IdempotencyKey: "user.signed_in:" + user.ID + ":" + sessionHash,
			Metadata:       map[string]any{"provider": "workos"},
		})
	})
	if err != nil {
		s.recordRefusedSignIn(ctx, known, err)
		return User{}, Session{}, fmt.Errorf("upsert user and session: %w", err)
	}
	if created {
		s.analytics.Capture(posthogcapture.Event{Name: "signed_up", Distinct: user.ID, At: s.now(), UUID: uuid.NewSHA1(uuid.NameSpaceOID, []byte("signed_up:"+user.ID)).String()})
	}
	return user, Session{ID: sessionID, UserID: user.ID, Token: sessionToken, CSRFToken: csrfToken, ExpiresAt: expiresAt, SignedInAt: s.now(), ProviderSessionID: profile.SessionID}, nil
}

// recordRefusedSignIn writes, on the account it was for, a sign-in the provider accepted and this server refused. It
// is best effort: the refusal stands either way.
func (s *Service) recordRefusedSignIn(ctx context.Context, account string, refusal error) {
	var taken *EmailAlreadyRegisteredError
	var refused *SignInError
	reason := ""
	switch {
	case errors.Is(refusal, ErrAccountBanned):
		reason = "account_banned"
	case errors.As(refusal, &taken):
		reason = "email_already_registered"
	case errors.As(refusal, &refused):
		reason = refused.Reason
	}
	if account == "" || reason == "" {
		return
	}
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.users WHERE id=$1)`, account).Scan(&exists); err != nil || !exists {
			return err // a first sign-up has no account to tell
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: account, ActorType: audit.ActorUser, EventType: "user.sign_in_failed",
			ResourceType: "user", ResourceID: account, Result: audit.ResultDenied, Reason: reason, Metadata: map[string]any{"provider": "workos"}})
	})
	if err != nil {
		slog.WarnContext(ctx, "a refused sign-in was not recorded", "error", err)
	}
}

func (s *Service) NewOAuthState() (string, error) {
	payload := "login:" + newToken() + "." + strconv.FormatInt(s.now().Add(10*time.Minute).Unix(), 10)
	return s.signValue(payload)
}

func (s *Service) ValidateOAuthState(r *http.Request, state string) error {
	state = strings.TrimSpace(state)
	if state == "" {
		return ErrOAuthState
	}
	cookie, err := singleCookie(r, s.oauthStateCookieName())
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return ErrOAuthState
	}
	if !hmac.Equal([]byte(cookie.Value), []byte(state)) {
		return ErrOAuthState
	}
	if !s.validSignedValue(state) {
		return ErrOAuthState
	}
	nonce, expiresAt, ok := parseExpiringSignedValue(state)
	if !ok || !strings.HasPrefix(nonce, "login:") || !s.now().Before(expiresAt) {
		return ErrOAuthState
	}
	return nil
}

func (s *Service) AuthenticateRequest(ctx context.Context, r *http.Request) (User, Session, error) {
	cookie, err := singleCookie(r, s.sessionCookieName())
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return User{}, Session{}, ErrUnauthenticated
	}
	sessionHash := tokenHash(cookie.Value)
	row, err := s.db.Queries().AuthenticateBrowserSession(ctx, sessionHash)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return User{}, Session{}, ErrUnauthenticated
		}
		return User{}, Session{}, err
	}
	// A team's company sign-in made the session: no session of the provider stands behind it.
	if s.providerEncryptionKey != "" && !row.CompanyTeamID.Valid {
		if !row.WorkosSessionID.Valid || !row.WorkosAccessExpiresAt.Valid {
			return User{}, Session{}, ErrUnauthenticated
		}
		if !s.now().Add(10 * time.Second).Before(row.WorkosAccessExpiresAt.Time) {
			if err := s.refreshProviderSession(ctx, sessionHash, row.WorkosSubject, row.WorkosSessionID.String); err != nil {
				if !errors.Is(err, ErrSignInUnavailable) || !s.now().Before(row.WorkosAccessExpiresAt.Time) {
					return User{}, Session{}, err
				}
			} else {
				// Refresh may change the verified email or revoke the session. Never
				// authorize this request with the pre-refresh database snapshot.
				row, err = s.db.Queries().AuthenticateBrowserSession(ctx, sessionHash)
				if errors.Is(err, sql.ErrNoRows) {
					return User{}, Session{}, ErrUnauthenticated
				}
				if err != nil {
					return User{}, Session{}, err
				}
			}
		}
	}
	if s.ownAccounts {
		// Once an hour at most: the person's list of sign-ins says when each was used.
		if _, err := s.db.SQL().ExecContext(ctx, `UPDATE paperboat.sessions SET last_seen_at=now() WHERE id=$1 AND (last_seen_at IS NULL OR last_seen_at<now()-interval '1 hour')`, row.SessionID); err != nil {
			return User{}, Session{}, err
		}
	}
	user := User{ID: row.ID, ProviderSubject: row.WorkosSubject, PrimaryEmail: row.PrimaryEmail, EmailVerified: row.EmailVerified, DisplayName: row.DisplayName, Status: row.Status, Role: Role(row.Role), CreatedAt: row.CreatedAt}
	session := Session{ID: row.SessionID, UserID: row.UserID, ExpiresAt: row.ExpiresAt, SignedInAt: row.SignedInAt}
	if row.WorkosSessionID.Valid {
		session.ProviderSessionID = row.WorkosSessionID.String
	}
	if row.OperatorAuthenticatedAt.Valid {
		session.OperatorAuthenticatedAt = row.OperatorAuthenticatedAt.Time
	}
	session.Token = cookie.Value
	return user, session, nil
}

// SessionActive reports whether the browser session still signs the user in, for a request held since it authenticated.
// It asks by id: another request may have rotated the session's cookie meanwhile.
func (s *Service) SessionActive(ctx context.Context, userID, sessionID string) (bool, error) {
	var active bool
	err := s.db.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sessions s JOIN users u ON u.id=s.user_id
 WHERE s.id=$1 AND s.user_id=$2 AND s.revoked_at IS NULL AND s.expires_at>now() AND u.status='active')`, sessionID, userID).Scan(&active)
	return active, err
}

func (s *Service) RotateSession(ctx context.Context, session Session) (Session, error) {
	if session.ID == "" {
		return Session{}, ErrUnauthenticated
	}
	next := Session{
		ID:                session.ID,
		UserID:            session.UserID,
		Token:             newToken(),
		CSRFToken:         newToken(),
		ExpiresAt:         s.now().Add(s.sessionPolicy.LoginLifetime),
		SignedInAt:        session.SignedInAt,
		ProviderSessionID: session.ProviderSessionID,
	}
	operatorAuthenticatedAt, err := s.db.Queries().RotateBrowserSession(ctx, dbsqlc.RotateBrowserSessionParams{SessionHash: tokenHash(next.Token), CsrfHash: tokenHash(next.CSRFToken), ExpiresAt: next.ExpiresAt, ID: session.ID})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Session{}, ErrUnauthenticated
		}
		return Session{}, err
	}
	if operatorAuthenticatedAt.Valid {
		next.OperatorAuthenticatedAt = operatorAuthenticatedAt.Time
	}
	return next, nil
}

func (s *Service) RefreshCSRF(ctx context.Context, session Session) (string, error) {
	if session.ID == "" {
		return "", ErrUnauthenticated
	}
	token := newToken()
	rows, err := s.db.Queries().RefreshBrowserSessionCSRF(ctx, dbsqlc.RefreshBrowserSessionCSRFParams{CsrfHash: tokenHash(token), ID: session.ID})
	if err != nil {
		return "", err
	}
	if rows != 1 {
		return "", ErrUnauthenticated
	}
	return token, nil
}

func (s *Service) ShouldRotate(session Session) bool {
	if s.ownAccounts {
		return false // the length counts from the sign-in (signinrules), so there is nothing to renew
	}
	return !session.ExpiresAt.IsZero() && session.ExpiresAt.Before(s.now().Add(s.sessionPolicy.LoginRotateBefore))
}

func (s *Service) Logout(ctx context.Context, r *http.Request) (string, error) {
	cookie, err := r.Cookie(s.sessionCookieName())
	if err != nil {
		return "", nil
	}
	sessionHash := tokenHash(cookie.Value)
	var providerSessionID string
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		row, err := tx.Queries().RevokeBrowserSession(ctx, sessionHash)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if row.WorkosSessionID.Valid {
			providerSessionID = row.WorkosSessionID.String
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{
			ActorUserID:    row.UserID,
			ActorType:      audit.ActorUser,
			EventType:      "user.signed_out",
			ResourceType:   "user",
			ResourceID:     row.UserID,
			IdempotencyKey: "user.signed_out:" + sessionHash,
			Metadata:       map[string]any{},
		})
	})
	if err != nil {
		return "", err
	}
	if provider, ok := s.verifier.(interface{ LogoutURL(string) string }); ok {
		return provider.LogoutURL(providerSessionID), nil
	}
	return "", nil
}

func (s *Service) SetSessionCookies(w http.ResponseWriter, session Session) {
	http.SetCookie(w, &http.Cookie{Name: s.sessionCookieName(), Value: session.Token, Path: "/", HttpOnly: true, Secure: s.cookieSecure, SameSite: http.SameSiteLaxMode, Expires: session.ExpiresAt})
	http.SetCookie(w, &http.Cookie{Name: s.csrfCookieName(), Value: session.CSRFToken, Path: "/", Secure: s.cookieSecure, SameSite: http.SameSiteLaxMode, Expires: session.ExpiresAt})
}

func (s *Service) SetCSRFCookie(w http.ResponseWriter, token string, expiresAt time.Time) {
	http.SetCookie(w, &http.Cookie{Name: s.csrfCookieName(), Value: token, Path: "/", Secure: s.cookieSecure, SameSite: http.SameSiteLaxMode, Expires: expiresAt})
}

func (s *Service) SetOAuthStateCookie(w http.ResponseWriter, state string) {
	http.SetCookie(w, &http.Cookie{Name: s.oauthStateCookieName(), Value: state, Path: "/", HttpOnly: true, Secure: s.cookieSecure, SameSite: http.SameSiteLaxMode, Expires: s.now().Add(10 * time.Minute), MaxAge: 600})
}

func (s *Service) ClearSessionCookies(w http.ResponseWriter) {
	clearCookie(w, s.sessionCookieName(), true, s.cookieSecure)
	clearCookie(w, s.csrfCookieName(), false, s.cookieSecure)
	clearCookie(w, s.oauthStateCookieName(), true, s.cookieSecure)
}

func (s *Service) ClearOAuthStateCookie(w http.ResponseWriter) {
	clearCookie(w, s.oauthStateCookieName(), true, s.cookieSecure)
}

// SetSetupCookie keeps the browser that a team's setup link was opened in (ee/teamidentity). It ends with the browser, and on
// the server earlier. It is no sign-in: nothing but the link's own routes reads it.
func (s *Service) SetSetupCookie(w http.ResponseWriter, value string) {
	http.SetCookie(w, &http.Cookie{Name: s.setupCookieName(), Value: value, Path: "/", HttpOnly: true, Secure: s.cookieSecure, SameSite: http.SameSiteLaxMode})
}

func (s *Service) ClearSetupCookie(w http.ResponseWriter) {
	clearCookie(w, s.setupCookieName(), true, s.cookieSecure)
}

// SetupCookie is that cookie's value, or empty.
func (s *Service) SetupCookie(r *http.Request) string {
	cookie, err := singleCookie(r, s.setupCookieName())
	if err != nil {
		return ""
	}
	return cookie.Value
}

func (s *Service) setupCookieName() string {
	if s.cookieSecure {
		return SetupCookieName
	}
	return DevSetupCookieName
}

func clearCookie(w http.ResponseWriter, name string, httpOnly bool, secure bool) {
	clearCookiePath(w, name, "/", httpOnly, secure)
}
func clearCookiePath(w http.ResponseWriter, name, path string, httpOnly, secure bool) {
	expired := time.Unix(0, 0)
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: path, HttpOnly: httpOnly, Secure: secure, SameSite: http.SameSiteLaxMode, Expires: expired, MaxAge: -1})
}

func (s *Service) CSRFToken(r *http.Request) (string, bool) {
	cookie, err := singleCookie(r, s.csrfCookieName())
	if err != nil || cookie.Value == "" {
		return "", false
	}
	return cookie.Value, true
}

func (s *Service) ValidateCSRF(ctx context.Context, r *http.Request) error {
	cookie, err := singleCookie(r, s.csrfCookieName())
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return ErrCSRF
	}
	header := strings.TrimSpace(r.Header.Get(CSRFHeaderName))
	if header == "" || !hmac.Equal([]byte(header), []byte(cookie.Value)) {
		return ErrCSRF
	}
	sessionCookie, err := singleCookie(r, s.sessionCookieName())
	if err != nil {
		return ErrCSRF
	}
	exists, err := s.db.Queries().BrowserSessionCSRFExists(ctx, dbsqlc.BrowserSessionCSRFExistsParams{SessionHash: tokenHash(sessionCookie.Value), CsrfHash: tokenHash(cookie.Value)})
	if err != nil {
		return err
	}
	if !exists {
		return ErrCSRF
	}
	return nil
}

// ValidateBrowserRequest enforces the exact trusted browser origin on unsafe
// cookie-authenticated requests. An unset origin fails closed.
func (s *Service) ValidateBrowserRequest(r *http.Request) error {
	if !unsafeMethod(r.Method) {
		return nil
	}
	origins := r.Header.Values("Origin")
	if len(origins) != 1 || !slices.Contains(s.trustedOrigins, origins[0]) {
		return ErrOrigin
	}
	for _, name := range []string{SessionCookieName, CSRFCookieName, OAuthStateCookieName, DevSessionCookieName, DevCSRFCookieName, DevOAuthStateCookieName} {
		if _, err := singleCookie(r, name); err != nil && !errors.Is(err, http.ErrNoCookie) {
			return ErrDuplicateCookie
		}
	}
	return nil
}

func (s *Service) sessionCookieName() string {
	if s.cookieSecure {
		return SessionCookieName
	}
	return DevSessionCookieName
}
func (s *Service) csrfCookieName() string {
	if s.cookieSecure {
		return CSRFCookieName
	}
	return DevCSRFCookieName
}
func (s *Service) oauthStateCookieName() string {
	if s.cookieSecure {
		return OAuthStateCookieName
	}
	return DevOAuthStateCookieName
}

func singleCookie(r *http.Request, name string) (*http.Cookie, error) {
	cookies := r.CookiesNamed(name)
	if len(cookies) == 0 {
		return nil, http.ErrNoCookie
	}
	if len(cookies) != 1 {
		return nil, ErrDuplicateCookie
	}
	return cookies[0], nil
}

func unsafeMethod(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	default:
		return true
	}
}

func (s *Service) HasActiveEntitlement(ctx context.Context, userID string) (bool, error) {
	// Free and Pro have identical personal features. This gate checks account
	// availability only; team benefits are authorized in their team scope.
	var active bool
	err := s.db.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.users WHERE id=$1 AND status='active')`, userID).Scan(&active)
	return active, err
}

var (
	ErrUnauthenticated = errors.New("unauthenticated")
	ErrCSRF            = errors.New("csrf validation failed")
	ErrOAuthState      = errors.New("oauth state validation failed")
	ErrOrigin          = errors.New("browser origin validation failed")
	ErrDuplicateCookie = errors.New("duplicate reserved cookie")
)

func (s *Service) signValue(value string) (string, error) {
	key, err := s.currentSessionKey()
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(value))
	return value + "." + hex.EncodeToString(mac.Sum(nil)), nil
}

func (s *Service) validSignedValue(signed string) bool {
	value, signature, ok := splitSignedValue(signed)
	if !ok {
		return false
	}
	for _, key := range s.sessionKeys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		mac := hmac.New(sha256.New, []byte(key))
		_, _ = mac.Write([]byte(value))
		if hmac.Equal([]byte(hex.EncodeToString(mac.Sum(nil))), []byte(signature)) {
			return true
		}
	}
	return false
}

func parseExpiringSignedValue(signed string) (string, time.Time, bool) {
	value, _, ok := splitSignedValue(signed)
	if !ok {
		return "", time.Time{}, false
	}
	nonce, rawExpires, ok := strings.Cut(value, ".")
	if !ok || nonce == "" || rawExpires == "" {
		return "", time.Time{}, false
	}
	expiresUnix, err := strconv.ParseInt(rawExpires, 10, 64)
	if err != nil || expiresUnix <= 0 {
		return "", time.Time{}, false
	}
	return nonce, time.Unix(expiresUnix, 0), true
}

func splitSignedValue(signed string) (string, string, bool) {
	index := strings.LastIndex(signed, ".")
	if index <= 0 || index == len(signed)-1 {
		return "", "", false
	}
	return signed[:index], signed[index+1:], true
}

func (s *Service) currentSessionKey() (string, error) {
	if len(s.sessionKeys) == 0 || strings.TrimSpace(s.sessionKeys[0]) == "" {
		return "", errors.New("session signing key is not configured")
	}
	return strings.TrimSpace(s.sessionKeys[0]), nil
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func newToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func newID(prefix string) string { return prefix + "_" + uuid.NewString() }

// ConfigureSessions must be called before serving requests; policy is not hot-reloaded.
func (s *Service) ConfigureSessions(policy config.BrowserSessions) error {
	if err := policy.Validate(); err != nil {
		return err
	}
	s.sessionPolicy = policy
	return nil
}
