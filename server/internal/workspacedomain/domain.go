// Package workspacedomain owns the domains a workspace adds once and then uses for any tunnel
// hostname under them (ngrok reserved domains, Vercel team domains). A domain is verified once by its
// _acme-challenge CNAME, which also delegates DNS-01 for one wildcard certificate (the domain and *.domain)
// that every hostname under it reuses. Tunnel hostnames point at the workspace domain.
// A domain for private access (PurposePrivate) instead names the workspace's machines on its own computers and phones; it never
// has a tunnel or a certificate here (private.go). The installation's admin adds private ones for every workspace (Installation).
package workspacedomain

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"log/slog"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/publicationdns"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

var (
	ErrInvalidHostname = errors.New("domain is invalid")
	ErrReserved        = errors.New("domain belongs to Paperboat")
	ErrConflict        = errors.New("domain is verified in another workspace")
	ErrNotFound        = errors.New("domain not found")
	ErrForbidden       = errors.New("only team owners and admins add or remove team domains")
	ErrInUse           = errors.New("domain is used by tunnels")
	ErrNotCovered      = errors.New("hostname is not under a domain of this workspace")
	ErrNotVerified     = errors.New("domain is not verified yet")
	ErrUnavailable     = errors.New("workspace domains are not configured on this server")
	ErrInvalidPurpose  = errors.New("domain purpose is invalid")
	ErrOtherPurpose    = errors.New("domain is already added for the other purpose")
	ErrPrivateExists   = errors.New("workspace already has a private domain")
	ErrTooMany         = errors.New("too many private domains for every workspace")
)

// Config is the server configuration the DNS instructions come from.
type Config struct {
	ChallengeZone string // Paperboat-owned zone the _acme-challenge CNAMEs point into
	RoutingBase   string // the platform tunnel wildcard base the routing CNAME points into
	// LocalDomain and SSHEndings are the names every machine already has; a private domain is neither above nor below one.
	LocalDomain string
	SSHEndings  []string
}

type Service struct {
	db  *db.DB
	cfg Config
	// installation: the domains are the installation's, and its callers have checked that the actor is one of its admins.
	installation bool
	now          func() time.Time
	// lookup answers CheckPrivateName, nameChecks bounds how many run at once; tests replace both.
	lookup     DNSLookup
	nameChecks []chan struct{}
	laneSeed   maphash.Seed
}

func New(database *db.DB, cfg Config) *Service {
	return &Service{db: database, cfg: cfg, now: func() time.Time { return time.Now().UTC() }, lookup: SystemDNS, nameChecks: newNameCheckLanes(), laneSeed: maphash.MakeSeed()}
}

// Installation is s for the domains the installation's admin adds for every workspace: private ones, one of them the default.
func (s *Service) Installation() *Service {
	installation := *s
	installation.installation = true
	return &installation
}

// Record is one DNS record the user adds at their provider.
type Record struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Value    string `json:"value"`
	Purpose  string `json:"purpose"` // verification, routing, region_routing, apex_routing or private_access
	Required bool   `json:"required"`
	// Status is RecordVerified, RecordWrongAddress, RecordMissing, RecordPending, RecordNotChecked or RecordRootCNAME.
	Status         string   `json:"record_status"`
	ObservedValues []string `json:"observed_values"`     // what DNS answers for the record's name (at most 16 per type)
	ApexNote       string   `json:"apex_note,omitempty"` // ANAME records only: what to do, or how the root name stands
	Note           string   `json:"note,omitempty"`      // server-authored guidance for a wrong record (e.g. Cloudflare proxy)
}

// Use is a tunnel hostname under the domain.
type Use struct {
	Kind             string `json:"kind"` // tunnel
	ID               string `json:"id"`
	Name             string `json:"name"` // tunnel name
	Hostname         string `json:"hostname"`
	DomainBindingID  string `json:"domain_binding_id"`
	CertificateState string `json:"certificate_state"`
}

