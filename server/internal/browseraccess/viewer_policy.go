package browseraccess

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/accessrights"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/shared/viewerallow"
)

const (
	AudienceOwner          = "owner"
	AudienceTeam           = "team"
	AudienceSpecificEmails = "specific_emails"
	AudienceEmailDomain    = "email_domain"
	AudiencePublic         = "public"
)

var ErrPolicyConflict = errors.New("viewer policy generation conflict")
var ErrPolicyOwnerChanged = errors.New("viewer policy owner changed")

// ViewerPolicy is the one list of who may open a tunnel in a browser: every web route of it follows this list, also one
// added later.
type ViewerPolicy struct {
	ResourceKind     string   `json:"resource_kind"`
	ResourceID       string   `json:"resource_id"`
	OwnerAccountID   string   `json:"owner_account_id"`
	Audience         string   `json:"audience,omitempty"`
	TeamID           string   `json:"team_id,omitempty"`
	AllowedEmails    []string `json:"allowed_emails,omitempty"`
	EmailDomain      string   `json:"email_domain,omitempty"`
	Generation       int64    `json:"generation"`
	Configured       bool     `json:"configured"`
	NativeAccessMode string   `json:"native_access_mode"`
	ServingState     string   `json:"serving_state"`
	// BrowserSignInRequired is a public route on the Free plan: it needs a sign-in by the owner or the listed
	// emails/domain, or an access key.
	BrowserSignInRequired bool      `json:"browser_sign_in_required,omitempty"`
	UpdatedAt             time.Time `json:"updated_at,omitempty"`
}

type SetViewerPolicyRequest struct {
	ActorAccountID     string
	ResourceKind       string
	ResourceID         string
	Audience           string
	TeamID             string
	AllowedEmails      []string
	EmailDomain        string
	ExpectedGeneration int64
}

type policyTarget struct {
	owner, mode, ownerTeam string
	gated                  bool
}

func (s *Service) GetViewerPolicy(ctx context.Context, actor, kind, id string) (ViewerPolicy, error) {
	if actor == "" || !validPolicyResource(kind, id) {
		return ViewerPolicy{}, ErrInvalid
	}
	var out ViewerPolicy
	now := s.now()
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockReads(ctx, tx); err != nil {
			return err
		}
		target, err := loadPolicyTarget(ctx, tx, kind, id, now)
		if err != nil {
			return err
		}
		if err = requirePolicyManager(ctx, tx, actor, id, accessrights.Person(ctx), true); err != nil {
			return err
		}
		out = ViewerPolicy{ResourceKind: kind, ResourceID: id, OwnerAccountID: target.owner, NativeAccessMode: target.mode, BrowserSignInRequired: target.gated}
		if err = readViewerPolicy(ctx, tx, &out, ""); err != nil {
			return err
		}
		return setViewerPolicyServingState(ctx, tx, &out, now)
	})
	return out, err
}

func (s *Service) SetViewerPolicy(ctx context.Context, in SetViewerPolicyRequest) (ViewerPolicy, error) {
	if in.ActorAccountID == "" || !validPolicyResource(in.ResourceKind, in.ResourceID) || in.ExpectedGeneration < 0 {
		return ViewerPolicy{}, ErrInvalid
	}
	policy, err := normalizeViewerPolicy(in)
	if err != nil {
		return ViewerPolicy{}, err
	}
	now := s.now()
	var out ViewerPolicy
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// Before the resource's row, in the order every other writer takes them: the right to change the list comes from a
		// team's policy, and must not end while it is saved.
		lock := teams.LockReads
		if policy.Audience == AudienceTeam {
			lock = teams.Lock
		}
		if err := lock(ctx, tx); err != nil {
			return err
		}
		target, err := loadPolicyTarget(ctx, tx, in.ResourceKind, in.ResourceID, now)
		if err != nil {
			return err
		}
		if err = requirePolicyManager(ctx, tx, in.ActorAccountID, in.ResourceID, accessrights.Person(ctx), false); err != nil {
			return err
		}
		if policy.Audience == AudienceTeam {
			if err = requireBoundPolicyTeam(ctx, tx, in.ActorAccountID, in.ResourceKind, in.ResourceID, target.owner, policy.TeamID); err != nil {
				return err
			}
		}
		if err = ensurePolicyEdgeMode(in.ResourceKind, target.mode, policy.Audience, target.gated); err != nil {
			return err
		}
		var generation int64
		var policyOwner string
		err = tx.QueryRow(ctx, `SELECT generation,owner_account_id FROM browser_viewer_policies WHERE resource_kind=$1 AND resource_id=$2 FOR UPDATE`, in.ResourceKind, in.ResourceID).Scan(&generation, &policyOwner)
		if err != nil && err != pgx.ErrNoRows {
			return err
		}
		if err == pgx.ErrNoRows {
			generation = 0
		}
		if policyOwner != "" && policyOwner != target.owner {
			return ErrPolicyOwnerChanged
		}
		if generation != in.ExpectedGeneration {
			return ErrPolicyConflict
		}
		if generation >= 9007199254740991 {
			return ErrCapacity
		}
		if err = saveViewerPolicyTx(ctx, tx, audit.NewWriter(s.db), in.ActorAccountID, target.owner, policy, generation+1, now); err != nil {
			return err
		}
		out = ViewerPolicy{ResourceKind: in.ResourceKind, ResourceID: in.ResourceID, OwnerAccountID: target.owner, NativeAccessMode: target.mode, BrowserSignInRequired: target.gated}
		if err = readViewerPolicy(ctx, tx, &out, ""); err != nil {
			return err
		}
		return setViewerPolicyServingState(ctx, tx, &out, now)
	})
	return out, err
}

