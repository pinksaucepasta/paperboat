package browseraccess

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

const (
	transactionTTL = 120 * time.Second
	handoffTTL     = 30 * time.Second
	decisionTTL    = 10 * time.Second
)

var (
	ErrInvalid       = errors.New("invalid browser access request")
	ErrExpired       = errors.New("browser access expired")
	ErrNotAuthorized = errors.New("browser access not authorized")
	// ErrAccessDenied: the login transaction and the signed-in session are valid, but this account may
	// not open the resource, which exists. A name no resource owns is ErrNotAuthorized instead, so the edge
	// answers "no access" only for a name that exists (user decision 2026-12-15: a name's existence is no
	// secret, the console tells anyone who tries to create it) and "not found" only for one that does not.
	ErrAccessDenied         = errors.New("browser access denied for this account")
	ErrAlreadyRedeemed      = errors.New("browser access handoff already redeemed")
	ErrCapacity             = errors.New("browser access capacity reached")
	ErrAmbiguousTeamAccess  = errors.New("multiple teams authorize browser access; select a team")
	ErrPolicyEdgeTransition = errors.New("viewer policy requires an edge route transition")
	ErrPolicyWidening       = errors.New("viewer policy would widen native route access")
	// ErrPlanBrowserPublic refuses a public viewer policy on the Free plan: browser page loads need sign-in there.
	ErrPlanBrowserPublic = errors.New("on the free plan, browser visitors must sign in")
)

type BeginRequest struct {
	Host       string `json:"host"`
	ReturnPath string `json:"return_path"`
	// ClientIP is the visitor's address as the edge resolved it (the edge is authenticated; a browser never calls Begin).
	ClientIP string `json:"client_ip,omitempty"`
}
type BeginResult struct {
	TransactionID string    `json:"transaction_id"`
	State         string    `json:"state"`
	ExpiresAt     time.Time `json:"expires_at"`
	// LoginOrigin is the console the edge sends the browser to: the server's one configured login origin.
	LoginOrigin string `json:"login_origin"`
}
type IssueRequest struct {
	TransactionID string       `json:"transaction_id"`
	Principal     auth.Session `json:"-"`
}
type IssueResult struct {
	TransactionID  string    `json:"transaction_id"`
	Handoff        string    `json:"handoff"`
	CallbackOrigin string    `json:"callback_origin"`
	ExpiresAt      time.Time `json:"expires_at"`
	// Denied: the account may not open this address. The handoff still goes to the edge, whose redeem answers 403.
	Denied bool `json:"denied"`
}
type RedeemRequest struct {
	TransactionID string `json:"transaction_id"`
	State         string `json:"state"`
	Handoff       string `json:"handoff"`
	Host          string `json:"host"`
	// Origin is the Origin header of the console's callback post; only the login origin may deliver a handoff.
	Origin string `json:"origin"`
}
type RedeemResult struct {
	Token      string    `json:"token"`
	ReturnPath string    `json:"return_path"`
	ExpiresAt  time.Time `json:"expires_at"`
}
type AuthorizeRequest struct {
	Token        string `json:"token"`
	Host         string `json:"host"`
	ResourceKind string `json:"resource_kind"`
	ResourceID   string `json:"resource_id"`
	RouteID      string `json:"route_id"`
	GrantID      string `json:"grant_id,omitempty"`
}
type Authorization struct {
	AccountID              string    `json:"account_id"`
	OwnerAccountID         string    `json:"owner_account_id"`
	ResourceKind           string    `json:"resource_kind"`
	ResourceID             string    `json:"resource_id"`
	ResourceGeneration     int64     `json:"resource_generation"`
	RouteID                string    `json:"route_id"`
	RouteGeneration        int64     `json:"route_generation"`
	ViewerPolicyGeneration int64     `json:"viewer_policy_generation"`
	Hostname               string    `json:"hostname"`
	AccessMode             string    `json:"access_mode"`
	GrantID                string    `json:"grant_id"`
	TeamID                 string    `json:"team_id,omitempty"`
	TeamGeneration         int64     `json:"team_generation,omitempty"`
	MembershipGeneration   int64     `json:"membership_generation,omitempty"`
	BindingGeneration      int64     `json:"binding_generation,omitempty"`
	GrantGeneration        int64     `json:"grant_generation,omitempty"`
	IssuedAt               time.Time `json:"issued_at"`
	ExpiresAt              time.Time `json:"expires_at"`
	SessionExpiresAt       time.Time `json:"session_expires_at"`
	// NavigationGated is a grant on a public route of the Free plan: it lets a browser page load through the edge's
	// sign-in gate; the request then rides the route's public ingress decision.
	NavigationGated bool `json:"navigation_gated,omitempty"`
}
type MachineCredentialRequest struct {
	AccountID    string        `json:"-"`
	Host         string        `json:"host"`
	ResourceKind string        `json:"resource_kind"`
	ResourceID   string        `json:"resource_id"`
	RouteID      string        `json:"route_id"`
	Action       string        `json:"action"`
	TTL          time.Duration `json:"-"`
}
type MachineCredentialResult struct {
	CredentialID string    `json:"credential_id"`
	Token        string    `json:"token"`
	ExpiresAt    time.Time `json:"expires_at"`
}

type Service struct {
	sessionPolicy        config.BrowserSessions
	db                   *db.DB
	trustedOrigin        string
	MachineServiceDomain string
	now                  func() time.Time
	// Begin is anonymous and writes a row for any well-formed name: both limiters (per visitor address and global) run
	// before the insert, and maxLive caps the unexpired rows.
	beginClient, beginGlobal *ratelimit.Limiter
	maxLive                  int
}

func NewService(store *db.DB, trustedLoginOrigin string) (*Service, error) {
	return newService(store, trustedLoginOrigin, false)
}

// NewDevelopmentService permits one explicitly configured HTTP trusted origin
// for the private Tailscale development dashboard. Production wiring uses
// NewService, which remains HTTPS-only.
func NewDevelopmentService(store *db.DB, trustedLoginOrigin string) (*Service, error) {
	return newService(store, trustedLoginOrigin, true)
}

// serializedOrigin is the origin as a browser writes it in an Origin header: lower case, no default port.
func serializedOrigin(u *url.URL) string {
	host := u.Host
	if port := u.Port(); (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		host = strings.TrimSuffix(host, ":"+port)
	}
	return strings.ToLower(u.Scheme + "://" + host)
}

func newService(store *db.DB, trustedLoginOrigin string, developmentHTTP bool) (*Service, error) {
	u, err := url.Parse(trustedLoginOrigin)
	if err != nil || (u.Scheme != "https" && !(developmentHTTP && u.Scheme == "http")) || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("trusted login origin: %w", ErrInvalid)
	}
	s := &Service{sessionPolicy: config.DefaultBrowserSessions(), db: store, trustedOrigin: serializedOrigin(u), now: func() time.Time { return time.Now().UTC() }}
	s.ConfigureBegin(config.Default().RateLimits)
	return s, nil
}

// ConfigureBegin sets the sign-in start limits; call it before serving requests.
func (s *Service) ConfigureBegin(l config.RateLimits) {
	s.beginClient = ratelimit.New(l.BrowserBeginPerMinute, l.BrowserBeginBurst, l.MaxClients)
	s.beginGlobal = ratelimit.New(l.BrowserBeginGlobalPerMinute, l.BrowserBeginGlobalBurst, 1)
	s.maxLive = l.BrowserBeginMaxLive
}