type Failure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type View struct {
	ID        string   `json:"id"`
	Hostname  string   `json:"hostname"`
	Workspace string   `json:"workspace"`         // "" for the installation's
	Default   bool     `json:"default,omitempty"` // the installation's domain shown to workspaces without one of their own
	Purpose   string   `json:"purpose"`           // PurposeTunnels or PurposePrivate
	State     string   `json:"state"`             // pending_dns, verified, failed
	Records   []Record `json:"records"`
	Observed  []string `json:"observed_records"`
	DNSHealth string   `json:"dns_health"` // HealthHealthy, HealthWrongAddress, HealthMissing or HealthChecking
	// RoutingNote says why the routing records are not among Records yet, in one line, the same for console and pb.
	RoutingNote string   `json:"routing_note,omitempty"`
	CheckedAt   *string  `json:"last_checked_at,omitempty"`
	NextCheckAt string   `json:"next_check_at"`
	VerifiedAt  *string  `json:"verified_at,omitempty"`
	DNSFailure  *Failure `json:"dns_failure,omitempty"`
	Certificate struct {
		State     string   `json:"state"` // pending, ready, failed; not_applicable for a private domain
		ExpiresAt *string  `json:"expires_at,omitempty"`
		Failure   *Failure `json:"failure,omitempty"`
	} `json:"certificate"`
	UsedBy []Use `json:"used_by"`
	// UsedByOthers counts the uses by tunnels the viewer cannot see.
	UsedByOthers int    `json:"used_by_others"`
	CreatedAt    string `json:"created_at"`
}

func scopeOf(ctx context.Context) workspace.Scope {
	if ws, ok := workspace.FromContext(ctx); ok {
		return ws
	}
	return workspace.Scope{ID: "personal"}
}

func teamArg(ws workspace.Scope) sql.NullString {
	return sql.NullString{String: ws.TeamID, Valid: ws.TeamID != ""}
}

// owner is whose a domain is: a team's (account added it), an account's personal workspace, or with neither the installation's.
type owner struct{ account, team sql.NullString }

// owner is who account acts for: the selected workspace, or the installation.
func (s *Service) owner(ctx context.Context, account string) (owner, error) {
	if s.installation {
		return owner{}, nil
	}
	ws := scopeOf(ctx)
	return owner{account: sql.NullString{String: account, Valid: true}, team: teamArg(ws)}, workspace.Validate(ctx, s.db, account, ws)
}

// reference names the owner in the challenge target: the same one always gets the same target.
func (o owner) reference() string {
	switch {
	case o.team.Valid:
		return "team:" + o.team.String
	case o.account.Valid:
		return "account:" + o.account.String
	}
	return "installation"
}

func (o owner) has(row dbsqlc.WorkspaceDomain) bool {
	return row.OwnerTeamID == o.team && (o.team.Valid || row.AccountID == o.account)
}

var labelPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

// NormalizeHostname accepts an apex or a subdomain the user controls: no wildcard, no IP, no public suffix.
func NormalizeHostname(raw string) (string, error) {
	host := strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw)), "https://"), ".")
	ascii, err := idna.Lookup.ToASCII(host)
	if err != nil || ascii == "" || len(ascii) > 253 || net.ParseIP(ascii) != nil {
		return "", ErrInvalidHostname
	}
	labels := strings.Split(ascii, ".")
	for _, label := range labels {
		if !labelPattern.MatchString(label) {
			return "", ErrInvalidHostname
		}
	}
	if _, err := publicsuffix.EffectiveTLDPlusOne(ascii); err != nil || len(labels) < 2 {
		return "", ErrInvalidHostname
	}
	return ascii, nil
}