// saveViewerPolicyTx stores who may open the resource, logs it and ends every sign-in at it, so somebody taken off is out at
// once, also of a page they have open.
func saveViewerPolicyTx(ctx context.Context, tx *db.Tx, writer *audit.Writer, actor, owner string, policy ViewerPolicy, generation int64, now time.Time) error {
	_, err := tx.Exec(ctx, `
INSERT INTO browser_viewer_policies(resource_kind,resource_id,owner_account_id,audience,team_id,allowed_emails,email_domain,generation,updated_by_account,created_at,updated_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$10)
ON CONFLICT(resource_kind,resource_id) DO UPDATE SET
 owner_account_id=EXCLUDED.owner_account_id,audience=EXCLUDED.audience,team_id=EXCLUDED.team_id,
 allowed_emails=EXCLUDED.allowed_emails,email_domain=EXCLUDED.email_domain,generation=EXCLUDED.generation,
 updated_by_account=EXCLUDED.updated_by_account,updated_at=EXCLUDED.updated_at`,
		policy.ResourceKind, policy.ResourceID, owner, policy.Audience,
		nullString(policy.TeamID), policy.AllowedEmails, nullString(policy.EmailDomain), generation, actor, now)
	if err != nil {
		return err
	}
	if err = writer.WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: audit.ActorUser, EventType: "tunnel.access_changed",
		ResourceType: policy.ResourceKind, ResourceID: policy.ResourceID, Metadata: map[string]any{"audience": policy.Audience}}); err != nil {
		return err
	}
	// Sign-ins on every route of it.
	_, err = tx.Exec(ctx, `UPDATE browser_access_sessions SET revoked_at=$3 WHERE revoked_at IS NULL AND resource_kind=$1 AND resource_id=$2`, policy.ResourceKind, policy.ResourceID, now)
	return err
}