// beginAllowed takes a token for the visitor's address (an IPv6 address counts as its /64) and one for all visitors.
func (s *Service) beginAllowed(clientIP string) bool {
	key := "unknown"
	if addr, err := netip.ParseAddr(clientIP); err == nil {
		addr = addr.Unmap()
		if addr.Is6() {
			prefix, _ := addr.Prefix(64)
			key = prefix.String()
		} else {
			key = addr.String()
		}
	}
	if ok, _ := s.beginClient.Allow(key); !ok {
		return false
	}
	ok, _ := s.beginGlobal.Allow("all")
	return ok
}

// pendingBeginsPerResource bounds unauthenticated sign-in transactions open at once for one resource.
const pendingBeginsPerResource = 4096

// maxBrowserSessionsPerAccount bounds an account's live browser resource sessions; a sign-in past it revokes the
// least recently used ones (Redeem).
const maxBrowserSessionsPerAccount = 128

// expiredSessionRetention keeps an expired browser session row this long after it lapsed before Cleanup deletes it:
// well past decisionTTL, and a connector stream admitted on the session (AuthorizeGrant, which skips expiry) keeps
// revalidating for this long after the session lapsed; after that its row is gone and the stream closes.
const expiredSessionRetention = 24 * time.Hour

func (s *Service) Begin(ctx context.Context, in BeginRequest) (BeginResult, error) {
	host, err := validHost(in.Host)
	if err != nil || !validReturn(in.ReturnPath) {
		return BeginResult{}, ErrInvalid
	}
	requestPath, err := returnRequestPath(in.ReturnPath)
	if err != nil {
		return BeginResult{}, ErrInvalid
	}
	id, err := recordID("transaction")
	if err != nil {
		return BeginResult{}, err
	}
	state, err := secret("bas_")
	if err != nil {
		return BeginResult{}, err
	}
	now := s.now()
	out := BeginResult{TransactionID: id, State: state, ExpiresAt: now.Add(transactionTTL), LoginOrigin: s.trustedOrigin}
	if !s.beginAllowed(in.ClientIP) {
		// Past a limit nothing is stored and the answer has the shape of any other, so a flood cannot tell it was limited.
		// The only difference left is for a visitor who then signs in: Issue finds no transaction (404) where a stored
		// decoy is denied (200, denied), which tells that visitor, and only for their own address, that it was limited.
		return out, nil
	}
	h := digest(state)
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		target, e := resolveBeginTarget(ctx, tx, host, requestPath, now)
		if e != nil {
			return e
		}
		// SKIP LOCKED: concurrent Begins share the bounded expiry sweep instead of queueing on each other's rows.
		if _, e := tx.Exec(ctx, `DELETE FROM browser_access_transactions WHERE transaction_id IN (SELECT transaction_id FROM browser_access_transactions WHERE expires_at<=$1 ORDER BY expires_at LIMIT 256 FOR UPDATE SKIP LOCKED)`, now); e != nil {
			return e
		}
		if e := s.makeRoomForBegin(ctx, tx, now); e != nil {
			return e
		}
		// The cap and its lock are per target resource: a sign-in burst at one tunnel or preview never refuses or
		// serializes Begins for any other.
		if _, e := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('browser_begin:'||$1||':'||$2))`, target.kind, target.id); e != nil {
			return e
		}
		var n int
		if e := tx.QueryRow(ctx, `SELECT count(*) FROM browser_access_transactions WHERE resource_kind=$1 AND resource_id=$2 AND expires_at>$3`, target.kind, target.id, now).Scan(&n); e != nil {
			return e
		}
		if n >= pendingBeginsPerResource {
			return ErrCapacity
		}
		_, e = tx.Exec(ctx, `INSERT INTO browser_access_transactions(transaction_id,state_hash,hostname,return_path,resource_kind,resource_id,route_id,created_at,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, id, h[:], host, in.ReturnPath, target.kind, target.id, target.route, now, out.ExpiresAt)
		return e
	})
	return out, err
}

// makeRoomForBegin keeps the table at most maxLive unexpired rows: past that, the oldest rows go, decoys (names no
// resource owns) before real sign-ins, so a flood of random names never displaces a visitor's pending login.
func (s *Service) makeRoomForBegin(ctx context.Context, tx *db.Tx, now time.Time) error {
	if _, e := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('browser_begin:all'))`); e != nil {
		return e
	}
	// The count stops 4096 past the cap, which is how far one Begin brings a table down that a lowered cap left over it.
	var live int
	if e := tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM browser_access_transactions WHERE expires_at>$1 LIMIT $2) t`, now, s.maxLive+4096).Scan(&live); e != nil {
		return e
	}
	if live < s.maxLive {
		return nil
	}
	evicted, e := tx.Exec(ctx, `DELETE FROM browser_access_transactions WHERE transaction_id IN (SELECT transaction_id FROM browser_access_transactions WHERE expires_at>$1 ORDER BY (resource_kind='machine_service_pending') DESC, created_at LIMIT $2 FOR UPDATE SKIP LOCKED)`, now, live-s.maxLive+256)
	if e == nil && evicted.RowsAffected() == 0 {
		return ErrCapacity
	}
	return e
}

type authority struct {
	kind, id, owner, mode, nativeMode, route string
	// gated is a public preview or HTTP tunnel route whose page loads sign in: on the Free plan (planGated) or because
	// its owner saved a list. Browser grants treat it as private; every other request passes at the edge.
	gated, planGated            bool
	machine                     string
	ownerTeam                   string
	previewOwnerSession         string
	generation, routeGeneration int64
	// accessGeneration fences browser sessions on a tunnel: it moves on access changes, not on ordinary edits.
	accessGeneration           int64
	policyAudience             string
	policyGeneration           int64
	policyTeam                 string
	policyTeamGeneration       int64
	policyMembershipGeneration int64
	policyBindingGeneration    int64
	expires                    time.Time
	sessionCap                 time.Time
	team                       string
	td                         teams.Decision
}