// requireManager allows a personal workspace's owner, or a team's owners and admins.
func requireManager(ctx context.Context, tx *db.Tx, account string, team sql.NullString) error {
	if !team.Valid {
		return nil
	}
	var allowed bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.teams t LEFT JOIN paperboat.team_members m ON m.team_id=t.team_id AND m.account_id=$2 AND m.active
 WHERE t.team_id=$1 AND t.deleted_at IS NULL AND (t.owner_account=$2 OR (m.account_id IS NOT NULL AND paperboat.team_role_allows(m.role,'settings.manage'))))`, team.String, account).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrForbidden
	}
	return nil
}

// Add claims hostname for the selected workspace. A hostname another workspace added but never verified is
// taken over: only a verified domain blocks a claim, so nobody can squat a domain they do not control.
func (s *Service) Add(ctx context.Context, account, actor, raw, purpose string) (View, error) {
	if s.cfg.ChallengeZone == "" || s.cfg.RoutingBase == "" {
		return View{}, ErrUnavailable
	}
	hostname, err := NormalizeHostname(raw)
	if err != nil {
		return View{}, err
	}
	switch {
	case purpose == PurposeTunnels && !s.installation:
	case purpose == PurposePrivate:
		if err := s.checkPrivate(hostname); err != nil {
			return View{}, err
		}
	default:
		return View{}, ErrInvalidPurpose
	}
	of, err := s.owner(ctx, account)
	if err != nil {
		return View{}, err
	}
	id, err := newID()
	if err != nil {
		return View{}, err
	}
	var row dbsqlc.WorkspaceDomain
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := requireManager(ctx, tx, account, of.team); err != nil {
			return err
		}
		q := tx.Queries()
		existing, err := q.ListWorkspaceDomainsByHostname(ctx, hostname)
		if err != nil {
			return err
		}
		if len(existing) > 0 && of.has(existing[0]) {
			if existing[0].Purpose != purpose {
				return ErrOtherPurpose
			}
			row = existing[0]
			return nil
		}
		installations, err := unreservedTx(ctx, tx, hostname, purpose)
		if err != nil {
			return err
		}
		if hostname == s.cfg.ChallengeZone || strings.HasSuffix(hostname, "."+s.cfg.ChallengeZone) ||
			hostname == s.cfg.RoutingBase || strings.HasSuffix(hostname, "."+s.cfg.RoutingBase) {
			return ErrReserved
		}
		if s.installation {
			if len(installations) == maxInstallationDomains {
				return ErrTooMany
			}
			if existing, err = q.ListWorkspaceDomainsAround(ctx, hostname); err != nil {
				return err
			}
		}
		for _, other := range existing {
			// A private domain is in use on computers while a lost record is checked again.
			if other.OwnershipState == "verified" || other.Purpose == PurposePrivate && other.VerifiedAt.Valid {
				return ErrConflict
			}
			// A name under a domain another workspace verified is that workspace's to give (Covering adds it there).
			var held bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.workspace_domains d WHERE d.ownership_state='verified' AND d.challenge_reference=$2
 AND right($1,length(d.hostname)+1)='.'||d.hostname)`, hostname, other.ChallengeReference).Scan(&held); err != nil {
				return err
			}
			if held {
				return ErrConflict
			}
			// The workspace that loses it reads so in its own log, without who took it.
			if err := auditDomain(ctx, tx, audit.Event{EventType: "domain.removed", ResourceID: other.ID,
				Reason: lostUnverified}); err != nil {
				return err
			}
			if _, err := q.DeleteWorkspaceDomain(ctx, other.ID); err != nil {
				return err
			}
		}
		if purpose == PurposePrivate && !s.installation {
			if held, err := q.GetPrivateWorkspaceDomain(ctx, of.reference()); err == nil {
				return &PrivateExistsError{Hostname: held.Hostname}
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		row, err = q.CreateWorkspaceDomain(ctx, dbsqlc.CreateWorkspaceDomainParams{ID: id, AccountID: of.account, OwnerTeamID: of.team,
			Hostname: hostname, ChallengeReference: of.reference(), Purpose: purpose, CreatedByActorID: actor, Now: s.now()})
		if err != nil {
			return err
		}
		return s.changed(ctx, tx, actor, "added", row.ID, map[string]any{"purpose": purpose})
	})
	if err != nil {
		return View{}, err
	}
	return s.view(ctx, account, row)
}

// List is a page of the workspace's domains, by hostname, and how many there are.
func (s *Service) List(ctx context.Context, account string, limit, offset int) ([]View, int, error) {
	of, err := s.owner(ctx, account)
	if err != nil {
		return nil, 0, err
	}
	total, err := s.db.Queries().CountWorkspaceDomains(ctx, dbsqlc.CountWorkspaceDomainsParams{AccountID: of.account, TeamID: of.team})
	if err != nil {
		return nil, 0, err
	}
	rows, err := s.db.Queries().ListWorkspaceDomains(ctx, dbsqlc.ListWorkspaceDomainsParams{AccountID: of.account, TeamID: of.team, RowLimit: int32(limit), RowOffset: int32(offset)})
	if err != nil {
		return nil, 0, err
	}
	views, err := s.views(ctx, account, rows)
	return views, int(total), err
}

