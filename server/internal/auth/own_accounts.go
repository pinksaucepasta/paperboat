package auth

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/ipblocks"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
)

// Browser sessions of a server with its own accounts. Package signin proves who somebody is; the session is made here, and
// every request checks it as it checks one a provider stands behind.

// UseOwnAccounts makes sign-ins last as long as the sign-in rules say, counted from the sign-in.
func (s *Service) UseOwnAccounts() { s.ownAccounts = true }

// CreateOwnSessionTx signs userID in on this browser. method is that of sessions.method (migration 1349).
func (s *Service) CreateOwnSessionTx(ctx context.Context, tx *db.Tx, userID, method string) (Session, error) {
	rules, err := signinrules.Read(ctx, tx)
	if err != nil {
		return Session{}, err
	}
	return s.createSessionTx(ctx, tx, userID, method, rules.Lifetime())
}

// CompanyMethod is how sessions.method (migration 1349) of every session that the company of team opened begins.
func CompanyMethod(team string) string { return "company:" + url.QueryEscape(team) + ":" }

// CreateCompanySessionTx signs userID in on this browser after the company sign-in of team. sid is the session's name at the
// company, empty when it gives none.
func (s *Service) CreateCompanySessionTx(ctx context.Context, tx *db.Tx, userID, team, sid string) (Session, error) {
	session, err := s.createSessionTx(ctx, tx, userID, CompanyMethod(team)+url.QueryEscape(sid), s.sessionPolicy.LoginLifetime)
	if err != nil {
		return Session{}, err
	}
	_, err = tx.Exec(ctx, `UPDATE sessions SET company_team_id=$2 WHERE id=$1`, session.ID, team)
	return session, err
}

func (s *Service) createSessionTx(ctx context.Context, tx *db.Tx, userID, method string, lifetime time.Duration) (Session, error) {
	now := s.now()
	session := Session{ID: newID("session"), UserID: userID, Token: newToken(), CSRFToken: newToken(), ExpiresAt: now.Add(lifetime), SignedInAt: now}
	hash := tokenHash(session.Token)
	if err := tx.Queries().CreateBrowserSession(ctx, dbsqlc.CreateBrowserSessionParams{ID: session.ID, UserID: userID, SessionHash: hash, CsrfHash: tokenHash(session.CSRFToken), ExpiresAt: session.ExpiresAt}); err != nil {
		return Session{}, err
	}
	client := audit.ClientFrom(ctx)
	if _, err := tx.Exec(ctx, `UPDATE sessions SET client=$2,address=$3,method=$4,last_seen_at=now() WHERE id=$1`, session.ID, BrowserName(client.UserAgent), client.IP, method); err != nil {
		return Session{}, err
	}
	provider, _, _ := strings.Cut(method, ":") // without the session's name there
	return session, s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "user.signed_in", ResourceType: "user", ResourceID: userID,
		IdempotencyKey: "user.signed_in:" + userID + ":" + hash, Metadata: map[string]any{"provider": provider}})
}

// MaySignInTx refuses a person who proved who they are but may not sign in: from here, not yet (ErrWaiting), or at all.
func (s *Service) MaySignInTx(ctx context.Context, tx *db.Tx, userID string) error {
	if err := signinrules.CheckAddress(ctx, tx); err != nil {
		return err
	}
	if err := ipblocks.Check(ctx, tx, audit.ClientFrom(ctx).IP); err != nil {
		return mapIPBlocked(err)
	}
	var status, canonical string
	if err := tx.QueryRow(ctx, `SELECT status,paperboat.canonical_email_address(primary_email) FROM users WHERE id=$1`, userID).Scan(&status, &canonical); err != nil {
		return err
	}
	if status != "active" && status != StatusWaiting {
		return ErrAccountBanned
	}
	if err := checkNotBanned(ctx, tx, userID, canonical, userID); err != nil {
		return err
	}
	if status == StatusWaiting {
		return ErrWaiting
	}
	return nil
}

// MapIPBlocked is mapIPBlocked for package signin.
func MapIPBlocked(err error) error { return mapIPBlocked(err) }