// Issue answers a transaction not yet issued, or one issued to this same console session and not yet
// redeemed. A repeat issue (the console retrying after a lost response) replaces handoff_hash, so the
// earlier handoff stops working: one valid handoff at a time, and a redeemed one is never issued again. Prior art: headscale rotates an unredeemed AuthID (hscontrol/auth.go).
func (s *Service) Issue(ctx context.Context, in IssueRequest) (IssueResult, error) {
	if in.TransactionID == "" || in.Principal.ID == "" || in.Principal.UserID == "" {
		return IssueResult{}, ErrInvalid
	}
	handoff, err := secret("bah_")
	if err != nil {
		return IssueResult{}, err
	}
	hh := digest(handoff)
	now := s.now()
	var out IssueResult
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = IssueResult{} // a replayed attempt never returns an earlier attempt's uncommitted handoff
		var host, returnPath, kind, resourceID, routeID string
		var expires time.Time
		var raw []byte
		if err := tx.QueryRow(ctx, `SELECT hostname,return_path,state_hash,expires_at,resource_kind,resource_id,route_id FROM browser_access_transactions WHERE transaction_id=$1 FOR UPDATE`, in.TransactionID).Scan(&host, &returnPath, &raw, &expires, &kind, &resourceID, &routeID); err != nil {
			return mapMissing(err)
		}
		if !expires.After(now) {
			return ErrExpired
		}
		requestPath, pathErr := returnRequestPath(returnPath)
		if pathErr != nil {
			return ErrNotAuthorized
		}
		var sessionExpiry time.Time
		var sessionVersion int64
		if err := tx.QueryRow(ctx, `SELECT expires_at,version FROM sessions WHERE id=$1 AND user_id=$2 AND revoked_at IS NULL AND expires_at>$3`, in.Principal.ID, in.Principal.UserID, now).Scan(&sessionExpiry, &sessionVersion); err != nil {
			return mapMissing(err)
		}
		selected, err := resolveBeginTarget(ctx, tx, host, requestPath, now)
		if err != nil {
			return err
		}
		if selected.kind != kind || selected.id != resourceID || selected.route != routeID {
			return ErrNotAuthorized
		}
		var a authority
		if kind == "machine_service_pending" {
			a, err = resolveAuthority(ctx, tx, host, in.Principal.UserID, now, s.MachineServiceDomain)
		} else {
			a, err = resolveBrowserBound(ctx, tx, in.Principal.UserID, host, kind, resourceID, routeID, now)
		}
		if err == ErrNotAuthorized { // a joined storage error stays a storage error
			end := minTime(now.Add(handoffTTL), sessionExpiry)
			result, e := tx.Exec(ctx, `UPDATE browser_access_transactions SET account_id=$2,denied=true,handoff_hash=$3,handoff_expires_at=$4,issued_at=$5,trusted_session_id=$6 WHERE transaction_id=$1 AND (issued_at IS NULL OR (redeemed_at IS NULL AND trusted_session_id=$6))`, in.TransactionID, in.Principal.UserID, hh[:], end, now, in.Principal.ID)
			if e != nil {
				return e
			}
			if result.RowsAffected() != 1 {
				return ErrNotAuthorized
			}
			out = IssueResult{TransactionID: in.TransactionID, Handoff: handoff, CallbackOrigin: "https://" + host, ExpiresAt: end, Denied: true}
			return nil
		}
		if err != nil {
			return err
		}
		if kind != "machine_service_pending" && (a.kind != kind || a.id != resourceID || a.route != routeID) {
			return ErrNotAuthorized
		}
		if kind == "machine_service_pending" && a.kind != "lazy_policy" {
			return ErrNotAuthorized
		}
		if a.mode == "public" {
			// Public routes need no browser grant or WorkOS handoff. Keeping
			// sessions private/team-only also prevents public mode from being
			// persisted as an authenticated principal's authority.
			return ErrNotAuthorized
		}
		end := minTime(now.Add(handoffTTL), sessionExpiry, a.expires)
		result, err := tx.Exec(ctx, `UPDATE browser_access_transactions SET account_id=$2,resource_kind=$3,resource_id=$4,resource_generation=$5,preview_owner_session_id=$6,owner_account_id=$7,access_mode=$8,team_id=$9,team_generation=$10,membership_generation=$11,binding_generation=$12,grant_generation=$13,trusted_session_id=$14,trusted_session_version=$15,trusted_session_expires_at=$16,handoff_hash=$17,handoff_expires_at=$18,viewer_policy_generation=$19,issued_at=$20,route_id=$21,viewer_policy_team_id=$25,viewer_policy_team_generation=$26,viewer_policy_membership_generation=$27,viewer_policy_binding_generation=$28,denied=false WHERE transaction_id=$1 AND (issued_at IS NULL OR (redeemed_at IS NULL AND trusted_session_id=$14)) AND resource_kind=$22 AND resource_id=$23 AND route_id=$24`, in.TransactionID, in.Principal.UserID, a.kind, a.id, a.sessionGeneration(), nullString(a.previewOwnerSession), a.owner, a.mode, nullString(a.team), nullUint(a.td.TeamGeneration), nullUint(a.td.MembershipGeneration), nullUint(a.td.BindingGeneration), nullUint(a.td.GrantGeneration), in.Principal.ID, sessionVersion, sessionExpiry, hh[:], end, a.policyGeneration, now, a.route, kind, resourceID, routeID, nullString(a.policyTeam), nullInt64(a.policyTeamGeneration), nullInt64(a.policyMembershipGeneration), nullInt64(a.policyBindingGeneration))
		if err != nil {
			return err
		}
		if result.RowsAffected() != 1 {
			return ErrNotAuthorized
		}
		out = IssueResult{TransactionID: in.TransactionID, Handoff: handoff, CallbackOrigin: "https://" + host, ExpiresAt: end}
		return nil
	})
	return out, err
}

func (s *Service) Redeem(ctx context.Context, in RedeemRequest) (RedeemResult, error) {
	host, err := validHost(in.Host)
	if err != nil || in.Origin != s.trustedOrigin {
		return RedeemResult{}, ErrInvalid
	}
	sh, hh := digest(in.State), digest(in.Handoff)
	token, err := secret("bae_")
	if err != nil {
		return RedeemResult{}, err
	}
	th := digest(token)
	grant, err := recordID("session")
	if err != nil {
		return RedeemResult{}, err
	}
	now := s.now()
	var out RedeemResult
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var stateRaw, handoffRaw []byte
		var denied bool
		if err := tx.QueryRow(ctx, `SELECT denied FROM browser_access_transactions WHERE transaction_id=$1`, in.TransactionID).Scan(&denied); err != nil {
			return mapMissing(err)
		}
		if denied {
			return redeemDenied(ctx, tx, in.TransactionID, host, sh, hh, now)
		}
		var storedHost, returnPath, account, kind, id, routeID, owner, mode, sessionID string
		var previewOwner *string
		var policyTeam *string
		var gen, sessionVersion int64
		var policyGeneration *int64
		var teamID *string
		var tg, mg, bg, gg *int64
		var policyTeamGeneration, policyMembershipGeneration, policyBindingGeneration *int64
		var txExp, handExp, authExp time.Time
		var redeemed *time.Time
		err := tx.QueryRow(ctx, `SELECT state_hash,handoff_hash,hostname,return_path,account_id,resource_kind,resource_id,resource_generation,route_id,viewer_policy_generation,preview_owner_session_id,owner_account_id,access_mode,team_id,team_generation,membership_generation,binding_generation,grant_generation,trusted_session_id,trusted_session_version,trusted_session_expires_at,expires_at,handoff_expires_at,redeemed_at,viewer_policy_team_id,viewer_policy_team_generation,viewer_policy_membership_generation,viewer_policy_binding_generation FROM browser_access_transactions WHERE transaction_id=$1 FOR UPDATE`, in.TransactionID).Scan(&stateRaw, &handoffRaw, &storedHost, &returnPath, &account, &kind, &id, &gen, &routeID, &policyGeneration, &previewOwner, &owner, &mode, &teamID, &tg, &mg, &bg, &gg, &sessionID, &sessionVersion, &authExp, &txExp, &handExp, &redeemed, &policyTeam, &policyTeamGeneration, &policyMembershipGeneration, &policyBindingGeneration)
		if err != nil {
			return mapMissing(err)
		}
		if storedHost != host {
			return ErrNotAuthorized
		}
		if redeemed != nil {
			return ErrAlreadyRedeemed
		}
		if !txExp.After(now) || !handExp.After(now) {
			return ErrExpired
		}
		if !equalHash(stateRaw, sh) || !equalHash(handoffRaw, hh) {
			return ErrNotAuthorized
		}
		var currentSessionExpiry time.Time
		if err := tx.QueryRow(ctx, `SELECT expires_at FROM sessions WHERE id=$1 AND user_id=$2 AND version=$3 AND revoked_at IS NULL AND expires_at>$4`, sessionID, account, sessionVersion, now).Scan(&currentSessionExpiry); err != nil {
			return mapMissing(err)
		}
		authExp = minTime(authExp, currentSessionExpiry)
		if policyGeneration == nil {
			return ErrNotAuthorized
		}
		a, err := resolveBrowserBound(ctx, tx, account, host, kind, id, routeID, now)
		if err != nil {
			return err
		}
		if (kind != "preview" && a.sessionGeneration() != gen) || ((kind == "preview" || a.previewOwnerSession != "") && (previewOwner == nil || *previewOwner != a.previewOwnerSession)) || a.owner != owner || a.mode != mode || a.route != routeID || a.policyGeneration != *policyGeneration || !sameViewerPolicyTeam(a, policyTeam, policyTeamGeneration, policyMembershipGeneration, policyBindingGeneration) {
			return ErrNotAuthorized
		}
		absolute := minTime(now.Add(s.sessionPolicy.ResourceAbsoluteLifetime), authExp, a.sessionCap)
		expiry := minTime(now.Add(s.sessionPolicy.ResourceIdleLifetime), absolute)
		// A new sign-in always succeeds, as on Google, GitHub or Tailscale: at the per-account bound the account's
		// least recently used browser sessions are revoked to make room. Refusing instead answered every sign-in
		// 503 once 128 sessions were live, which the 24 h idle lifetime (fba4f4fce5) reached within about an hour
		// of a canary signing in every few minutes (2026-12-07 22:40Z). The per-account lock serializes concurrent
		// redeems so the bound holds.
		if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('browser_sessions:'||$1))`, account); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE browser_access_sessions SET revoked_at=$2 WHERE grant_id IN (
SELECT grant_id FROM browser_access_sessions WHERE account_id=$1 AND revoked_at IS NULL AND expires_at>$2
ORDER BY last_seen_at DESC, issued_at DESC, grant_id DESC OFFSET $3)`, account, now, maxBrowserSessionsPerAccount-1); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO browser_access_sessions(grant_id,token_hash,account_id,hostname,resource_kind,resource_id,resource_generation,route_id,viewer_policy_generation,preview_owner_session_id,owner_account_id,access_mode,team_id,team_generation,membership_generation,binding_generation,grant_generation,trusted_session_id,trusted_session_version,trusted_session_expires_at,issued_at,last_seen_at,absolute_expires_at,expires_at,viewer_policy_team_id,viewer_policy_team_generation,viewer_policy_membership_generation,viewer_policy_binding_generation) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$21,$22,$23,$24,$25,$26,$27)`, grant, th[:], account, host, kind, id, a.sessionGeneration(), a.route, a.policyGeneration, nullString(a.previewOwnerSession), owner, mode, nullString(a.team), nullUint(a.td.TeamGeneration), nullUint(a.td.MembershipGeneration), nullUint(a.td.BindingGeneration), nullUint(a.td.GrantGeneration), sessionID, sessionVersion, authExp, now, absolute, expiry, nullString(a.policyTeam), nullInt64(a.policyTeamGeneration), nullInt64(a.policyMembershipGeneration), nullInt64(a.policyBindingGeneration))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE browser_access_transactions SET redeemed_at=$2 WHERE transaction_id=$1`, in.TransactionID, now)
		if err == nil {
			out = RedeemResult{Token: token, ReturnPath: returnPath, ExpiresAt: expiry}
		}
		return err
	})
	return out, err
}