// SetRecipePeopleTx makes the list of a tunnel a recipe machine made exactly the recipe's people; none leaves its owner
// alone. A tunnel that is not private any more has no such list. It also reaches a paused tunnel. The account needs the
// right to change the list by hand; machine says that its recipe's machine asks, which cannot sign in to a team's SSO. The
// caller holds teams.LockReads or more.
func SetRecipePeopleTx(ctx context.Context, tx *db.Tx, writer *audit.Writer, account, tunnelID string, people []string, machine bool, now time.Time) error {
	in := SetViewerPolicyRequest{ResourceKind: "tunnel", ResourceID: tunnelID, Audience: AudienceOwner}
	if len(people) > 0 {
		in.Audience, in.AllowedEmails = AudienceSpecificEmails, people
	}
	policy, err := normalizeViewerPolicy(in)
	if err != nil {
		return err
	}
	var owner, mode string
	if err = tx.QueryRow(ctx, `SELECT account_id,access_mode FROM tunnels WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, tunnelID).Scan(&owner, &mode); err != nil {
		return mapMissing(err)
	}
	if mode != "private" {
		return nil
	}
	if machine {
		_, err = policyRight(ctx, tx, account, tunnelID, true, false)
	} else {
		err = requirePolicyManager(ctx, tx, account, tunnelID, true, false)
	}
	if err != nil {
		return err
	}
	var generation int64
	if err = tx.QueryRow(ctx, `SELECT coalesce((SELECT generation FROM browser_viewer_policies WHERE resource_kind='tunnel' AND resource_id=$1),0)`, tunnelID).Scan(&generation); err != nil {
		return err
	}
	return saveViewerPolicyTx(ctx, tx, writer, account, owner, policy, generation+1, now)
}

// setViewerPolicyServingState says how far the edges are with the tunnel's web routes: ready once every one is served.
func setViewerPolicyServingState(ctx context.Context, tx *db.Tx, policy *ViewerPolicy, now time.Time) error {
	var valid, ready, fencing bool
	err := tx.QueryRow(ctx, `
SELECT COALESCE(bool_and(generation>=1 AND mode IN ('public','private','team')),false),COALESCE(bool_and(ready),false),COALESCE(bool_or(fencing),false)
FROM (
 SELECT current.viewer_policy_generation AS generation,current.effective_access_mode AS mode,
        EXISTS(SELECT 1 FROM endpoint_routes er JOIN endpoint_edge_assignments x ON x.route_id=er.id
         WHERE er.tunnel_route_id=r.id AND x.desired='active' AND x.observed_ready) AS ready,
        -- Tunnels ride the endpoint engine (PLAN 3a): an edge's public decision lives at most 10 s, so a served route
        -- made private or team, or that a saved list limits, is fenced for 10 s after the change.
        (current.effective_access_mode IN ('private','team') OR COALESCE(viewer.audience<>'public',false))
         AND COALESCE(viewer.updated_at,t.updated_at)+interval '10 seconds' > $3
         AND EXISTS(SELECT 1 FROM endpoint_routes er JOIN endpoint_edge_assignments x ON x.route_id=er.id
          WHERE er.tunnel_route_id=r.id AND x.desired='active') AS fencing
 FROM tunnels t
 JOIN tunnel_routes r ON r.tunnel_id=t.id AND r.protocol='http' AND r.desired_state='active' AND r.deleted_at IS NULL
 JOIN current_tunnel_route_viewer_policy current ON current.route_id=r.id
 LEFT JOIN browser_viewer_policies viewer
   ON viewer.resource_kind='tunnel' AND viewer.resource_id=t.id AND viewer.owner_account_id=t.account_id
 WHERE t.id=$1 AND t.account_id=$2) routes`,
		policy.ResourceID, policy.OwnerAccountID, now).Scan(&valid, &ready, &fencing)
	if err != nil {
		return err
	}
	if !valid { // no web route, or one without an authority
		return ErrNotAuthorized
	}
	switch {
	case fencing:
		policy.ServingState = "fencing"
	case ready:
		policy.ServingState = "ready"
	default:
		policy.ServingState = "pending"
	}
	return nil
}

func validPolicyResource(kind, id string) bool {
	return kind == "tunnel" && id != "" && len(id) <= 128 && strings.TrimSpace(id) == id
}

func normalizeViewerPolicy(in SetViewerPolicyRequest) (ViewerPolicy, error) {
	// PostgreSQL stores allowed_emails as a non-null array. Keep the canonical
	// empty value distinct from NULL for audiences that do not use email lists.
	p := ViewerPolicy{ResourceKind: in.ResourceKind, ResourceID: in.ResourceID, Audience: in.Audience, AllowedEmails: []string{}}
	switch in.Audience {
	case AudienceOwner, AudiencePublic:
		if in.TeamID != "" || len(in.AllowedEmails) != 0 || in.EmailDomain != "" {
			return ViewerPolicy{}, ErrInvalid
		}
	case AudienceTeam:
		if in.TeamID == "" || strings.TrimSpace(in.TeamID) != in.TeamID || len(in.TeamID) > 128 || len(in.AllowedEmails) != 0 || in.EmailDomain != "" {
			return ViewerPolicy{}, ErrInvalid
		}
		p.TeamID = in.TeamID
	case AudienceSpecificEmails:
		if in.TeamID != "" || in.EmailDomain != "" {
			return ViewerPolicy{}, ErrInvalid
		}
		// Exact addresses and "*@domain" entries.
		entries, err := viewerallow.Canonical(in.AllowedEmails)
		if err != nil {
			return ViewerPolicy{}, ErrInvalid
		}
		p.AllowedEmails = entries
	case AudienceEmailDomain:
		if in.TeamID != "" || len(in.AllowedEmails) != 0 {
			return ViewerPolicy{}, ErrInvalid
		}
		domain, ok := viewerallow.Domain(in.EmailDomain)
		if !ok {
			return ViewerPolicy{}, ErrInvalid
		}
		p.EmailDomain = domain
	default:
		return ViewerPolicy{}, ErrInvalid
	}
	return p, nil
}

// loadPolicyTarget locks a running tunnel that has a web route: only those have a list of people.
func loadPolicyTarget(ctx context.Context, tx *db.Tx, kind, id string, now time.Time) (policyTarget, error) {
	var target policyTarget
	if kind != "tunnel" {
		return target, ErrInvalid
	}
	err := tx.QueryRow(ctx, `SELECT t.account_id,t.access_mode,coalesce(t.owner_team_id,'') FROM tunnels t `+joinLease+` WHERE t.id=$1 AND t.desired_state='active' AND t.deleted_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>$2) AND `+leaseServes+`$2) AND EXISTS(SELECT 1 FROM tunnel_routes r WHERE r.tunnel_id=t.id AND r.desired_state='active' AND r.deleted_at IS NULL AND r.protocol='http') FOR UPDATE OF t`, id, now).Scan(&target.owner, &target.mode, &target.ownerTeam)
	if err != nil {
		return target, mapMissing(err)
	}
	if target.mode == "public" {
		if err = tx.QueryRow(ctx, `SELECT workspace_navigation_gated('tunnel',$1,$2,NULLIF($3,''))`, id, target.owner, target.ownerTeam).Scan(&target.gated); err != nil {
			return target, err
		}
	}
	return target, nil
}

// requirePolicyManager admits a request of an account that may change the tunnel's people and make access keys, or with see
// only read them. Somebody who may as a team's owner or admin, or whose tunnel is a team's, needs that team's SSO sign-in too.
func requirePolicyManager(ctx context.Context, tx *db.Tx, actor, id string, person, see bool) error {
	right, err := policyRight(ctx, tx, actor, id, person, see)
	if err != nil {
		return err
	}
	if right.AdminTeam == "" {
		return teams.SSOCheckTunnelTx(ctx, tx, id, actor)
	}
	return teams.SSOGuardTx(ctx, tx, right.AdminTeam, actor)
}

// policyRight is the account's right itself (accessrights), which an access key it made also rests on: a key is used without
// its maker, so it does not wait for their next sign-in.
func policyRight(ctx context.Context, tx *db.Tx, actor, id string, person, see bool) (accessrights.Right, error) {
	right, _, _, _, err := tunnelstore.AccessRight(ctx, tx, actor, id, person)
	if errors.Is(err, accessrights.ErrNoRight) {
		return right, ErrNotAuthorized
	}
	if err != nil {
		return right, err
	}
	if !right.Change && !(see && right.See) {
		return right, ErrNotAuthorized
	}
	return right, nil
}

func requireBoundPolicyTeam(ctx context.Context, tx *db.Tx, actor, kind, id, owner, team string) error {
	var allowed bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(
 SELECT 1 FROM teams t JOIN users u ON u.id=$1 AND u.status='active'
 JOIN team_resource_bindings b ON b.team_id=t.team_id AND b.resource_kind=$2 AND b.resource_id=$3 AND b.owner_account=$4 AND b.active
 LEFT JOIN team_members m ON m.team_id=t.team_id AND m.account_id=$1 AND m.active
 WHERE t.team_id=$5 AND t.deleted_at IS NULL AND NOT t.suspended
  AND (t.owner_account=$1 OR m.account_id=$1)
  AND ($1=tunnel_maker($3) OR team_role_allows(CASE WHEN t.owner_account=$1 THEN 'owner' ELSE m.role END,'settings.manage'))
)`, actor, kind, id, owner, team).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrNotAuthorized
	}
	return teams.SSOGuardTx(ctx, tx, team, actor)
}

