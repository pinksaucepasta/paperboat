package workspace

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/policy"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

type Item struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	Role string `json:"role"`
	// ApproveNewMachines is set for a team where an owner or admin accepts the machines this member adds.
	ApproveNewMachines bool `json:"approve_new_machines,omitempty"`
	// SSORequired is set for a team whose members need a recent SSO sign-in; SSOSignedIn tells the viewer whether
	// theirs counts (the console labels the team "Needs company sign-in" while it does not).
	SSORequired bool  `json:"sso_required,omitempty"`
	SSOSignedIn *bool `json:"sso_signed_in,omitempty"`
	// SSOSignedInUntil is when that sign-in runs out. Absent for whoever needs none: the owner, an exempt member, a token
	// or agent the team approved.
	SSOSignedInUntil *time.Time `json:"sso_signed_in_until,omitempty"`
	// DefaultAccess is who can open a new tunnel when its creator does not choose (the policy file's
	// default_access, resolved), so the create forms start from it.
	DefaultAccess policy.DefaultAccess `json:"default_access"`
	// MachineDomains are the domains its machines' names work under, all at the same time. The first is the one to show: clients
	// take this order as it is (machineDomains).
	MachineDomains []string `json:"machine_domains,omitempty"`
}

type Service struct {
	db          *db.DB
	localDomain string // the server's own local access domain
}

func New(database *db.DB, localDomain string) *Service {
	return &Service{db: database, localDomain: localDomain}
}

func (s *Service) Validate(ctx context.Context, account string, scope Scope) error {
	if s == nil || s.db == nil {
		return ErrForbidden
	}
	return Validate(ctx, s.db, account, scope)
}

func (s *Service) List(ctx context.Context, account string) ([]Item, error) {
	if s == nil || s.db == nil {
		return nil, ErrForbidden
	}
	out := []Item{{ID: "personal", Name: "Personal", Kind: "personal", Role: "owner"}}
	// A read of one snapshot, without the server-wide team lock (see Validate).
	err := s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = out[:1] // a replay starts over (InReadOnlySnapshot)
		var active bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND status='active')`, account).Scan(&active); err != nil {
			return err
		}
		if !active {
			return ErrForbidden
		}
		rows, err := tx.Query(ctx, `SELECT t.team_id,coalesce(t.display_name,t.team_id),CASE WHEN t.owner_account=$1 THEN 'owner' ELSE m.role END,`+teams.WaitsForApprovalSQL+`,
			t.sso_required,CASE WHEN t.sso_required THEN team_member_sso_ok(t.team_id,$1) END,
			CASE WHEN t.sso_required AND t.owner_account<>$1 AND NOT m.sso_exempt AND split_part(coalesce(current_setting('paperboat.credential',true),''),' ',1)<>$1
				AND m.sso_verified_at>now()-make_interval(secs=>t.sso_session_seconds) THEN m.sso_verified_at+make_interval(secs=>t.sso_session_seconds) END
			FROM teams t JOIN team_members m USING(team_id)
			WHERE m.account_id=$1 AND m.active AND t.deleted_at IS NULL AND NOT t.suspended
			ORDER BY t.team_id LIMIT $2`, account, teams.MaximumTeamsPerAccount()+1)
		if err != nil {
			return err
		}
		for rows.Next() {
			var teamID, name, role string
			var approve, ssoRequired bool
			var ssoSignedIn *bool
			var ssoUntil *time.Time
			if err := rows.Scan(&teamID, &name, &role, &approve, &ssoRequired, &ssoSignedIn, &ssoUntil); err != nil {
				rows.Close()
				return err
			}
			out = append(out, Item{ID: teamID, Name: name, Kind: "team", Role: role, ApproveNewMachines: approve, SSORequired: ssoRequired, SSOSignedIn: ssoSignedIn, SSOSignedInUntil: ssoUntil})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(out)-1 > teams.MaximumTeamsPerAccount() {
			return teams.ErrLimit
		}
		ids := make([]string, 0, len(out)-1)
		for _, item := range out[1:] {
			ids = append(ids, item.ID)
		}
		defaults, err := teams.DefaultAccessTx(ctx, tx, account, ids)
		if err != nil {
			return err
		}
		out[0].DefaultAccess = defaults[""]
		for i := range out[1:] {
			out[i+1].DefaultAccess = defaults[out[i+1].ID]
		}
		return s.machineDomains(ctx, tx, account, out)
	})
	return out, err
}

// machineDomains fills in each workspace's domains. The one place that decides which is shown: the workspace's own, else the
// default of the server's admin, else the server's. Only domains public DNS sends to a computer's own Paperboat are listed.
// items[0] is the account's personal workspace.
func (s *Service) machineDomains(ctx context.Context, tx *db.Tx, account string, items []Item) error {
	if s.localDomain == "" {
		return nil
	}
	references := []string{"installation"}
	for i, item := range items {
		reference := "team:" + item.ID
		if i == 0 {
			reference = "account:" + account
		}
		references = append(references, reference)
	}
	rows, err := tx.Query(ctx, `SELECT challenge_reference,hostname,is_default FROM workspace_domains
 WHERE challenge_reference=ANY($1) AND purpose='private' AND verified_at IS NOT NULL AND private_ready ORDER BY hostname`, references)
	if err != nil {
		return err
	}
	own, chosen, others := map[string]string{}, []string(nil), []string(nil)
	var reference, hostname string
	var isDefault bool
	_, err = pgx.ForEachRow(rows, []any{&reference, &hostname, &isDefault}, func() error {
		switch {
		case sshnames.Overlap(hostname, s.localDomain): // the server's settings changed to a name around it since
		case reference != "installation":
			own[reference] = hostname
		case isDefault:
			chosen = []string{hostname}
		default:
			others = append(others, hostname)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for i := range items {
		if hostname, ok := own[references[i+1]]; ok {
			items[i].MachineDomains = append(items[i].MachineDomains, hostname)
		}
		items[i].MachineDomains = slices.Concat(items[i].MachineDomains, chosen, []string{s.localDomain}, others)
	}
	return nil
}