func (s *Service) Authorize(ctx context.Context, in AuthorizeRequest) (Authorization, error) {
	h := digest(in.Token)
	return s.authorize(ctx, in.Host, in.ResourceKind, in.ResourceID, in.RouteID, `token_hash=$1`, h[:], false)
}
func (s *Service) AuthorizeGrant(ctx context.Context, grantID, host, kind, id, route string) (Authorization, error) {
	var machineCredential bool
	if err := s.db.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM browser_machine_credentials WHERE credential_id=$1)`, grantID).Scan(&machineCredential); err != nil {
		return Authorization{}, err
	}
	if machineCredential {
		return s.authorizeMachine(ctx, grantID, host, kind, id, route, "use", "credential_id=$1", true)
	}
	return s.authorize(ctx, host, kind, id, route, `grant_id=$1`, grantID, true)
}

// IssueMachineCredential is called only after transport authentication has
// established AccountID. The returned secret is shown once and is never a
// browser cookie or login credential. It remains independently valid until its
// at-most-five-minute expiry even if the issuing browser logs out; every use
// still rechecks the account and current resource/team authority.
func (s *Service) IssueMachineCredential(ctx context.Context, in MachineCredentialRequest) (MachineCredentialResult, error) {
	if in.AccountID == "" || in.ResourceKind == "" || in.ResourceID == "" || in.RouteID == "" || in.Action != "use" || in.TTL <= 0 || in.TTL > 5*time.Minute {
		return MachineCredentialResult{}, ErrInvalid
	}
	host, err := validHost(in.Host)
	if err != nil {
		return MachineCredentialResult{}, ErrInvalid
	}
	// Machine-only clients may never call Begin, so they must also drive the
	// bounded expiry cleanup before admission.
	if _, err = s.Cleanup(ctx, 256); err != nil {
		return MachineCredentialResult{}, err
	}
	token, err := secret("bam_")
	if err != nil {
		return MachineCredentialResult{}, err
	}
	id, err := recordID("credential")
	if err != nil {
		return MachineCredentialResult{}, err
	}
	h := digest(token)
	now := s.now()
	out := MachineCredentialResult{CredentialID: id, Token: token, ExpiresAt: now.Add(in.TTL)}
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		a, e := resolveBound(ctx, tx, in.AccountID, host, in.ResourceKind, in.ResourceID, in.RouteID, now)
		if e != nil {
			return e
		}
		// A viewer policy narrows machine credentials too, or a Team member it leaves out would pass with one.
		if e = requireWithinViewerPolicy(ctx, tx, a, in.AccountID); e != nil {
			return e
		}
		out.ExpiresAt = minTime(out.ExpiresAt, a.sessionCap)
		var active int
		if e = tx.QueryRow(ctx, `SELECT count(*) FROM browser_machine_credentials WHERE account_id=$1 AND revoked_at IS NULL AND expires_at>$2`, in.AccountID, now).Scan(&active); e != nil {
			return e
		}
		if active >= 128 {
			return ErrCapacity
		}
		_, e = tx.Exec(ctx, `INSERT INTO browser_machine_credentials(credential_id,token_hash,account_id,hostname,resource_kind,resource_id,route_id,action,resource_generation,preview_owner_session_id,owner_account_id,access_mode,team_id,team_generation,membership_generation,binding_generation,grant_generation,issued_at,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)`, id, h[:], in.AccountID, host, a.kind, a.id, a.route, in.Action, a.sessionGeneration(), nullString(a.previewOwnerSession), a.owner, a.mode, nullString(a.team), nullUint(a.td.TeamGeneration), nullUint(a.td.MembershipGeneration), nullUint(a.td.BindingGeneration), nullUint(a.td.GrantGeneration), now, out.ExpiresAt)
		return e
	})
	if err != nil {
		return MachineCredentialResult{}, err
	}
	return out, nil
}

func (s *Service) AuthorizeMachineCredential(ctx context.Context, token, host, kind, id, route, action string) (Authorization, error) {
	h := digest(token)
	return s.authorizeMachine(ctx, h[:], host, kind, id, route, action, "token_hash=$1", false)
}
func (s *Service) authorizeMachine(ctx context.Context, key any, host, kind, id, route, action, predicate string, admitted bool) (Authorization, error) {
	if action != "use" {
		return Authorization{}, ErrInvalid
	}
	host, e := validHost(host)
	if e != nil {
		return Authorization{}, ErrInvalid
	}
	now := s.now()
	var out Authorization
	e = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var credential, account, shost, skind, sid, sroute, saction, owner, mode string
		var gen int64
		var previewOwner, team *string
		var tg, mg, bg, gg *int64
		var expiry time.Time
		if e := tx.QueryRow(ctx, `SELECT credential_id,account_id,hostname,resource_kind,resource_id,route_id,action,resource_generation,preview_owner_session_id,owner_account_id,access_mode,team_id,team_generation,membership_generation,binding_generation,grant_generation,expires_at FROM browser_machine_credentials WHERE `+predicate+` AND revoked_at IS NULL FOR UPDATE`, key).Scan(&credential, &account, &shost, &skind, &sid, &sroute, &saction, &gen, &previewOwner, &owner, &mode, &team, &tg, &mg, &bg, &gg, &expiry); e != nil {
			return mapMissing(e)
		}
		kind, id, route, err := storedSelectors(ctx, tx, skind, sid, gen, kind, id, route, now)
		if err != nil {
			return err
		}
		moved, err := movedToTunnel(ctx, tx, skind, sid, sroute, 0, kind, id)
		if err != nil {
			return err
		}
		if moved != nil {
			skind, sid, sroute, gen = kind, id, moved.route, 1
		}
		if shost != host || skind != kind || sid != id || sroute != route || saction != action || !admitted && !expiry.After(now) {
			return ErrNotAuthorized
		}
		a, e := resolveBound(ctx, tx, account, host, kind, id, route, now)
		if e != nil {
			return e
		}
		if e = requireWithinViewerPolicy(ctx, tx, a, account); e != nil {
			return e
		}
		if (kind != "preview" && a.sessionGeneration() != gen) || ((kind == "preview" || a.previewOwnerSession != "") && (previewOwner == nil || *previewOwner != a.previewOwnerSession)) || a.owner != owner || a.mode != mode || !sameTeamAuthority(a, team, tg, mg, bg, gg) {
			return ErrNotAuthorized
		}
		if admitted {
			expiry = now.Add(decisionTTL)
		}
		out = Authorization{AccountID: account, OwnerAccountID: owner, ResourceKind: kind, ResourceID: id, ResourceGeneration: a.generation, RouteID: a.route, RouteGeneration: a.routeGeneration, ViewerPolicyGeneration: effectiveViewerPolicyGeneration(a), Hostname: host, AccessMode: mode, GrantID: credential, TeamID: a.team, TeamGeneration: int64(a.td.TeamGeneration), MembershipGeneration: int64(a.td.MembershipGeneration), BindingGeneration: int64(a.td.BindingGeneration), GrantGeneration: int64(a.td.GrantGeneration), IssuedAt: now, ExpiresAt: minTime(now.Add(decisionTTL), expiry, a.expires), SessionExpiresAt: expiry, NavigationGated: a.gated}
		return nil
	})
	return out, e
}
func (s *Service) authorize(ctx context.Context, host, kind, id, route, predicate string, key any, admitted bool) (Authorization, error) {
	host, err := validHost(host)
	if err != nil {
		return Authorization{}, ErrInvalid
	}
	now := s.now()
	var out Authorization
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		q := `SELECT grant_id,account_id,hostname,resource_kind,resource_id,resource_generation,route_id,viewer_policy_generation,preview_owner_session_id,owner_account_id,access_mode,team_id,team_generation,membership_generation,binding_generation,grant_generation,trusted_session_id,trusted_session_version,issued_at,expires_at,absolute_expires_at,trusted_session_expires_at,viewer_policy_team_id,viewer_policy_team_generation,viewer_policy_membership_generation,viewer_policy_binding_generation FROM browser_access_sessions WHERE ` + predicate + ` AND revoked_at IS NULL FOR UPDATE`
		var grant, account, storedHost, skind, sid, storedRoute, owner, mode, trustedSessionID string
		var storedTeam *string
		var storedPolicyTeam *string
		var storedTG, storedMG, storedBG, storedGG *int64
		var storedPolicyTeamGeneration, storedPolicyMembershipGeneration, storedPolicyBindingGeneration *int64
		var storedPolicyGeneration *int64
		var storedGen, sessionVersion int64
		var previewOwner *string
		var issued, expiry, absolute, authExpiry time.Time
		if err := tx.QueryRow(ctx, q, key).Scan(&grant, &account, &storedHost, &skind, &sid, &storedGen, &storedRoute, &storedPolicyGeneration, &previewOwner, &owner, &mode, &storedTeam, &storedTG, &storedMG, &storedBG, &storedGG, &trustedSessionID, &sessionVersion, &issued, &expiry, &absolute, &authExpiry, &storedPolicyTeam, &storedPolicyTeamGeneration, &storedPolicyMembershipGeneration, &storedPolicyBindingGeneration); err != nil {
			return refusedAuthorize(ctx, mapMissing(err), "session_not_found", kind, id, route, "", "", "")
		}
		kind, id, route, selectorErr := storedSelectors(ctx, tx, skind, sid, storedGen, kind, id, route, now)
		if selectorErr != nil {
			return selectorErr
		}
		if storedPolicyGeneration != nil {
			moved, err := movedToTunnel(ctx, tx, skind, sid, storedRoute, *storedPolicyGeneration, kind, id)
			if err != nil {
				return err
			}
			if moved != nil {
				skind, sid, storedRoute, storedGen, storedPolicyGeneration = kind, id, moved.route, 1, &moved.policyGeneration
			}
		}
		if storedPolicyGeneration == nil || host != storedHost || kind != skind || id != sid || route != storedRoute {
			return refusedAuthorize(ctx, ErrNotAuthorized, "selector_mismatch", kind, id, route, skind, sid, storedRoute)
		}
		if !admitted && (!expiry.After(now) || !absolute.After(now) || !authExpiry.After(now)) {
			// A real session that ran out: the browser signs in again (401), it is not a missing name.
			return refusedAuthorize(ctx, ErrExpired, "session_expired", kind, id, route, "", "", "")
		}
		var currentSessionExpiry time.Time
		if err := tx.QueryRow(ctx, `SELECT expires_at FROM sessions WHERE id=$1 AND user_id=$2 AND version=$3 AND revoked_at IS NULL AND ($5 OR expires_at>$4)`, trustedSessionID, account, sessionVersion, now, admitted).Scan(&currentSessionExpiry); err != nil {
			// The console session this grant stood on ended or was replaced (the owner signed in again): sign in again,
			// do not answer "your account cannot open it". Only a grant that exists gets here, so no name is revealed.
			if err == pgx.ErrNoRows {
				err = ErrExpired
			}
			return refusedAuthorize(ctx, err, "parent_session", kind, id, route, "", "", "")
		}
		authExpiry = minTime(authExpiry, currentSessionExpiry)
		a, err := resolveBrowserBound(ctx, tx, account, host, kind, id, route, now)
		if err != nil {
			return refusedAuthorize(ctx, err, "resource", kind, id, route, "", "", "")
		}
		if (kind != "preview" && a.sessionGeneration() != storedGen) || ((kind == "preview" || a.previewOwnerSession != "") && (previewOwner == nil || *previewOwner != a.previewOwnerSession)) || a.owner != owner || a.mode != mode || a.route != storedRoute || a.policyGeneration != *storedPolicyGeneration || !sameViewerPolicyTeam(a, storedPolicyTeam, storedPolicyTeamGeneration, storedPolicyMembershipGeneration, storedPolicyBindingGeneration) {
			return refusedAuthorize(ctx, ErrNotAuthorized, "binding_changed", kind, id, route, fmt.Sprint(storedGen, "/", a.sessionGeneration()), owner+"/"+a.owner, mode+"/"+a.mode)
		}
		if !sameTeamAuthority(a, storedTeam, storedTG, storedMG, storedBG, storedGG) {
			return refusedAuthorize(ctx, ErrNotAuthorized, "team_authority", kind, id, route, "", "", "")
		}
		newExpiry := minTime(now.Add(s.sessionPolicy.ResourceIdleLifetime), absolute, authExpiry, a.sessionCap)
		if admitted {
			newExpiry = now.Add(decisionTTL)
		} else {
			_, err = tx.Exec(ctx, `UPDATE browser_access_sessions SET last_seen_at=$2,expires_at=$3 WHERE grant_id=$1`, grant, now, newExpiry)
			if err != nil {
				return err
			}
		}
		out = Authorization{AccountID: account, OwnerAccountID: owner, ResourceKind: kind, ResourceID: id, ResourceGeneration: a.generation, RouteID: a.route, RouteGeneration: a.routeGeneration, ViewerPolicyGeneration: effectiveViewerPolicyGeneration(a), Hostname: host, AccessMode: mode, GrantID: grant, TeamID: a.team, TeamGeneration: int64(a.td.TeamGeneration), MembershipGeneration: int64(a.td.MembershipGeneration), BindingGeneration: int64(a.td.BindingGeneration), GrantGeneration: int64(a.td.GrantGeneration), IssuedAt: now, ExpiresAt: minTime(now.Add(decisionTTL), newExpiry, a.expires), SessionExpiresAt: newExpiry, NavigationGated: a.gated}
		return nil
	})
	return out, err
}

// Cleanup removes revoked authority, long-expired browser sessions and expired, unconsumed login transactions.
// Expired admission credentials remain available for live revocation checks. Callers may repeat it; a bound
// keeps maintenance from monopolizing the database.
func (s *Service) Cleanup(ctx context.Context, limit int) (int64, error) {
	if limit < 1 || limit > 1000 {
		return 0, ErrInvalid
	}
	now := s.now()
	// Revoked rows, and rows that lapsed more than expiredSessionRetention ago: no new request is admitted on an
	// expired session, and without this the rows accumulated for every sign-in.
	result, err := s.db.Pool().Exec(ctx, `WITH doomed AS (SELECT grant_id FROM browser_access_sessions WHERE (revoked_at IS NOT NULL AND revoked_at<=$1) OR expires_at<=$3 ORDER BY expires_at LIMIT $2) DELETE FROM browser_access_sessions s USING doomed d WHERE s.grant_id=d.grant_id`, now, limit, now.Add(-expiredSessionRetention))
	if err != nil {
		return 0, err
	}
	removed := result.RowsAffected()
	if removed < int64(limit) {
		result, err = s.db.Pool().Exec(ctx, `WITH doomed AS (SELECT credential_id FROM browser_machine_credentials WHERE revoked_at IS NOT NULL AND revoked_at<=$1 ORDER BY expires_at LIMIT $2) DELETE FROM browser_machine_credentials c USING doomed d WHERE c.credential_id=d.credential_id`, now, limit-int(removed))
		if err != nil {
			return removed, err
		}
		removed += result.RowsAffected()
	}
	if removed < int64(limit) {
		result, err = s.db.Pool().Exec(ctx, `WITH doomed AS (SELECT transaction_id FROM browser_access_transactions WHERE expires_at<=$1 ORDER BY expires_at LIMIT $2) DELETE FROM browser_access_transactions t USING doomed d WHERE t.transaction_id=d.transaction_id`, now, limit-int(removed))
		if err != nil {
			return removed, err
		}
		removed += result.RowsAffected()
	}
	return removed, nil
}

func sameTeamAuthority(a authority, team *string, tg, mg, bg, gg *int64) bool {
	if a.team == "" {
		return team == nil && tg == nil && mg == nil && bg == nil && gg == nil
	}
	return team != nil && *team == a.team && tg != nil && uint64(*tg) == a.td.TeamGeneration && mg != nil && uint64(*mg) == a.td.MembershipGeneration && bg != nil && uint64(*bg) == a.td.BindingGeneration && gg != nil && uint64(*gg) == a.td.GrantGeneration
}

func resolveAuthority(ctx context.Context, tx *db.Tx, host, account string, now time.Time, machineServiceDomain string) (authority, error) {
	// A lazy hostname belongs to its policy even while a lease exists. Login and
	// viewer grants must survive idle lease cleanup without becoming lease grants.
	if a, e := resolveResource(ctx, tx, host, "lazy_policy", "", "", now); e == nil {
		return applyPrincipal(ctx, tx, a, account)
	} else if e != ErrNotAuthorized {
		return authority{}, e
	}
	var reserved bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM lazy_access_policies WHERE hostname=$1)`, host).Scan(&reserved); err != nil {
		return authority{}, err
	}
	if !reserved {
		if err := ensureMachineServicePolicy(ctx, tx, host, account, now, machineServiceDomain); err == nil {
			a, e := resolveResource(ctx, tx, host, "lazy_policy", "", "", now)
			if e != nil {
				return a, e
			}
			return applyPrincipal(ctx, tx, a, account)
		} else if err != ErrNotAuthorized {
			return authority{}, err
		}
	}
	if reserved {
		// A revoked, expired or replaced policy keeps owning its reserved name.
		// An old lease at that hostname cannot become an explicit preview grant.
		return authority{}, ErrNotAuthorized
	}
	if a, e := resolveResource(ctx, tx, host, "preview", "", "", now); e == nil {
		return applyPrincipal(ctx, tx, a, account)
	} else if e != ErrNotAuthorized {
		return authority{}, e
	}
	if a, e := resolveResource(ctx, tx, host, "tunnel", "", "", now); e == nil {
		return applyPrincipal(ctx, tx, a, account)
	} else if e != ErrNotAuthorized {
		return authority{}, e
	}
	return authority{}, ErrNotAuthorized
}
func resolveBound(ctx context.Context, tx *db.Tx, account, host, kind, id, route string, now time.Time) (authority, error) {
	a, e := resolveResource(ctx, tx, host, kind, id, route, now)
	if e != nil {
		return a, e
	}
	return applyPrincipal(ctx, tx, a, account)
}
func resolveResource(ctx context.Context, tx *db.Tx, host, kind, id, route string, now time.Time) (authority, error) {
	var a authority
	if kind == "lazy_policy" {
		// A lazy policy belongs to one account's machine; it has no Team owner.
		err := tx.QueryRow(ctx, lazyPolicySQL, host, id, route, now).Scan(&a.id, &a.owner, &a.mode, &a.generation, &a.expires, &a.machine)
		if err != nil {
			return a, mapMissing(err)
		}
		a.kind, a.route, a.routeGeneration, a.sessionCap = kind, a.id, a.generation, a.expires
		return a, nil
	}
	if kind == "preview" {
		q := `SELECT p.id,p.account_id,p.access_mode,p.generation,x.route_id,x.route_generation,LEAST(p.lease_deadline,COALESCE(p.user_deadline,p.lease_deadline),x.expires_at),COALESCE(p.user_deadline,$4::timestamptz+interval '100 years'),concat_ws(chr(31),p.owner_machine_id,p.owner_session_id,p.target_scheme,p.target_address),p.owner_machine_id,coalesce(p.owner_team_id,'') FROM preview_leases p JOIN preview_routes x ON x.preview_id=p.id AND x.account_id=p.account_id WHERE (p.endpoint=$1 OR EXISTS(SELECT 1 FROM preview_domains d WHERE d.preview_id=p.id AND d.account_id=p.account_id AND d.preview_generation=p.generation AND d.deleted_at IS NULL AND EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified') AND d.conflict_state='clear' AND d.certificate_state='ready' AND (d.hostname=substring($1 from 9) OR (d.match_type='one_label_wildcard' AND substring($1 from 9) LIKE '%.'||substring(d.hostname from 3) AND substring(substring($1 from 9) from 1 for length(substring($1 from 9))-length(substring(d.hostname from 3))-1) NOT LIKE '%.%')))) AND ($2='' OR p.id=$2) AND ($3='' OR x.route_id=$3) AND p.terminal_state='active' AND p.lease_deadline>$4 AND x.expires_at>$4 AND NOT EXISTS (SELECT 1 FROM lazy_access_policies lp WHERE 'https://'||lp.hostname=p.endpoint)`
		err := tx.QueryRow(ctx, q, "https://"+host, id, route, now).Scan(&a.id, &a.owner, &a.mode, &a.generation, &a.route, &a.routeGeneration, &a.expires, &a.sessionCap, &a.previewOwnerSession, &a.machine, &a.ownerTeam)
		if err != nil {
			return a, mapMissing(err)
		}
		a.kind = "preview"
		a.nativeMode = a.mode
		if err = applyNavigationGate(ctx, tx, &a); err != nil {
			return a, err
		}
		// Lease ETag generations advance on heartbeats. The attachment route
		// generation is the stable target/authorization generation; the stored
		// owner/target tuple separately fences replacement.
		a.generation = a.routeGeneration
		return a, nil
	}
	if kind != "tunnel" {
		return a, ErrInvalid
	}
	q := `SELECT t.id,t.account_id,t.access_mode,t.generation,t.access_generation,r.id,r.generation,COALESCE(t.expires_at,$4::timestamptz+interval '100 years'),t.created_by_host_id,coalesce(t.owner_team_id,'') FROM tunnels t JOIN tunnel_routes r ON r.tunnel_id=t.id WHERE ($2='' OR t.id=$2) AND ($3='' OR r.id=$3) AND t.desired_state='active' AND t.deleted_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>$4) AND r.desired_state='active' AND (t.stable_endpoint=$1 OR EXISTS (SELECT 1 FROM tunnel_domains d WHERE d.tunnel_id=t.id AND d.route_id=r.id AND d.deleted_at IS NULL AND EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=d.workspace_domain_id AND wd.ownership_state='verified') AND d.conflict_state='clear' AND ((r.protocol='tls' AND d.certificate_strategy='none' AND d.certificate_state='not_applicable' AND d.match_type='exact') OR (r.protocol<>'tls' AND d.certificate_state='ready')) AND (d.hostname=substring($1 from 9) OR (d.match_type='one_label_wildcard' AND substring($1 from 9) LIKE '%.'||substring(d.hostname from 3) AND substring(substring($1 from 9) from 1 for length(substring($1 from 9))-length(substring(d.hostname from 3))-1) NOT LIKE '%.%')))) ORDER BY r.priority,r.id LIMIT 1`
	err := tx.QueryRow(ctx, q, "https://"+host, id, route, now).Scan(&a.id, &a.owner, &a.mode, &a.generation, &a.accessGeneration, &a.route, &a.routeGeneration, &a.expires, &a.machine, &a.ownerTeam)
	if err != nil {
		return a, mapMissing(err)
	}
	a.kind = "tunnel"
	a.nativeMode = a.mode
	a.sessionCap = a.expires
	if err = applyNavigationGate(ctx, tx, &a); err != nil {
		return a, err
	}
	return a, nil
}