func ensurePolicyEdgeMode(kind, nativeMode, audience string, gated bool) error {
	if gated {
		// Free plan on a Paperboat-managed edge: the route stays public at the edge, which gates it, so a policy names who
		// may sign in (owner, emails, domain), never "public".
		if audience == AudiencePublic {
			return ErrPlanBrowserPublic
		}
		return nil
	}
	if kind != "tunnel" {
		return ErrInvalid
	}
	if !audienceWithinNativeMode(nativeMode, audience) {
		return ErrPolicyWidening
	}
	return nil
}

// audienceWithinNativeMode reports whether a viewer policy audience may be configured on, and admit viewers to, a
// resource of this native access mode. A public HTTP tunnel route takes every audience. A private resource takes its owner, or a
// list of the people who may sign in; it is never made public or opened to a team. A team resource takes none: its
// members' grants say who opens it, and "only its owner" is what private means.
func audienceWithinNativeMode(nativeMode, audience string) bool {
	switch nativeMode {
	case "public":
		return true
	case "private":
		return audience == AudienceOwner || audience == AudienceSpecificEmails || audience == AudienceEmailDomain
	default:
		return false
	}
}

// privateGoverningTeam is the Team whose rules a private resource's viewers must also pass: the resource's owning
// Team, or the owning machine's. Empty means a personal resource.
func privateGoverningTeam(ctx context.Context, tx *db.Tx, a authority) (string, error) {
	if a.ownerTeam != "" {
		return a.ownerTeam, nil
	}
	var team *string
	if err := tx.QueryRow(ctx, `SELECT owner_team_id FROM user_machines WHERE id=$1 AND user_id=$2 AND revoked_at IS NULL AND deleted_at IS NULL`, a.machine, a.owner).Scan(&team); err != nil {
		return "", mapMissing(err)
	}
	if team == nil {
		return "", nil
	}
	return *team, nil
}