// Search is up to limit of the workspace's domains whose hostname contains q, without their DNS records and uses.
func (s *Service) Search(ctx context.Context, account, q string, limit int) ([]View, error) {
	of, err := s.owner(ctx, account)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Queries().ListWorkspaceDomains(ctx, dbsqlc.ListWorkspaceDomainsParams{AccountID: of.account, TeamID: of.team, Q: q, RowLimit: int32(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(rows))
	for _, row := range rows {
		out = append(out, viewOf(row, nil, nil))
	}
	return out, nil
}

func (s *Service) get(ctx context.Context, account, id string) (dbsqlc.WorkspaceDomain, owner, error) {
	of, err := s.owner(ctx, account)
	if err != nil {
		return dbsqlc.WorkspaceDomain{}, of, err
	}
	row, err := s.db.Queries().GetWorkspaceDomain(ctx, dbsqlc.GetWorkspaceDomainParams{ID: id, AccountID: of.account, TeamID: of.team})
	if errors.Is(err, pgx.ErrNoRows) {
		return row, of, ErrNotFound
	}
	return row, of, err
}

func (s *Service) Get(ctx context.Context, account, id string) (View, error) {
	row, _, err := s.get(ctx, account, id)
	if err != nil {
		return View{}, err
	}
	return s.view(ctx, account, row)
}

// Check asks for a DNS check now (the console's "Check now", `pb domain verify`); the worker runs it.
func (s *Service) Check(ctx context.Context, account, id string) (View, error) {
	row, _, err := s.get(ctx, account, id)
	if err != nil {
		return View{}, err
	}
	if row, err = s.db.Queries().CheckWorkspaceDomainNow(ctx, dbsqlc.CheckWorkspaceDomainNowParams{ID: row.ID, Now: s.now()}); err != nil {
		return View{}, err
	}
	return s.view(ctx, account, row)
}

// InUseError lists where a domain is used, so removal can say what to change first.
type InUseError struct{ Uses []Use }

func (e *InUseError) Error() string { return ErrInUse.Error() }
func (e *InUseError) Unwrap() error { return ErrInUse }

// Remove deletes a domain no tunnel uses. Its certificate copies live with those hostnames, so a
// domain in use is refused with the list of uses instead of breaking them.
func (s *Service) Remove(ctx context.Context, account, id string) error {
	row, of, err := s.get(ctx, account, id)
	if err != nil {
		return err
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := requireManager(ctx, tx, account, of.team); err != nil {
			return err
		}
		// Lock the row so a hostname bound concurrently either commits first (and is listed) or waits.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM paperboat.workspace_domains WHERE id=$1 FOR UPDATE`, row.ID); err != nil {
			return err
		}
		uses, err := listUses(ctx, tx.Queries(), []string{row.ID})
		if err != nil {
			return err
		}
		if len(uses[row.ID]) > 0 {
			return &InUseError{Uses: uses[row.ID]}
		}
		if err := s.changed(ctx, tx, account, "removed", row.ID, nil); err != nil {
			return err
		}
		n, err := tx.Queries().DeleteWorkspaceDomain(ctx, row.ID)
		if err == nil && n == 0 {
			return ErrNotFound
		}
		return err
	})
}

const lostUnverified = "The domain was added somewhere else while it was not verified here."

// changed records what actor did to the domain id: in its workspace's log, or as an operator's for the installation's.
func (s *Service) changed(ctx context.Context, tx *db.Tx, actor, what, id string, metadata map[string]any) error {
	event := audit.Event{ActorUserID: actor, ActorType: audit.ActorUser, EventType: "domain." + what, ResourceID: id, Metadata: metadata}
	if s.installation {
		event.ActorType, event.EventType = audit.ActorAdmin, "private_domain."+what
	}
	return auditDomain(ctx, tx, event)
}

// auditDomain writes event about the domain ResourceID names. The database reads its workspace and hostname from the row, so
// the row must exist.
func auditDomain(ctx context.Context, tx *db.Tx, event audit.Event) error {
	event.ResourceType = "workspace_domain"
	return audit.NewWriter(nil).WriteTx(ctx, tx, event)
}