// SetSignUpCookie marks the browser that asked for an account: the mailed link needs no password there.
func (s *Service) SetSignUpCookie(w http.ResponseWriter, value string) {
	http.SetCookie(w, &http.Cookie{Name: s.oauthStateCookieName(), Value: value, Path: "/", HttpOnly: true, Secure: s.cookieSecure, SameSite: http.SameSiteLaxMode, MaxAge: 3600})
}

// SessionCookie is the secret of the browser's sign-in, finished or not; "" without one.
func (s *Service) SessionCookie(r *http.Request) string {
	cookie, err := singleCookie(r, s.sessionCookieName())
	if err != nil {
		return ""
	}
	return cookie.Value
}

// ProviderCookie binds a trip to a provider to the browser that started it.
func (s *Service) ProviderCookie(r *http.Request) string {
	cookie, err := singleCookie(r, s.oauthStateCookieName())
	if err != nil {
		return ""
	}
	return cookie.Value
}

// BrowserName is a browser and its system in words; "" when the header says neither.
func BrowserName(agent string) string {
	find := func(names ...string) string {
		for i := 0; i < len(names); i += 2 {
			if strings.Contains(agent, names[i]) {
				return names[i+1]
			}
		}
		return ""
	}
	// Order matters: Edge and Opera also say Chrome, Chrome also says Safari, Android also says Linux.
	browser := find("Edg", "Edge", "OPR/", "Opera", "Firefox/", "Firefox", "FxiOS/", "Firefox", "CriOS/", "Chrome", "Chrome/", "Chrome", "Safari/", "Safari")
	system := find("iPhone", "iPhone", "iPad", "iPad", "Android", "Android", "Windows", "Windows", "Mac OS X", "macOS", "Linux", "Linux")
	switch {
	case browser == "" || system == "":
		return browser + system
	}
	return browser + " on " + system
}