// navigationGated reports a native public preview, or a public HTTP tunnel route, whose workspace is on the Free plan
// without the operator's public_browser grant (SQL workspace_navigation_gated).
func navigationGated(ctx context.Context, tx *db.Tx, kind, id, owner, ownerTeam, route string) (bool, error) {
	var gated bool
	err := tx.QueryRow(ctx, `SELECT paperboat.workspace_navigation_gated($3,$5,$1,NULLIF($2,'')) AND ($3<>'tunnel' OR EXISTS(SELECT 1 FROM tunnel_routes WHERE id=$4 AND protocol='http'))`, owner, ownerTeam, kind, route, id).Scan(&gated)
	return gated, err
}

// applyNavigationGate makes a public route private for browser grants where its page loads sign in: on the Free plan,
// and where its owner saved a list of people (SQL public_link_limited). The grant admits the owner and that list.
func applyNavigationGate(ctx context.Context, tx *db.Tx, a *authority) error {
	if a.mode != "public" {
		return nil
	}
	var err error
	if a.planGated, err = navigationGated(ctx, tx, a.kind, a.id, a.owner, a.ownerTeam, a.route); err != nil {
		return err
	}
	a.gated = a.planGated
	if !a.gated {
		if err = tx.QueryRow(ctx, `SELECT public_link_limited($1,$2,$3,$4,NULLIF($5,'')) AND ($1<>'tunnel' OR EXISTS(SELECT 1 FROM tunnel_routes WHERE id=$3 AND protocol='http'))`, a.kind, a.id, a.route, a.owner, a.ownerTeam).Scan(&a.gated); err != nil {
			return err
		}
	}
	if a.gated {
		a.mode = "private"
	}
	return nil
}

