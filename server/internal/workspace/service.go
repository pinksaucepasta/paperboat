package workspace

import (
	"context"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

type Item struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	Role string `json:"role"`
	// ApproveNewMachines is set for a team that asks an owner or admin to accept machines members add.
	ApproveNewMachines bool `json:"approve_new_machines,omitempty"`
	// SSORequired is set for a team whose members need a recent SSO sign-in; SSOSignedIn tells the viewer whether
	// theirs counts (the console labels the team "Needs SSO sign-in" while it does not).
	SSORequired bool  `json:"sso_required,omitempty"`
	SSOSignedIn *bool `json:"sso_signed_in,omitempty"`
	// DefaultAccess is who can open a new preview or tunnel when its creator does not choose (the policy file's
	// default_access, resolved), so the create forms start from it.
	DefaultAccess policy.DefaultAccess `json:"default_access"`
	// PrivateDomain is the workspace's own domain for its machines' private names, next to the server's; PrivateDomainReady:
	// public DNS sends them to a computer's own Paperboat. A phone answers them itself and needs no DNS record.
	PrivateDomain      string `json:"private_domain,omitempty"`
	PrivateDomainReady bool   `json:"private_domain_ready,omitempty"`
}

type Service struct{ db *db.DB }

func New(database *db.DB) *Service { return &Service{db: database} }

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
		rows, err := tx.Query(ctx, `SELECT t.team_id,coalesce(t.display_name,t.team_id),CASE WHEN t.owner_account=$1 THEN 'owner' ELSE m.role END,t.approve_new_machines,
			t.sso_required,CASE WHEN t.sso_required THEN team_member_sso_ok(t.team_id,$1) END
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
			if err := rows.Scan(&teamID, &name, &role, &approve, &ssoRequired, &ssoSignedIn); err != nil {
				rows.Close()
				return err
			}
			out = append(out, Item{ID: teamID, Name: name, Kind: "team", Role: role, ApproveNewMachines: approve, SSORequired: ssoRequired, SSOSignedIn: ssoSignedIn})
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
		return privateDomains(ctx, tx, account, out)
	})
	return out, err
}

// privateDomains fills in each workspace's private domain. items[0] is the account's personal workspace.
func privateDomains(ctx context.Context, tx *db.Tx, account string, items []Item) error {
	references, byReference := make([]string, len(items)), make(map[string]*Item, len(items))
	for i := range items {
		references[i] = "team:" + items[i].ID
		if i == 0 {
			references[i] = "account:" + account
		}
		byReference[references[i]] = &items[i]
	}
	rows, err := tx.Query(ctx, `SELECT reference,d.hostname,d.ready FROM unnest($1::text[]) reference CROSS JOIN LATERAL paperboat.workspace_private_domain(reference) d`, references)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var reference, hostname string
		var ready bool
		if err := rows.Scan(&reference, &hostname, &ready); err != nil {
			return err
		}
		byReference[reference].PrivateDomain, byReference[reference].PrivateDomainReady = hostname, ready
	}
	return rows.Err()
}