// Covering is the workspace domain a tunnel hostname lives under, looked up inside the caller's transaction (FOR SHARE, so the
// domain cannot be removed before the hostname commits). The hostname is the domain itself, one label under it, or the
// one-label wildcard *.domain: what its certificate covers. A wildcard deeper under a verified domain (*.test.example.com under
// example.com) gets test.example.com as a domain of its own, since its certificate and DNS records are that name's; the
// workspace holds that name by the verified domain above it, and the hostname waits for its records.
func Covering(ctx context.Context, tx *db.Tx, account string, team sql.NullString, hostname string) (dbsqlc.WorkspaceDomain, error) {
	base, wildcard := strings.CutPrefix(hostname, "*.")
	parent := base
	if !wildcard {
		if i := strings.IndexByte(base, '.'); i > 0 {
			parent = base[i+1:]
		}
	}
	above, err := verifiedAbove(ctx, tx, account, team, base)
	if err != nil {
		return above, err
	}
	params := dbsqlc.GetCoveringWorkspaceDomainParams{Hostname: base, Parent: parent, AccountID: account, TeamID: team}
	row, err := tx.Queries().GetCoveringWorkspaceDomain(ctx, params)
	if errors.Is(err, pgx.ErrNoRows) && wildcard && above.ID != "" {
		row, err = addChild(ctx, tx, account, above, base)
		if errors.Is(err, pgx.ErrNoRows) { // somebody else added it at the same moment
			row, err = tx.Queries().GetCoveringWorkspaceDomain(ctx, params)
		}
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ErrNotCovered
	}
	if err != nil {
		return row, err
	}
	if row.Purpose != PurposeTunnels {
		return row, ErrNotCovered
	}
	// Lock, then read the state again: a lapse committed after the lookup must refuse the binding.
	if err := tx.QueryRow(ctx, `SELECT ownership_state FROM paperboat.workspace_domains WHERE id=$1 FOR SHARE`, row.ID).Scan(&row.OwnershipState); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return row, ErrNotCovered
		}
		return row, err
	}
	if row.OwnershipState != "verified" && above.ID == "" {
		return row, ErrNotVerified
	}
	return row, nil
}

// verifiedAbove is the workspace's verified domain that hostname is or is under, the closest one, locked; empty without one. A
// name another workspace verified as a domain of its own is that workspace's, with all under it, also under a domain of this one.
func verifiedAbove(ctx context.Context, tx *db.Tx, account string, team sql.NullString, hostname string) (dbsqlc.WorkspaceDomain, error) {
	names := []string{hostname}
	for rest := hostname; ; {
		_, after, more := strings.Cut(rest, ".")
		if !more {
			break
		}
		names, rest = append(names, after), after
	}
	var row dbsqlc.WorkspaceDomain
	var ours bool
	err := tx.QueryRow(ctx, `SELECT id,hostname,purpose,account_id,owner_team_id,challenge_reference,
 coalesce(CASE WHEN $3::text IS NULL THEN owner_team_id IS NULL AND account_id=$2 ELSE owner_team_id=$3 END,false)
 FROM paperboat.workspace_domains WHERE hostname=ANY($1::text[]) AND ownership_state='verified' ORDER BY length(hostname) DESC LIMIT 1 FOR SHARE`, names, account, team).
		Scan(&row.ID, &row.Hostname, &row.Purpose, &row.AccountID, &row.OwnerTeamID, &row.ChallengeReference, &ours)
	if errors.Is(err, pgx.ErrNoRows) {
		return dbsqlc.WorkspaceDomain{}, nil
	}
	if err != nil {
		return dbsqlc.WorkspaceDomain{}, err
	}
	if !ours {
		return dbsqlc.WorkspaceDomain{}, ErrNotCovered
	}
	if row.Purpose != PurposeTunnels {
		return dbsqlc.WorkspaceDomain{}, nil
	}
	return row, nil
}

// unreservedTx fails with ErrReserved for a name of Paperboat's own, or one in (for a private domain also around) a domain of the
// installation's, which it returns.
func unreservedTx(ctx context.Context, tx *db.Tx, hostname, purpose string) ([]dbsqlc.WorkspaceDomain, error) {
	installations, err := tx.Queries().ListWorkspaceDomains(ctx, dbsqlc.ListWorkspaceDomainsParams{RowLimit: maxInstallationDomains})
	if err != nil {
		return nil, err
	}
	for _, domain := range installations {
		if strings.HasSuffix("."+hostname, "."+domain.Hostname) || purpose == PurposePrivate && sshnames.Overlap(hostname, domain.Hostname) {
			return nil, ErrReserved
		}
	}
	var allowed bool
	if err := tx.QueryRow(ctx, `SELECT paperboat.selfhost_publication_hostname_allowed($1)`, hostname).Scan(&allowed); err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrReserved
	}
	return installations, nil
}