// sessionGeneration is the generation a browser session is bound to: a tunnel's access generation (edits
// do not sign its viewers out; access changes do), a preview's stable route generation, otherwise the resource's.
func (a authority) sessionGeneration() int64 {
	if a.kind == "tunnel" {
		return a.accessGeneration
	}
	return a.generation
}

func applyPrincipal(ctx context.Context, tx *db.Tx, a authority, account string) (authority, error) {
	if resolved, handled, err := applyMachineServicePrincipal(ctx, tx, a, account); handled {
		return resolved, err
	}
	var active bool
	if err := tx.QueryRow(ctx, `SELECT (SELECT status='active' FROM users WHERE id=$1) IS TRUE AND (SELECT status='active' FROM users WHERE id=$2) IS TRUE`, account, a.owner).Scan(&active); err != nil {
		return a, err
	}
	if !active {
		return a, ErrNotAuthorized
	}
	if a.ownerTeam != "" {
		if err := teams.LockReads(ctx, tx); err != nil {
			return a, err
		}
		d, err := teams.AuthorizeTx(ctx, tx, account, a.ownerTeam, a.kind, a.id, "use")
		if err != nil {
			if err == teams.ErrForbidden || err == teams.ErrNotFound {
				return a, ErrNotAuthorized
			}
			return a, err
		}
		a.team, a.td = a.ownerTeam, d
		return a, nil
	}
	if a.mode == "private" {
		var ownerTeam *string
		if err := tx.QueryRow(ctx, `SELECT owner_team_id FROM user_machines WHERE id=$1 AND user_id=$2 AND revoked_at IS NULL AND deleted_at IS NULL`, a.machine, a.owner).Scan(&ownerTeam); err != nil {
			return a, mapMissing(err)
		}
		if ownerTeam == nil {
			if account != a.owner {
				return a, ErrNotAuthorized
			}
			return a, nil
		}
		if err := teams.LockReads(ctx, tx); err != nil {
			return a, err
		}
		d, err := teams.AuthorizeTx(ctx, tx, account, *ownerTeam, a.kind, a.id, "use")
		if err != nil {
			if err == teams.ErrForbidden || err == teams.ErrNotFound {
				return a, ErrNotAuthorized
			}
			return a, err
		}
		if d.TeamID != *ownerTeam {
			return a, ErrNotAuthorized
		}
		a.team, a.td = *ownerTeam, d
		return a, nil
	}
	if a.mode != "team" {
		return a, ErrNotAuthorized
	}
	rows, err := tx.Query(ctx, `SELECT team_id FROM team_resource_bindings WHERE resource_kind=$1 AND resource_id=$2 AND owner_account=$3 AND active ORDER BY team_id`, a.kind, a.id, a.owner)
	if err != nil {
		return a, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return a, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return a, err
	}
	var selected *authority
	for _, id := range ids {
		if err = teams.LockReads(ctx, tx); err != nil {
			return a, err
		}
		d, e := teams.AuthorizeTx(ctx, tx, account, id, a.kind, a.id, "use")
		if e == nil {
			if selected != nil {
				return a, ErrAmbiguousTeamAccess
			}
			candidate := a
			candidate.team = id
			candidate.td = d
			selected = &candidate
			continue
		}
		if e != teams.ErrForbidden && e != teams.ErrNotFound {
			return a, e
		}
	}
	if selected != nil {
		return *selected, nil
	}
	return a, ErrNotAuthorized
}

