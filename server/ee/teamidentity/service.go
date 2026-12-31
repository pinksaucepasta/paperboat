// Package teamidentity is team SSO and directory sync (PLAN F19-02..06) through WorkOS: one WorkOS
// organization per team that sets it up, self-serve setup in the WorkOS Admin Portal, state read
// from the WorkOS Events API, Require SSO with break-glass exemptions, and member provisioning.
package teamidentity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

var (
	ErrNotConfigured     = errors.New("SSO is not configured on this server")
	ErrDirectoryTooLarge = errors.New("the directory has more users than one team can sync")
	ErrForbidden         = errors.New("your team role cannot manage SSO and directory sync")
	ErrNotFound          = errors.New("team not found")
	ErrInvalid           = errors.New("invalid SSO or directory setting")
	ErrNeedsSAMLAddon    = errors.New("SAML needs the SAML add-on")
	ErrNotReady          = errors.New("connect an identity provider and verify a domain before requiring SSO")
	ErrExemptLimit       = errors.New("too many SSO-exempt members")
	// ErrOrganizationTaken: the provider returned an organization another team is linked to.
	ErrOrganizationTaken = errors.New("the SSO organization for this team is linked to another team")
)

// ReviewRequired is returned when a change (turning on Require SSO, turning off private accounts)
// would lock members out; the caller confirms by sending Digest back.
type ReviewRequired struct {
	Members []ReviewMember `json:"members"`
	// Access are the members' API tokens and AI agents that wait for their person's approval then (Require SSO only).
	Access []ReviewAccess `json:"access"`
	Digest string         `json:"digest"`
}

type ReviewMember struct {
	AccountID string `json:"account_id"`
	Email     string `json:"email"`
}

// ReviewAccess is one API token (kind token) or connected AI agent (kind agent).
type ReviewAccess struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	AccountID string `json:"account_id"`
	Email     string `json:"email"`
}

func (r *ReviewRequired) Error() string {
	return "this change locks people out; review and confirm"
}

// SeatChanger buys seats as the team owner when provisioning needs them (billing.ChangeSeats).
type SeatChanger interface {
	EnsureSeats(ctx context.Context, owner, team string, quantity int, key string) error
}

type Service struct {
	db        *db.DB
	workos    WorkOS
	cfg       config.Business
	returnURL string
	seats     SeatChanger
	company   *Company // nil: teams have no provider of their own here
	// invitationLifetime (seconds) is the configured invitation lifetime; held directory
	// invitations get it and each reconcile renews it.
	invitationLifetime int64
}

func New(store *db.DB, workos WorkOS, cfg config.Business, invitationLifetimeSeconds int64, returnURL string, seats SeatChanger) *Service {
	return &Service{db: store, workos: workos, cfg: cfg, invitationLifetime: invitationLifetimeSeconds, returnURL: returnURL, seats: seats}
}

type Status struct {
	// Paid: the team is on a paid Team plan, which company sign-in with OpenID Connect and directory sync are part of.
	// SAMLAddon says whether it has the paid SAML add-on (or an operator's grant).
	Paid         bool      `json:"paid"`
	SAMLAddon    bool      `json:"saml_addon"`
	Organization bool      `json:"organization"`
	SSO          SSO       `json:"sso"`
	Directory    DirStatus `json:"directory"`
	CanManage    bool      `json:"can_manage"`
}

type SSO struct {
	Connections    []Connection `json:"connections"`
	Domains        []Domain     `json:"domains"`
	Required       bool         `json:"required"`
	SessionSeconds int          `json:"session_seconds"`
	SessionMin     int          `json:"session_min_seconds"`
	SessionMax     int          `json:"session_max_seconds"`
	JIT            bool         `json:"jit"`
	Exempt         []string     `json:"exempt"`
	ExemptMax      int          `json:"exempt_max"`
	// Kind is how members sign in now: oidc (the team's own provider), saml (WorkOS) or empty.
	Kind string `json:"kind"`
	// AllowPrivateAccounts lets people connect the company to an account with another address.
	AllowPrivateAccounts bool `json:"allow_private_accounts"`
	// OIDC is the provider members sign in with, OIDCUntested the settings that wait for a test sign-in.
	OIDC         *OIDCProvider `json:"oidc"`
	OIDCUntested *OIDCProvider `json:"oidc_untested"`
	// CallbackURL goes into the provider's settings; SignInURL is the team's direct link.
	CallbackURL string `json:"callback_url"`
	SignInURL   string `json:"sign_in_url"`
}