// readViewerPolicy reads the tunnel's list. A route names the one a visitor is at: only a web route follows the list, and
// none while the tunnel is a team's (the view current_tunnel_route_viewer_policy says the same).
func readViewerPolicy(ctx context.Context, tx *db.Tx, out *ViewerPolicy, route string) error {
	err := tx.QueryRow(ctx, `SELECT audience,COALESCE(team_id,''),allowed_emails,COALESCE(email_domain,''),generation,updated_at FROM browser_viewer_policies WHERE resource_kind=$1 AND resource_id=$2 AND owner_account_id=$3
 AND ($4='' OR EXISTS(SELECT 1 FROM tunnel_routes r JOIN tunnels t ON t.id=r.tunnel_id WHERE r.id=$4 AND r.tunnel_id=$2 AND r.protocol='http' AND t.access_mode<>'team'))`, out.ResourceKind, out.ResourceID, out.OwnerAccountID, route).Scan(&out.Audience, &out.TeamID, &out.AllowedEmails, &out.EmailDomain, &out.Generation, &out.UpdatedAt)
	if err == pgx.ErrNoRows {
		out.Configured = false
		out.Generation = 0
		out.Audience = ""
		out.TeamID = ""
		out.AllowedEmails = nil
		out.EmailDomain = ""
		return nil
	}
	if err != nil {
		return err
	}
	out.Configured = true
	return nil
}