func validHost(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	u, e := url.Parse("https://" + v)
	if e != nil || u.Host != v || u.Hostname() != v || strings.ContainsAny(v, "/\\:@") || len(v) > 253 || v == "" {
		return "", ErrInvalid
	}
	return v, nil
}
func validReturn(v string) bool {
	if len(v) < 1 || len(v) > 2048 || v[0] != '/' || strings.HasPrefix(v, "//") || strings.Contains(v, "\\") {
		return false
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	u, e := url.Parse(v)
	return e == nil && !u.IsAbs() && u.Host == "" && u.User == nil
}
func secret(prefix string) (string, error) {
	var b [32]byte
	if _, e := rand.Read(b[:]); e != nil {
		return "", e
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b[:]), nil
}
func digest(v string) [32]byte { return sha256.Sum256([]byte(v)) }
func equalHash(a []byte, b [32]byte) bool {
	return len(a) == 32 && subtle.ConstantTimeCompare(a, b[:]) == 1
}
func minTime(v time.Time, rest ...time.Time) time.Time {
	for _, x := range rest {
		if x.Before(v) {
			v = x
		}
	}
	return v
}
func mapMissing(e error) error {
	if e == pgx.ErrNoRows {
		return ErrNotAuthorized
	}
	return e
}
func nullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}
func nullUint(v uint64) any {
	if v == 0 {
		return nil
	}
	return v
}
func nullInt64(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

// ConfigureSessions must be called before serving requests; existing absolute caps persist.
func (s *Service) ConfigureSessions(policy config.BrowserSessions) error {
	if err := policy.Validate(); err != nil {
		return err
	}
	s.sessionPolicy = policy
	return nil
}

func recordID(prefix string) (string, error) {
	value, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return prefix + "_" + value.String(), nil
}

// redeemDenied checks a denied transaction's host, state and handoff exactly like a granted one, then answers
// ErrAccessDenied for a name a resource owns (or a machine service's name) and ErrNotAuthorized for any other decoy
// (decoyTarget: no resource owns the name). Nothing is created; the handoff stays valid until it expires, so a reload shows the same page.
func redeemDenied(ctx context.Context, tx *db.Tx, id, host string, sh, hh [32]byte, now time.Time) error {
	var stateRaw, handoffRaw []byte
	var storedHost, kind string
	var exp, handExp time.Time
	if err := tx.QueryRow(ctx, `SELECT state_hash,handoff_hash,hostname,expires_at,handoff_expires_at,resource_kind FROM browser_access_transactions WHERE transaction_id=$1 FOR UPDATE`, id).Scan(&stateRaw, &handoffRaw, &storedHost, &exp, &handExp, &kind); err != nil {
		return mapMissing(err)
	}
	if storedHost != host || !equalHash(stateRaw, sh) || !equalHash(handoffRaw, hh) {
		return ErrNotAuthorized
	}
	if !exp.After(now) || !handExp.After(now) {
		return ErrExpired
	}
	if kind != decoyTarget(host).kind {
		return ErrAccessDenied
	}
	service, err := unclaimedMachineService(ctx, tx, host)
	switch {
	case err != nil:
		return err
	case service:
		return ErrAccessDenied
	}
	return ErrNotAuthorized
}

// unclaimedMachineService reports a machine service's name whose owner's first sign-in has not created its policy yet
// (ensureMachineServicePolicy): it exists. Every lazy policy also keeps a 'machine' row in managed_hostnames as a
// tombstone; a name whose policy ended opens for no one, owner included, so it is not one.
func unclaimedMachineService(ctx context.Context, tx *db.Tx, host string) (bool, error) {
	var service bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM managed_hostnames n JOIN user_machines m ON m.id=n.machine_id WHERE n.hostname=$1 AND n.resource_kind='machine' AND m.deleted_at IS NULL AND m.revoked_at IS NULL) AND NOT EXISTS(SELECT 1 FROM lazy_access_policies WHERE hostname=$1)`, host).Scan(&service)
	return service, err
}

// Lookup answers for a browser session at a name the edge cannot serve right now (no route there, or a refused lazy
// activation), so a signed-in visitor never reads "not found" for a name that exists. ErrExpired: the session or the
// console session it stood on is gone, sign in again. ErrNotAuthorized: no resource owns the name. ErrAccessDenied: one
// does and this account may not open it. allowed: it may, and no live machine serves it. It decides as Issue does.
func (s *Service) Lookup(ctx context.Context, token, host, returnPath string) (allowed bool, err error) {
	host, err = validHost(host)
	if err != nil {
		return false, ErrInvalid
	}
	path, err := returnRequestPath(returnPath)
	if err != nil || token == "" {
		return false, ErrInvalid
	}
	h := digest(token)
	now := s.now()
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var account, storedHost, trusted, kind, id, route string
		var version, generation int64
		if e := tx.QueryRow(ctx, `SELECT account_id,hostname,trusted_session_id,trusted_session_version,resource_kind,resource_id,route_id,resource_generation FROM browser_access_sessions WHERE token_hash=$1 AND revoked_at IS NULL AND expires_at>$2 AND absolute_expires_at>$2`, h[:], now).Scan(&account, &storedHost, &trusted, &version, &kind, &id, &route, &generation); e != nil {
			if e == pgx.ErrNoRows {
				return ErrExpired
			}
			return e
		}
		var live bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM sessions WHERE id=$1 AND user_id=$2 AND version=$3 AND revoked_at IS NULL AND expires_at>$4)`, trusted, account, version, now).Scan(&live); e != nil {
			return e
		}
		if !live || storedHost != host { // a cookie belongs to one name; another name's is no session here
			return ErrExpired
		}
		target, e := resolveBeginTarget(ctx, tx, host, path, now)
		if e != nil {
			return e
		}
		var a authority
		if target.kind == decoyTarget(host).kind {
			var service bool
			if service, e = unclaimedMachineService(ctx, tx, host); e != nil {
				return e
			}
			if !service {
				return ErrNotAuthorized
			}
			a, e = resolveAuthority(ctx, tx, host, account, now, s.MachineServiceDomain)
		} else {
			a, e = resolveBrowserBound(ctx, tx, account, host, target.kind, target.id, target.route, now)
		}
		if e == ErrNotAuthorized {
			return ErrAccessDenied
		}
		if e != nil {
			return e
		}
		// A cookie for an older binding (a replaced policy, a name that changed kind) is refused by authorize and
		// activate: sign in again for a current one, never "offline" until the cookie expires.
		if kind != target.kind || id != target.id || route != target.route || (kind != "preview" && generation != a.sessionGeneration()) {
			return ErrExpired
		}
		allowed = true
		return nil
	})
	return allowed, err
}

// refusedAuthorize logs which check refused a browser session's authorize (identifiers only, never the
// token), then returns err unchanged; the edge cannot tell the steps apart, operators can.
func refusedAuthorize(ctx context.Context, err error, step, kind, id, route, storedKind, storedID, storedRoute string) error {
	if errors.Is(err, ErrNotAuthorized) || errors.Is(err, ErrExpired) {
		slog.WarnContext(ctx, "browser authorize refused", "step", step, "kind", kind, "resource_id", id, "route_id", route, "stored_kind", storedKind, "stored_resource_id", storedID, "stored_route_id", storedRoute)
	}
	return err
}

// TunnelForRoute names the tunnel a route belongs to. A tunnel on the endpoint engine rides the machine's
// runtime carrier, so its ingress binding's tunnel_id names that carrier; the route is exact and
// server-owned, and browser grants are bound to the tunnel.
func (s *Service) TunnelForRoute(ctx context.Context, routeID string) (string, error) {
	var tunnel string
	err := s.db.SQL().QueryRowContext(ctx, `SELECT tunnel_id FROM paperboat.tunnel_routes WHERE id=$1 AND deleted_at IS NULL`, routeID).Scan(&tunnel)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotAuthorized
	}
	return tunnel, err
}