type DirStatus struct {
	Directory  *Directory  `json:"directory"`
	Users      int         `json:"users"`
	Groups     []GroupRole `json:"groups"`
	MappedOnly bool        `json:"mapped_only"`
	SyncedAt   *time.Time  `json:"synced_at,omitempty"`
	Error      string      `json:"error,omitempty"`
}

type GroupRole struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

type teamRow struct {
	owner, organization string
	sessionSeconds      *int
	required, jit       bool
	mappedOnly          bool
	paid, saml          bool
	allowPrivate        bool
	// reads: the member may read the status (audit.read).
	reads bool
}

// authorizeTx returns the team and whether account may manage it (security.manage); auditors
// may read the status. It holds the team lock for the rest of the transaction.
func authorizeTx(ctx context.Context, tx *db.Tx, account, team string, manage bool) (teamRow, bool, error) {
	t, canManage, err := teamRowTx(ctx, tx, account, team)
	if err != nil {
		return t, false, err
	}
	if err := teams.SSOGuardTx(ctx, tx, team, account); err != nil {
		return t, false, err
	}
	if !canManage && (manage || !t.reads) {
		return t, false, ErrForbidden
	}
	return t, canManage, nil
}

// teamRowTx is the team as its member account sees it, and whether the member may manage it.
func teamRowTx(ctx context.Context, tx *db.Tx, account, team string) (teamRow, bool, error) {
	var t teamRow
	if err := teams.LockFor(ctx, tx, team); err != nil {
		return t, false, err
	}
	var role *string
	err := tx.QueryRow(ctx, `SELECT t.owner_account,coalesce(t.workos_organization_id,''),t.sso_session_seconds,t.sso_required,t.sso_jit,t.directory_mapped_only,t.allow_private_accounts,team_paid_entitled(t.team_id),
 (SELECT CASE WHEN t.owner_account=$2 THEN 'owner' ELSE m.role END FROM team_members m WHERE m.team_id=t.team_id AND m.account_id=$2 AND m.active)
 FROM teams t WHERE t.team_id=$1 AND t.deleted_at IS NULL`, team, account).Scan(&t.owner, &t.organization, &t.sessionSeconds, &t.required, &t.jit, &t.mappedOnly, &t.allowPrivate, &t.paid, &role)
	if err != nil || role == nil {
		return t, false, ErrNotFound
	}
	t.reads = teams.Allowed(*role, teams.PermissionAuditRead)
	t.saml, err = planlimits.SAMLTx(ctx, tx, team)
	return t, teams.Allowed(*role, teams.PermissionSecurityManage), err
}

// Status reads the team's SSO and directory state as last synced from WorkOS.
func (s *Service) Status(ctx context.Context, account, team string) (Status, error) {
	return s.status(ctx, team, func(ctx context.Context, tx *db.Tx) (teamRow, bool, error) {
		return authorizeTx(ctx, tx, account, team, false)
	})
}

// changed answers a change that was saved with the status after it. The change itself can end the account's access
// (Require SSO switched on, its own exemption removed), and it is still told what it did.
func (s *Service) changed(ctx context.Context, account, team string) (Status, error) {
	return s.status(ctx, team, func(ctx context.Context, tx *db.Tx) (teamRow, bool, error) {
		return teamRowTx(ctx, tx, account, team)
	})
}