// addChild adds hostname as a domain of the workspace that verified above. Rows of workspaces that never verified it go, as
// in Add.
func addChild(ctx context.Context, tx *db.Tx, account string, above dbsqlc.WorkspaceDomain, hostname string) (dbsqlc.WorkspaceDomain, error) {
	if _, err := unreservedTx(ctx, tx, hostname, PurposeTunnels); errors.Is(err, ErrReserved) {
		return dbsqlc.WorkspaceDomain{}, ErrNotCovered
	} else if err != nil {
		return dbsqlc.WorkspaceDomain{}, err
	}
	existing, err := tx.Queries().ListWorkspaceDomainsByHostname(ctx, hostname)
	if err != nil {
		return dbsqlc.WorkspaceDomain{}, err
	}
	for _, other := range existing {
		if other.OwnershipState == "verified" || other.Purpose == PurposePrivate && other.VerifiedAt.Valid {
			return dbsqlc.WorkspaceDomain{}, ErrNotCovered
		}
		if err := auditDomain(ctx, tx, audit.Event{EventType: "domain.removed", ResourceID: other.ID, Reason: lostUnverified}); err != nil {
			return dbsqlc.WorkspaceDomain{}, err
		}
		if _, err := tx.Queries().DeleteWorkspaceDomain(ctx, other.ID); err != nil {
			return dbsqlc.WorkspaceDomain{}, err
		}
	}
	id, err := newID()
	if err != nil {
		return dbsqlc.WorkspaceDomain{}, err
	}
	row, err := tx.Queries().CreateWorkspaceDomain(ctx, dbsqlc.CreateWorkspaceDomainParams{ID: id, AccountID: above.AccountID, OwnerTeamID: above.OwnerTeamID,
		Hostname: hostname, ChallengeReference: above.ChallengeReference, Purpose: PurposeTunnels, CreatedByActorID: account, Now: time.Now().UTC()})
	if err != nil {
		return row, err
	}
	return row, auditDomain(ctx, tx, audit.Event{ActorUserID: account, ActorType: audit.ActorUser, EventType: "domain.added", ResourceID: row.ID, Metadata: map[string]any{"purpose": PurposeTunnels}})
}

func listUses(ctx context.Context, q *dbsqlc.Queries, ids []string) (map[string][]Use, error) {
	rows, err := q.ListWorkspaceDomainUses(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := map[string][]Use{}
	for _, r := range rows {
		out[r.WorkspaceDomainID] = append(out[r.WorkspaceDomainID], Use{Kind: r.Kind, ID: r.ResourceID, Name: r.ResourceName,
			Hostname: r.Hostname, DomainBindingID: r.DomainID, CertificateState: r.CertificateState})
	}
	return out, nil
}

// hideUnseen leaves out of uses the team tunnels account cannot see, and returns how many per domain. Whoever
// reads the team's policy sees all.
func (s *Service) hideUnseen(ctx context.Context, account, team string, uses map[string][]Use) (map[string]int, error) {
	hidden := map[string]int{}
	if team == "" || len(uses) == 0 {
		return hidden, nil
	}
	var all bool
	seen := []string{}
	err := s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		if all, err = teams.ReadsPolicyTx(ctx, tx, account, team); err != nil || all {
			return err
		}
		return tx.QueryRow(ctx, `SELECT coalesce(array_agg(id), '{}') FROM paperboat.listed_tunnel_ids($1,true,$2,'','','','','',NULL,NULL,NULL) AS id`, account, team).Scan(&seen)
	})
	if err != nil || all {
		return hidden, err
	}
	for domain, list := range uses {
		uses[domain] = slices.DeleteFunc(list, func(u Use) bool { return !slices.Contains(seen, u.ID) })
		hidden[domain] = len(list) - len(uses[domain])
	}
	return hidden, nil
}

func (s *Service) view(ctx context.Context, account string, row dbsqlc.WorkspaceDomain) (View, error) {
	views, err := s.views(ctx, account, []dbsqlc.WorkspaceDomain{row})
	if err != nil {
		return View{}, err
	}
	return views[0], nil
}