// SignIn is one row where a person is signed in: the current browser on its own, or all other active sessions sharing
// the same client label (a browser and system, pb, or the phone app), showing the newest one's details and their count.
type SignIn struct {
	ID        string     `json:"session_id"`
	Current   bool       `json:"current"`
	Client    string     `json:"client"`
	Address   string     `json:"address,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	LastSeen  *time.Time `json:"last_seen_at,omitempty"`
	ExpiresAt time.Time  `json:"expires_at"`
	Count     int        `json:"count"`
}

// signInBase is where the person $1 is signed in, with the current session $2 in its own group and every other session
// grouped by client label. $3 is the own-accounts creation cutoff (nil when unused). A computer's own login belongs to
// the computer and ends with it, so it is not here.
const signInBase = `WITH raw AS (
 SELECT id,client,address,created_at,last_seen_at,expires_at,
  (id=$2) AS current,
  coalesce(last_seen_at,created_at) AS used_at,
  CASE WHEN id=$2 THEN '0:'||id ELSE '1:'||client END AS grp
 FROM (
  SELECT id,client,address,created_at,last_seen_at,expires_at FROM paperboat.sessions WHERE user_id=$1 AND revoked_at IS NULL AND expires_at>now()
  UNION ALL SELECT c.id,c.client_label,'',c.created_at,c.last_used_at,max(t.expires_at) FROM paperboat.cli_client_sessions c JOIN paperboat.cli_refresh_tokens t ON t.cli_client_session_id=c.id AND t.state='active' AND t.expires_at>now()
   WHERE c.user_id=$1 AND c.state='active' AND c.user_machine_id IS NULL AND c.api_token_id IS NULL AND c.recipe_id IS NULL
    AND ($3::timestamptz IS NULL OR c.created_at>$3) GROUP BY c.id
 ) s
)`

// SignIns is a page of where the person is signed in, grouped by client label with current first and newest use first,
// and how many grouped rows there are, read in one query so total and rows share one snapshot.
func (s *Service) SignIns(ctx context.Context, userID, current string, limit, offset int) ([]SignIn, int, error) {
	var cutoff *time.Time
	if s.ownAccounts {
		rules, err := signinrules.Read(ctx, s.db.Pool())
		if err != nil {
			return nil, 0, err
		}
		t := s.now().Add(-rules.Lifetime())
		cutoff = &t
	}
	rows, err := s.db.Pool().Query(ctx, signInBase+`, grouped AS (
 SELECT id,current,client,address,created_at,last_seen_at,expires_at,used_at,
  row_number() OVER (PARTITION BY grp ORDER BY used_at DESC,id DESC) AS rn,
  count(*) OVER (PARTITION BY grp)::int AS cnt
 FROM raw
),
final AS (
 SELECT id,current,client,address,created_at,last_seen_at,expires_at,used_at,cnt FROM grouped WHERE rn=1
),
totals AS (
 SELECT count(*)::int AS total FROM final
),
page AS (
 SELECT id,current,client,address,created_at,last_seen_at,expires_at,used_at,cnt FROM final
 ORDER BY current DESC,used_at DESC,id DESC LIMIT $4 OFFSET $5
)
SELECT totals.total,p.id,p.current,p.client,p.address,p.created_at,p.last_seen_at,p.expires_at,p.cnt
FROM totals LEFT JOIN page p ON true
ORDER BY p.current DESC,p.used_at DESC,p.id DESC`, userID, current, cutoff, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	total := 0
	out := []SignIn{}
	for rows.Next() {
		var id, client, address *string
		var isCurrent *bool
		var createdAt, expiresAt *time.Time
		var lastSeen *time.Time
		var count *int
		if err = rows.Scan(&total, &id, &isCurrent, &client, &address, &createdAt, &lastSeen, &expiresAt, &count); err != nil {
			return nil, 0, err
		}
		if id == nil {
			continue
		}
		out = append(out, SignIn{
			ID:        *id,
			Current:   *isCurrent,
			Client:    *client,
			Address:   *address,
			CreatedAt: *createdAt,
			LastSeen:  lastSeen,
			ExpiresAt: *expiresAt,
			Count:     *count,
		})
	}
	return out, total, rows.Err()
}

// EndSignInGroupTx ends every active sign-in of userID except keep that shares the client label of id; false: id is not
// an active non-current sign-in of userID.
func (s *DeviceService) EndSignInGroupTx(ctx context.Context, tx *db.Tx, userID, keep, id string) (bool, error) {
	if id == keep {
		return false, nil
	}
	var client string
	err := tx.QueryRow(ctx, `SELECT client FROM paperboat.sessions WHERE id=$2 AND user_id=$1 AND revoked_at IS NULL AND expires_at>now()
 UNION ALL SELECT c.client_label FROM paperboat.cli_client_sessions c WHERE c.id=$2 AND c.user_id=$1 AND c.state='active' AND c.user_machine_id IS NULL AND c.api_token_id IS NULL AND c.recipe_id IS NULL
 LIMIT 1`, userID, id).Scan(&client)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	browsers, err := tx.Exec(ctx, `UPDATE sessions SET revoked_at=now(),updated_at=now(),version=version+1 WHERE user_id=$1 AND id<>$2 AND client=$3 AND revoked_at IS NULL AND expires_at>now()`, userID, keep, client)
	if err != nil {
		return false, err
	}
	if browsers.RowsAffected() > 0 {
		if err = s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "user.signed_out", ResourceType: "user", ResourceID: userID, Metadata: map[string]any{"count": browsers.RowsAffected()}}); err != nil {
			return false, err
		}
	}
	rows, err := tx.Query(ctx, `SELECT id FROM cli_client_sessions WHERE user_id=$1 AND state='active' AND user_machine_id IS NULL AND api_token_id IS NULL AND recipe_id IS NULL AND id<>$2 AND client_label=$3 ORDER BY id`, userID, keep, client)
	if err != nil {
		return false, err
	}
	var ids []string
	for rows.Next() {
		var cid string
		if err = rows.Scan(&cid); err != nil {
			rows.Close()
			return false, err
		}
		ids = append(ids, cid)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return false, err
	}
	for _, cid := range ids {
		if err = s.revokeTx(ctx, tx, cid, "user_revoked"); err != nil {
			return false, err
		}
	}
	return true, nil
}

// EndSignInTx ends one of the person's sign-ins; false: there is no such one.
func (s *DeviceService) EndSignInTx(ctx context.Context, tx *db.Tx, userID, id string) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE sessions SET revoked_at=now(),updated_at=now(),version=version+1 WHERE id=$2 AND user_id=$1 AND revoked_at IS NULL`, userID, id)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 1 { // a browser; the other sign-ins write their own event when revoked
		return true, s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "user.signed_out", ResourceType: "user", ResourceID: userID})
	}
	var mine bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM cli_client_sessions WHERE id=$2 AND user_id=$1 AND state='active' AND user_machine_id IS NULL AND api_token_id IS NULL AND recipe_id IS NULL)`, userID, id).Scan(&mine); err != nil || !mine {
		return false, err
	}
	return true, s.revokeTx(ctx, tx, id, "user_revoked")
}

// EndSignInsTx ends every sign-in of the person but the browser keep: other browsers with the links they opened, pb, the
// phone app, and what could still become a sign-in: unfinished ones, open links, trips to a provider. Joined computers, API tokens and agents stay; they are
// listed and ended on their own pages. It returns how many browsers and apps were signed in.
func (s *DeviceService) EndSignInsTx(ctx context.Context, tx *db.Tx, userID, keep string) (int, error) {
	browsers, err := tx.Exec(ctx, `UPDATE sessions SET revoked_at=now(),updated_at=now(),version=version+1 WHERE user_id=$1 AND id<>$2 AND revoked_at IS NULL AND expires_at>now()`, userID, keep)
	if err != nil {
		return 0, err
	}
	for _, query := range []string{
		`DELETE FROM pending_sign_ins WHERE user_id=$1`,
		`DELETE FROM sign_in_links WHERE user_id=$1`,
		`DELETE FROM sign_in_provider_trips WHERE user_id=$1`,
		`UPDATE device_grants SET state='denied',denied_at=now(),version=version+1 WHERE user_id=$1 AND state='approved'`,
	} {
		if _, err := tx.Exec(ctx, query, userID); err != nil {
			return 0, err
		}
	}
	ids, err := tx.Queries().ListOtherSignedInClientSessions(ctx, dbsqlc.ListOtherSignedInClientSessionsParams{UserID: userID})
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		if err = s.revokeTx(ctx, tx, id, "user_revoked_others"); err != nil {
			return 0, err
		}
	}
	return int(browsers.RowsAffected()) + len(ids), nil
}

// UseOwnAccounts keeps pb and the phone app signed in as long as the sign-in rules say, counted from their sign-in.
func (s *DeviceService) UseOwnAccounts() { s.ownAccounts = true }

// signInOverTx ends a session of pb or the phone app that is older than a sign-in may be. The login of a joined computer
// stays: computers stay connected.
func (s *DeviceService) signInOverTx(ctx context.Context, tx *db.Tx, sessionID string) (bool, error) {
	if !s.ownAccounts {
		return false, nil
	}
	rules, err := signinrules.Read(ctx, tx)
	if err != nil {
		return false, err
	}
	var over bool
	if err = tx.QueryRow(ctx, `SELECT user_machine_id IS NULL AND api_token_id IS NULL AND recipe_id IS NULL AND created_at<=$2 FROM cli_client_sessions WHERE id=$1`, sessionID, s.now().Add(-rules.Lifetime())).Scan(&over); err != nil || !over {
		return false, err
	}
	return true, s.revokeTx(ctx, tx, sessionID, "sign_in_expired")
}

// checkSignInAddress refuses pb and the phone app where people may not sign in from.
func (s *DeviceService) checkSignInAddress(ctx context.Context, tx *db.Tx) error {
	if !s.ownAccounts {
		return nil
	}
	err := signinrules.CheckAddress(ctx, tx)
	if errors.Is(err, signinrules.ErrAddress) {
		return &DeviceError{Code: "address_not_allowed"}
	}
	return err
}