func (s *Service) status(ctx context.Context, team string, read func(context.Context, *db.Tx) (teamRow, bool, error)) (Status, error) {
	out := Status{}
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		t, canManage, err := read(ctx, tx)
		if err != nil {
			return err
		}
		out.CanManage, out.Organization = canManage, t.organization != ""
		out.Paid, out.SAMLAddon = t.paid, t.saml
		out.SSO = SSO{Required: t.required, JIT: t.jit, AllowPrivateAccounts: t.allowPrivate, SessionSeconds: int(s.cfg.SSOSessionDefault.Seconds()),
			SessionMin: int(s.cfg.SSOSessionMin.Seconds()), SessionMax: int(s.cfg.SSOSessionMax.Seconds()), ExemptMax: s.cfg.SSOExemptMax,
			Connections: []Connection{}, Domains: []Domain{}, Exempt: []string{}}
		if t.sessionSeconds != nil {
			out.SSO.SessionSeconds = *t.sessionSeconds
		}
		out.Directory = DirStatus{MappedOnly: t.mappedOnly, Groups: []GroupRole{}}
		if err = readExempt(ctx, tx, team, &out.SSO.Exempt); err != nil {
			return err
		}
		if err = readState(ctx, tx, team, &out); err != nil {
			return err
		}
		return s.readCompanyTx(ctx, tx, team, &out)
	})
	return out, err
}

func readExempt(ctx context.Context, tx *db.Tx, team string, out *[]string) error {
	rows, err := tx.Query(ctx, `SELECT account_id FROM team_members WHERE team_id=$1 AND active AND sso_exempt ORDER BY account_id`, team)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		*out = append(*out, id)
	}
	return rows.Err()
}

func readState(ctx context.Context, tx *db.Tx, team string, out *Status) error {
	var domains, connections, groups []byte
	var directory []byte
	var synced *time.Time
	var syncError *string
	err := tx.QueryRow(ctx, `SELECT domains,connections,directory,directory_groups,directory_users,synced_at,sync_error FROM team_identity_state WHERE team_id=$1`, team).
		Scan(&domains, &connections, &directory, &groups, &out.Directory.Users, &synced, &syncError)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // a team that never set up SSO has no state yet
	}
	if err != nil {
		return err
	}
	_ = json.Unmarshal(domains, &out.SSO.Domains)
	_ = json.Unmarshal(connections, &out.SSO.Connections)
	if len(directory) > 0 {
		_ = json.Unmarshal(directory, &out.Directory.Directory)
	}
	var all []DirectoryGroup
	_ = json.Unmarshal(groups, &all)
	roles := map[string]string{}
	rows, err := tx.Query(ctx, `SELECT group_id,role FROM team_directory_group_roles WHERE team_id=$1`, team)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, role string
		if err := rows.Scan(&id, &role); err != nil {
			rows.Close()
			return err
		}
		roles[id] = role
	}
	rows.Close()
	for _, g := range all {
		out.Directory.Groups = append(out.Directory.Groups, GroupRole{ID: g.ID, Name: g.Name, Role: roles[g.ID]})
	}
	out.Directory.SyncedAt = synced
	if syncError != nil {
		out.Directory.Error = *syncError
	}
	return rows.Err()
}

// Intents the Admin Portal supports for team setup.
var portalIntents = map[string]bool{"domain_verification": true, "sso": true, "dsync": true}