// views shows rows, domains of one workspace, to account.
func (s *Service) views(ctx context.Context, account string, rows []dbsqlc.WorkspaceDomain) ([]View, error) {
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	uses, err := listUses(ctx, s.db.Queries(), ids)
	if err != nil {
		return nil, err
	}
	apex, team := map[string]bool{}, ""
	for _, r := range rows {
		apex[r.ID], team = apexInUse(uses[r.ID], r.Hostname), r.OwnerTeamID.String
	}
	hidden, err := s.hideUnseen(ctx, account, team, uses)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(rows))
	waiting := []string{} // for a region's record: its owner may be adding it right now
	for _, r := range rows {
		records, err := s.Records(ctx, r, apex[r.ID])
		if err != nil {
			return nil, err
		}
		edges, err := s.edgeAddresses(ctx, r)
		if err != nil {
			return nil, err
		}
		v := viewOf(r, records, edges)
		if u := uses[r.ID]; u != nil {
			v.UsedBy = u
		}
		v.UsedByOthers = hidden[r.ID]
		out = append(out, v)
		if slices.ContainsFunc(v.Records, func(r Record) bool {
			return (r.Purpose == regionRouting || r.Purpose == privateRouting) && r.Status != RecordVerified
		}) {
			waiting = append(waiting, r.ID)
		}
	}
	if len(waiting) > 0 {
		if err := s.db.Queries().WatchWorkspaceDomains(ctx, dbsqlc.WatchWorkspaceDomainsParams{Ids: waiting, Now: s.now(), RetrySeconds: dnsRetryMin.Seconds()}); err != nil {
			slog.WarnContext(ctx, "domains lacking a record are not checked sooner", "error", err)
		}
	}
	return out, nil
}

// Records are the DNS records to add: the verification CNAME (required) and the routing records to the
// workspace's edges, for every name under the domain and for the domain itself, required only when a tunnel
// uses the domain itself (apexUsed).
func (s *Service) Records(ctx context.Context, row dbsqlc.WorkspaceDomain, apexUsed bool) ([]Record, error) {
	if row.Purpose == PurposePrivate {
		return s.privateRecords(row)
	}
	challenge, err := tunnelcert.WorkspaceChallengeTarget(row.ChallengeReference, row.Hostname, s.cfg.ChallengeZone)
	if err != nil {
		return nil, err
	}
	records := []Record{{Name: verificationName(row), Type: "CNAME", Value: challenge, Purpose: "verification", Required: true}}
	target, err := s.Target(ctx, row)
	if err != nil {
		return nil, err
	}
	if target != "" {
		records = append(records, Record{Name: "*." + row.Hostname, Type: "CNAME", Value: target, Purpose: "routing", Required: true})
	}
	regions, err := s.regionRecords(ctx, row)
	if err != nil {
		return nil, err
	}
	records = append(records, regions...)
	if target != "" {
		records = append(records, Record{Name: row.Hostname, Type: publicationdns.DomainRecordType(row.Hostname, "generic"), Value: target, Purpose: "apex_routing", Required: apexUsed})
	}
	return records, nil
}

// regionRecords send each region of the workspace's own edges its TCP and UDP visitors straight, at <region>.<domain>: the wildcard is
// one answer for every region. Also while the workspace uses Paperboat's nodes: a TCP or UDP tunnel moves to own nodes only once DNS has
// the region's record (migration 1238).
// None for a name a web tunnel has.
func (s *Service) regionRecords(ctx context.Context, row dbsqlc.WorkspaceDomain) ([]Record, error) {
	kind, id := "account", row.AccountID.String
	if row.OwnerTeamID.Valid {
		kind, id = "team", row.OwnerTeamID.String
	}
	rows, err := s.db.Pool().Query(ctx, `SELECT x.name||'.'||$3::text,paperboat.tunnel_region_label_v1($1,$2,o.region,true)||'.'||$4::text
 FROM (SELECT DISTINCT region FROM paperboat.own_node_regions_v1 WHERE scope_kind=$1 AND scope_id=$2) o
 CROSS JOIN LATERAL (SELECT rtrim(replace(o.region,'_','-'),'-') AS name) x LEFT JOIN paperboat.own_tunnel_regions_v1($1,$2) r ON r.id=o.region
 WHERE NOT paperboat.tunnel_region_name_taken_v1(x.name||'.'||$3::text) ORDER BY r.rank NULLS LAST,o.region`, kind, id, row.Hostname, s.cfg.RoutingBase)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Record, error) {
		record := Record{Type: "CNAME", Purpose: regionRouting}
		return record, r.Scan(&record.Name, &record.Value)
	})
}