func applyViewerPolicy(ctx context.Context, tx *db.Tx, a authority, account string) (authority, error) {
	var p ViewerPolicy
	p.ResourceKind, p.ResourceID = a.kind, a.id
	p.OwnerAccountID = a.owner
	err := readViewerPolicy(ctx, tx, &p, a.route)
	if err != nil {
		return a, err
	}
	if !p.Configured {
		if a.kind == "tunnel" {
			// Route/resource edits do not revoke an unchanged viewer policy.
			if err := tx.QueryRow(ctx, `SELECT viewer_policy_generation FROM current_tunnel_route_viewer_policy WHERE route_id=$1`, a.route).Scan(&a.policyGeneration); err != nil {
				return a, err
			}
		}
		return applyPrincipal(ctx, tx, a, account)
	}
	if p.OwnerAccountID != a.owner {
		return a, ErrNotAuthorized
	}
	if a.gated {
		// A sign-in at a public link that is not open to anyone (applyNavigationGate). A "public" policy left from before the Free
		// gate means the owner only.
		if p.Audience == AudiencePublic {
			p.Audience, p.TeamID = AudienceOwner, ""
		}
	} else if a.kind == "tunnel" {
		if a.nativeMode == "" {
			a.nativeMode = a.mode
		}
		// A resource made private after a wider policy was saved keeps a stored audience that no longer
		// applies. It admits nobody but the owner.
		if a.nativeMode != "public" && !audienceWithinNativeMode(a.nativeMode, p.Audience) {
			p.Audience, p.AllowedEmails, p.EmailDomain, p.TeamID = AudienceOwner, nil, "", ""
		}
		// Rows written before these rules, or a native mode that changed since, fail closed.
		if !audienceWithinNativeMode(a.nativeMode, p.Audience) {
			return a, ErrNotAuthorized
		}
		// The audience is enforced here as a browser grant. The edge only needs
		// to know whether the route is public or requires an authenticated grant;
		// selected-team membership is not a native team grant.
		a.mode = effectiveTunnelViewerMode(p.Audience)
	}
	var actorEmail string
	var emailVerified, actorActive, ownerActive bool
	if err = tx.QueryRow(ctx, `SELECT actor.primary_email,actor.email_verified,actor.status='active',`+ownerStands+` FROM users actor WHERE actor.id=$1`, account, a.owner, a.machine).Scan(&actorEmail, &emailVerified, &actorActive, &ownerActive); err != nil {
		return a, mapMissing(err)
	}
	if !actorActive || !ownerActive {
		return a, ErrNotAuthorized
	}
	if account != a.maker {
		switch p.Audience {
		case AudiencePublic:
		case AudienceOwner:
			if !a.machineMade { // one the team's machine made is its team's own: the team's rules decide below
				return a, ErrNotAuthorized
			}
		case AudienceTeam:
			if err = teams.Lock(ctx, tx); err != nil {
				return a, err
			}
			if err = tx.QueryRow(ctx, `SELECT t.generation,m.membership_generation,b.generation
FROM teams t
JOIN team_members m ON m.team_id=t.team_id AND m.account_id=$2 AND m.active
JOIN team_resource_bindings b ON b.team_id=t.team_id
 AND b.resource_kind=$3 AND b.resource_id=$4 AND b.owner_account=$5 AND b.active
WHERE t.team_id=$1 AND t.deleted_at IS NULL AND NOT t.suspended`, p.TeamID, account, a.kind, a.id, a.owner).
				Scan(&a.policyTeamGeneration, &a.policyMembershipGeneration, &a.policyBindingGeneration); err != nil {
				if err == pgx.ErrNoRows {
					return a, ErrNotAuthorized
				}
				return a, err
			}
			a.policyTeam = p.TeamID
		case AudienceSpecificEmails:
			if !emailVerified || !viewerallow.Allows(p.AllowedEmails, actorEmail) {
				return a, ErrNotAuthorized
			}
		case AudienceEmailDomain:
			if !emailVerified {
				return a, ErrNotAuthorized
			}
			_, domain, found := strings.Cut(actorEmail, "@")
			canonical, ok := viewerallow.Domain(domain)
			if !found || !ok || canonical != p.EmailDomain {
				return a, ErrNotAuthorized
			}
		default:
			return a, ErrNotAuthorized
		}
	}
	// On a private resource that a Team governs, a listed viewer must also pass that Team's own rules: the list
	// narrows who may open it and never adds someone the Team would refuse.
	if a.kind == "tunnel" && (a.nativeMode == "private" && (account != a.maker || a.onTeamHost) || a.machineMade && p.Audience == AudienceOwner) {
		team, teamErr := privateGoverningTeam(ctx, tx, a)
		if teamErr != nil {
			return a, teamErr
		}
		if team != "" {
			native := a
			native.mode = a.nativeMode
			if native, err = applyPrincipal(ctx, tx, native, account); err != nil {
				return a, err
			}
			a.team, a.td = native.team, native.td
		}
	}
	a.policyAudience = p.Audience
	a.policyGeneration = p.Generation
	return a, nil
}

func effectiveTunnelViewerMode(audience string) string {
	switch audience {
	case AudiencePublic:
		return "public"
	case AudienceOwner, AudienceTeam, AudienceSpecificEmails, AudienceEmailDomain:
		return "private"
	default:
		return ""
	}
}

func effectiveViewerPolicyGeneration(a authority) int64 {
	if a.policyGeneration > 0 {
		return a.policyGeneration
	}
	return a.generation
}

func sameViewerPolicyTeam(a authority, team *string, teamGeneration, membershipGeneration, bindingGeneration *int64) bool {
	if a.policyTeam == "" {
		return team == nil && teamGeneration == nil && membershipGeneration == nil && bindingGeneration == nil
	}
	return team != nil && *team == a.policyTeam &&
		teamGeneration != nil && *teamGeneration == a.policyTeamGeneration &&
		membershipGeneration != nil && *membershipGeneration == a.policyMembershipGeneration &&
		bindingGeneration != nil && *bindingGeneration == a.policyBindingGeneration
}