// PortalLink creates the team's WorkOS organization on first use and returns a short-lived Admin
// Portal link for one setup step. The team's IT admin finishes setup there.
func (s *Service) PortalLink(ctx context.Context, account, team, intent string) (string, error) {
	if s.workos == nil {
		return "", ErrNotConfigured
	}
	if !portalIntents[intent] {
		return "", ErrInvalid
	}
	var t teamRow
	var name string
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		if t, _, err = authorizeTx(ctx, tx, account, team, true); err != nil {
			return err
		}
		if intent == "dsync" && !t.paid {
			return ErrNeedsPlan
		}
		if intent != "dsync" {
			if !t.saml {
				return ErrNeedsSAMLAddon
			}
			live, err := provider(ctx, tx, team, true)
			if err != nil {
				return err
			}
			if live != nil {
				return ErrOIDCActive
			}
		}
		return tx.QueryRow(ctx, `SELECT coalesce(display_name,team_id) FROM teams WHERE team_id=$1`, team).Scan(&name)
	})
	if err != nil {
		return "", err
	}
	if t.organization == "" {
		// The idempotency key makes a retried creation return the same organization.
		org, err := s.workos.CreateOrganization(ctx, name, team, "paperboat-team-org-"+team)
		if err != nil {
			return "", err
		}
		// CreateOrganization may return an existing organization (same external id). Never link an
		// organization that another team holds, deleted teams included, nor link a team deleted meanwhile.
		err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			if err := teams.LockFor(ctx, tx, team); err != nil {
				return err
			}
			var holder string
			err := tx.QueryRow(ctx, `SELECT team_id FROM teams WHERE workos_organization_id=$1 AND team_id<>$2 LIMIT 1`, org, team).Scan(&holder)
			if err == nil {
				return ErrOrganizationTaken
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			tag, err := tx.Exec(ctx, `UPDATE teams SET workos_organization_id=coalesce(workos_organization_id,$2) WHERE team_id=$1 AND deleted_at IS NULL`, team, org)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return ErrNotFound
			}
			if _, err = tx.Exec(ctx, `INSERT INTO team_identity_state(team_id) VALUES($1) ON CONFLICT DO NOTHING`, team); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `SELECT workos_organization_id FROM teams WHERE team_id=$1`, team).Scan(&t.organization)
		})
		if isUniqueViolation(err) { // another team linked it between the check and the update
			return "", ErrOrganizationTaken
		}
		if err != nil {
			return "", err
		}
	}
	link, err := s.workos.PortalLink(ctx, t.organization, intent, s.returnURL+"?team="+url.QueryEscape(team)+"&tab=security")
	if err != nil {
		return "", err
	}
	return link, s.record(ctx, account, team, "sso.setup_opened", map[string]any{"intent": intent})
}

// SSOSettings changes Require SSO, the SSO session length, JIT provisioning and private accounts. Turning Require
// SSO on, or private accounts off, returns *ReviewRequired unless Confirm is the digest of the members who would lose access.
type SSOSettings struct {
	Required       *bool `json:"required,omitempty"`
	SessionSeconds *int  `json:"session_seconds,omitempty"`
	JIT            *bool `json:"jit,omitempty"`
	// AllowPrivateAccounts, see SSO.
	AllowPrivateAccounts *bool  `json:"allow_private_accounts,omitempty"`
	Confirm              string `json:"confirm,omitempty"`
}

func (s *Service) UpdateSSO(ctx context.Context, account, team string, in SSOSettings) (Status, error) {
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		t, _, err := authorizeTx(ctx, tx, account, team, true)
		if err != nil {
			return err
		}
		session := int(s.cfg.SSOSessionDefault.Seconds())
		if t.sessionSeconds != nil {
			session = *t.sessionSeconds
		}
		sessionBefore := session
		if in.SessionSeconds != nil {
			if *in.SessionSeconds < int(s.cfg.SSOSessionMin.Seconds()) || *in.SessionSeconds > int(s.cfg.SSOSessionMax.Seconds()) {
				return ErrInvalid
			}
			session = *in.SessionSeconds
		}
		required, jit, private := t.required, t.jit, t.allowPrivate
		if in.AllowPrivateAccounts != nil {
			private = *in.AllowPrivateAccounts
		}
		if in.JIT != nil {
			jit = *in.JIT
		}
		if in.Required != nil {
			required = *in.Required
		}
		if t.allowPrivate && !private {
			if required && !t.required {
				return ErrOneReviewAtATime // each change shows its own list
			}
			if err = refusePrivateTx(ctx, tx, team, in.Confirm); err != nil {
				return err
			}
		}
		if required && !t.required {
			if err = s.readyForRequiredTx(ctx, tx, team, t); err != nil {
				return err
			}
			if err = reviewTx(ctx, tx, team, session, s.agentLifetime(), in.Confirm); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, `UPDATE teams SET sso_required=$2,sso_session_seconds=$3,sso_jit=$4,allow_private_accounts=$5,generation=generation+1 WHERE team_id=$1`, team, required, session, jit, private); err != nil {
			return err
		}
		return teams.AuditDirectoryChangeTx(ctx, tx, account, team, "sso.settings_changed", nil,
			audit.Change{Field: "required", Before: t.required, After: required}, audit.Change{Field: "session_seconds", Before: sessionBefore, After: session},
			audit.Change{Field: "jit", Before: t.jit, After: jit}, changedPrivate(t.allowPrivate, private))
	})
	if err != nil {
		return Status{}, err
	}
	return s.changed(ctx, account, team)
}