// Target is the name the domain's names point at, the one of the workspace; "" while it uses its own edges and none can be reached.
func (s *Service) Target(ctx context.Context, row dbsqlc.WorkspaceDomain) (string, error) {
	var target string
	err := s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		target, err = publicationdns.WorkspaceTargetTx(ctx, tx, row.AccountID.String, row.OwnerTeamID, s.cfg.RoutingBase)
		return err
	})
	if errors.Is(err, publicationdns.ErrSelfhostPlacementRequired) {
		return "", nil // viewOf says it
	}
	return target, err
}

func viewOf(r dbsqlc.WorkspaceDomain, records []Record, edges []string) View {
	v := View{ID: r.ID, Hostname: r.Hostname, Workspace: "personal", Default: r.IsDefault, Purpose: r.Purpose, Records: records, UsedBy: []Use{}, CreatedAt: r.CreatedAt.UTC().Format(time.RFC3339)}
	if r.OwnerTeamID.Valid {
		v.Workspace = r.OwnerTeamID.String
	} else if !r.AccountID.Valid {
		v.Workspace = "" // every one
	}
	switch r.OwnershipState {
	case "verified":
		v.State = "verified"
	case "failed":
		v.State = "failed"
	default:
		v.State = "pending_dns"
	}
	if json.Unmarshal(r.ObservedRecords, &v.Observed) != nil || v.Observed == nil {
		v.Observed = []string{}
	}
	v.DNSHealth = applyStatus(r, v.Records, v.Observed, edges)
	if r.Purpose != PurposePrivate && len(records) > 0 && !slices.ContainsFunc(records, func(r Record) bool { return r.Purpose == "routing" }) {
		v.RoutingNote = "None of your own nodes can be reached from the internet yet, so the records that send visitors to them are not listed. A new node is checked within a minute; its page under Network shows which ports are closed."
	}
	stamp := func(t sql.NullTime) *string {
		if !t.Valid {
			return nil
		}
		value := t.Time.UTC().Format(time.RFC3339)
		return &value
	}
	v.CheckedAt, v.VerifiedAt = stamp(r.DnsLastCheckedAt), stamp(r.VerifiedAt)
	v.NextCheckAt = r.DnsNextCheckAt.UTC().Format(time.RFC3339)
	if r.DnsFailureCode.Valid && r.OwnershipState != "verified" {
		v.DNSFailure = &Failure{Code: r.DnsFailureCode.String, Message: dnsFailureMessage(r.DnsFailureCode.String, verificationName(r))}
	}
	v.Certificate.State = r.CertificateState
	if r.Purpose == PurposePrivate {
		v.Certificate.State = "not_applicable" // each computer and phone has its own
	}
	v.Certificate.ExpiresAt = stamp(r.CertificateExpiresAt)
	if r.CertificateFailureCode.Valid {
		v.Certificate.Failure = &Failure{Code: r.CertificateFailureCode.String, Message: CertificateFailureMessage(r.CertificateFailureCode.String)}
	}
	return v
}

func dnsFailureMessage(code, name string) string {
	switch code {
	case "dns_not_found":
		return fmt.Sprintf("No CNAME at %s yet. Add the verification record; new records can take a few minutes to appear.", name)
	case "wrong_record":
		return fmt.Sprintf("%s points somewhere else. Change it to the verification value shown.", name)
	default:
		return "DNS could not be checked. Paperboat checks again automatically."
	}
}

// CertificateFailureMessage is the plain reason behind a certificate failure code.
func CertificateFailureMessage(code string) string {
	switch code {
	case "caa_blocked":
		return "A CAA record on the domain does not allow Let’s Encrypt. Add letsencrypt.org to it or remove it."
	case "issuer_rate_limited":
		return "Let’s Encrypt is rate limiting this domain. Paperboat retries automatically."
	case "dns_challenge_pending", "dns_challenge_unavailable":
		return "The certificate check could not read the verification record. Keep the _acme-challenge CNAME in place; Paperboat retries."
	case "workspace_certificate_pending":
		return "The domain's certificate is not ready yet. Paperboat retries automatically."
	case "edge_certificate_not_ready", "edge_certificate_distribution_unavailable":
		return "The certificate could not be sent to every region yet. Paperboat retries automatically."
	default:
		return "Getting a certificate failed. Paperboat retries automatically."
	}
}

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "wsd_" + hex.EncodeToString(b[:]), nil
}