func (s *Service) readyForRequiredTx(ctx context.Context, tx *db.Tx, team string, t teamRow) error {
	live, err := provider(ctx, tx, team, true)
	if err != nil {
		return err
	}
	var domain bool
	if live != nil { // only a provider whose test sign-in went through is live
		if !t.paid {
			return ErrNeedsPlan
		}
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_sso_domains WHERE team_id=$1 AND source='dns')`, team).Scan(&domain)
	} else {
		var active bool
		if active, err = samlActiveTx(ctx, tx, team); err == nil && active && !t.saml {
			return ErrNeedsSAMLAddon
		}
		if err == nil && active {
			err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_sso_domains WHERE team_id=$1)`, team).Scan(&domain)
		}
	}
	if err == nil && !domain {
		return ErrNotReady
	}
	return err
}

func (s *Service) agentLifetime() time.Duration {
	if s.company == nil {
		return 0
	}
	return s.company.AgentLifetime
}

// reviewTx lists the members who would lose access (not the owner, not exempt, no SSO sign-in
// within the session length), with the API tokens and agents that would, and refuses unless confirm is the digest of exactly that list.
func reviewTx(ctx context.Context, tx *db.Tx, team string, session int, agentLifetime time.Duration, confirm string) error {
	members, err := reviewMembersTx(ctx, tx, `SELECT m.account_id,u.primary_email FROM team_members m JOIN teams t USING(team_id) JOIN users u ON u.id=m.account_id
 WHERE m.team_id=$1 AND m.active AND m.account_id<>t.owner_account AND NOT m.sso_exempt
  AND (m.sso_verified_at IS NULL OR m.sso_verified_at <= now()-make_interval(secs=>$2)) ORDER BY m.account_id`, team, session)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT x.kind,x.id,x.name,x.account_id,u.primary_email FROM (
 SELECT 'token' AS kind,k.id,k.name,k.account_id FROM api_tokens k WHERE k.team_id=$1 AND k.revoked_at IS NULL AND k.expires_at>now() AND k.sso_approved_at IS NULL
 UNION ALL SELECT 'agent',a.consent_id,coalesce(a.client_name,''),a.user_id FROM mcp_authorizations a LEFT JOIN team_agents d ON d.team_id=$1 AND d.consent_id=a.consent_id
  WHERE a.revoked_at IS NULL AND a.created_at>now()-make_interval(secs=>$2) AND d.consent_id IS NULL) x
 JOIN team_members m ON m.team_id=$1 AND m.account_id=x.account_id AND m.active AND NOT m.sso_exempt
 JOIN teams t ON t.team_id=m.team_id AND t.owner_account<>m.account_id JOIN users u ON u.id=m.account_id ORDER BY x.kind DESC,x.account_id,x.id`, team, agentLifetime.Seconds())
	if err != nil {
		return err
	}
	access, err := pgx.AppendRows([]ReviewAccess{}, rows, pgx.RowToStructByPos[ReviewAccess])
	if err != nil {
		return err
	}
	return confirmed("", team, confirm, &ReviewRequired{Members: members, Access: access})
}

func reviewMembersTx(ctx context.Context, tx *db.Tx, query string, args ...any) ([]ReviewMember, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := []ReviewMember{}
	for rows.Next() {
		var m ReviewMember
		if err := rows.Scan(&m.AccountID, &m.Email); err != nil {
			return nil, err
		}
		members = append(members, m)
	}
	return members, rows.Err()
}

// confirmed refuses with the review unless confirm is the digest of exactly that list, for this change of this team.
func confirmed(change, team, confirm string, review *ReviewRequired) error {
	ids := make([]string, len(review.Members))
	for i, m := range review.Members {
		ids[i] = m.AccountID
	}
	for _, a := range review.Access {
		ids = append(ids, a.ID)
	}
	sort.Strings(ids)
	sum := sha256.Sum256([]byte(change + "\n" + team + "\n" + strings.Join(ids, "\n")))
	review.Digest = hex.EncodeToString(sum[:])
	if len(ids) > 0 && confirm != review.Digest {
		return review
	}
	return nil
}

// SetExempt marks a member SSO exempt (break-glass) or removes the mark.
func (s *Service) SetExempt(ctx context.Context, account, team, member string, exempt bool) (Status, error) {
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, _, err := authorizeTx(ctx, tx, account, team, true); err != nil {
			return err
		}
		if exempt {
			var count int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM team_members WHERE team_id=$1 AND active AND sso_exempt AND account_id<>$2`, team, member).Scan(&count); err != nil {
				return err
			}
			if count >= s.cfg.SSOExemptMax {
				return ErrExemptLimit
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE team_members SET sso_exempt=$3 WHERE team_id=$1 AND account_id=$2 AND active`, team, member, exempt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrInvalid
		}
		if _, err = tx.Exec(ctx, `UPDATE teams SET generation=generation+1 WHERE team_id=$1`, team); err != nil {
			return err
		}
		return teams.AuditDirectoryChangeTx(ctx, tx, account, team, "sso.exemption_changed", map[string]any{"target_account": member}, audit.Change{Field: "exempt", Before: !exempt, After: exempt})
	})
	if err != nil {
		return Status{}, err
	}
	return s.changed(ctx, account, team)
}

// DirectorySettings maps directory groups to roles ("" removes a mapping) and sets whether only
// members of mapped groups are provisioned.
type DirectorySettings struct {
	MappedOnly *bool             `json:"mapped_only,omitempty"`
	GroupRoles map[string]string `json:"group_roles,omitempty"`
}

func (s *Service) UpdateDirectory(ctx context.Context, account, team string, in DirectorySettings) (Status, error) {
	if len(in.GroupRoles) > 500 {
		return Status{}, ErrInvalid
	}
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		t, _, err := authorizeTx(ctx, tx, account, team, true)
		if err != nil {
			return err
		}
		mappedOnly := t.mappedOnly
		if in.MappedOnly != nil {
			mappedOnly = *in.MappedOnly
		}
		for group, role := range in.GroupRoles {
			if len(group) == 0 || len(group) > 128 {
				return ErrInvalid
			}
			if role != "" && !teams.AssignableRole(role) {
				return ErrInvalid
			}
			// Each mapping that changes is its own audit event (group and the role it now gives, "" for none), so the
			// activity log says who changed which group's role; directory_settings alone named only mapped_only.
			var previous string
			if err := tx.QueryRow(ctx, `SELECT role FROM team_directory_group_roles WHERE team_id=$1 AND group_id=$2`, team, group).Scan(&previous); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if previous != role {
				if err := teams.AuditDirectoryChangeTx(ctx, tx, account, team, "directory.group_role_changed", map[string]any{"group_id": group}, audit.Change{Field: "role", Before: previous, After: role}); err != nil {
					return err
				}
			}
			if role == "" {
				if _, err = tx.Exec(ctx, `DELETE FROM team_directory_group_roles WHERE team_id=$1 AND group_id=$2`, team, group); err != nil {
					return err
				}
				continue
			}
			if _, err = tx.Exec(ctx, `INSERT INTO team_directory_group_roles(team_id,group_id,role) VALUES($1,$2,$3) ON CONFLICT(team_id,group_id) DO UPDATE SET role=EXCLUDED.role`, team, group, role); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, `UPDATE teams SET directory_mapped_only=$2 WHERE team_id=$1`, team, mappedOnly); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE team_identity_state SET dirty=true WHERE team_id=$1`, team); err != nil {
			return err
		}
		return teams.AuditDirectoryChangeTx(ctx, tx, account, team, "directory.settings_changed", nil, audit.Change{Field: "mapped_only", Before: t.mappedOnly, After: mappedOnly})
	})
	if err != nil {
		return Status{}, err
	}
	return s.changed(ctx, account, team)
}

func (s *Service) record(ctx context.Context, account, team, action string, metadata map[string]any) error {
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		return teams.AuditDirectoryChangeTx(ctx, tx, account, team, action, metadata)
	})
}

func isUniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}
