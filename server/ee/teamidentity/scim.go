package teamidentity

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// SCIM of a team as its admins set it up: the address and tokens for the provider, and which group gives which role.

const (
	// scimTokenPrefix starts every token; the rest is 32 random bytes. Only the hash is stored.
	scimTokenPrefix = "pbscim_"
	maxSCIMTokens   = 2
	scimPath        = "/scim/v2"
)

var (
	ErrSCIMTokens = errors.New("the team has two tokens already")
	ErrSCIMOff    = errors.New("SCIM is off for this team")
	// ErrAdminGroup: a group gives a role that the account may not give anybody.
	ErrAdminGroup = errors.New("a group makes its members admins, so only the owner can change this")
)

type SCIMToken struct {
	ID         string     `json:"id"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

// NewSCIMToken is a token at the one time it is shown.
type NewSCIMToken struct {
	Token   string `json:"token"`
	BaseURL string `json:"base_url"`
	Status  Status `json:"status"`
}

// ConfigureSCIM gives the public address of this API, below which providers reach the SCIM server.
func (s *Service) ConfigureSCIM(publicBaseURL string) {
	s.scimURL = strings.TrimRight(publicBaseURL, "/") + scimPath
}

// CreateSCIMToken makes a token, and turns SCIM on with the first one.
func (s *Service) CreateSCIMToken(ctx context.Context, account, team string) (NewSCIMToken, error) {
	out := NewSCIMToken{Token: scimTokenPrefix + credentials.Token(), BaseURL: s.scimURL}
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		t, _, err := authorizeTx(ctx, tx, account, team, true)
		if err != nil {
			return err
		}
		if !t.paid {
			return ErrNeedsPlan
		}
		var google bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_google_directory WHERE team_id=$1)`, team).Scan(&google); err != nil {
			return err
		}
		if google {
			return ErrGoogleOn
		}
		if err = onlyMissingTx(ctx, tx, team, directoryUsedSQL); err != nil {
			return err
		}
		if err = mayFillGroupsTx(ctx, tx, t, team, true); err != nil {
			return err
		}
		first, err := directoryOnTx(ctx, tx, account, team, "directory.scim_on")
		if err != nil {
			return err
		}
		what := "changed: a new token was made"
		if first {
			what = "set up"
		}
		if err = s.noticeTx(ctx, tx, account, team, noticeDirectory, what); err != nil {
			return err
		}
		if err = s.groupsChangedTx(ctx, tx, team); err != nil { // those named at sign-in count no more
			return err
		}
		var tokens int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM team_scim_tokens WHERE team_id=$1`, team).Scan(&tokens); err != nil {
			return err
		}
		if tokens >= maxSCIMTokens {
			return ErrSCIMTokens
		}
		if _, err = tx.Exec(ctx, `INSERT INTO team_scim_tokens(id,team_id,secret_hash,created_by,by_link) VALUES($1,$2,$3,$4,$5)`, "sct_"+uuid.NewString(), team, credentials.Hash(out.Token), account, setupOf(ctx) != nil); err != nil {
			return err
		}
		return teams.AuditDirectoryChangeTx(ctx, tx, account, team, "directory.token_created", nil)
	})
	if err != nil {
		return NewSCIMToken{}, err
	}
	out.Status, err = s.changed(ctx, account, team)
	return out, err
}

// mayFillGroupsTx refuses an account that may not give the role of a mapped group: with a new token, key or provider it would
// choose who is in the group. scim: the groups of the directory, or else those named at sign-in.
func mayFillGroupsTx(ctx context.Context, tx *db.Tx, t teamRow, team string, scim bool) error {
	rows, err := tx.Query(ctx, `SELECT DISTINCT role FROM team_directory_group_roles WHERE team_id=$1 AND $2=EXISTS(SELECT 1 FROM team_scim WHERE team_id=$1)`, team, scim)
	if err != nil {
		return err
	}
	roles, err := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, role := range roles {
		if !teams.MayGrantRole(t.role, role) {
			return ErrAdminGroup
		}
	}
	return err
}

// directoryOnTx turns the sync on, unless it is; first is whether it did.
func directoryOnTx(ctx context.Context, tx *db.Tx, account, team, action string) (first bool, err error) {
	tag, err := tx.Exec(ctx, `INSERT INTO team_scim(team_id) VALUES($1) ON CONFLICT DO NOTHING`, team)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	// Whoever something else managed is an ordinary member until the provider names them, and its groups mean nothing here.
	if err = teams.UnlinkDirectoryTx(ctx, tx, team); err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM team_directory_group_roles WHERE team_id=$1`, team); err != nil {
		return false, err
	}
	return true, teams.AuditDirectoryChangeTx(ctx, tx, account, team, action, nil)
}

// RemoveSCIMToken ends one token; the provider gets no answer with it from then on.
func (s *Service) RemoveSCIMToken(ctx context.Context, account, team, id string) (Status, error) {
	return s.changeSCIM(ctx, account, team, "directory.token_removed", ErrSCIMOff, `DELETE FROM team_scim_tokens WHERE team_id=$1 AND id=$2`, team, id)
}

// StopSCIM turns SCIM off and forgets what the provider said. Everybody stays, as an ordinary member.
func (s *Service) StopSCIM(ctx context.Context, account, team string) (Status, error) {
	return s.changeSCIM(ctx, account, team, "directory.scim_off", ErrSCIMOff, `DELETE FROM team_scim WHERE team_id=$1`, team)
}

func (s *Service) changeSCIM(ctx context.Context, account, team, action string, none error, change string, args ...any) (Status, error) {
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, _, err := authorizeTx(ctx, tx, account, team, true); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, change, args...)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return none
		}
		what := "changed: a token was removed"
		if action == "directory.scim_off" {
			what = "removed"
			if _, err = tx.Exec(ctx, `DELETE FROM team_company_failures WHERE team_id=$1 AND source=$2`, team, logDirectory); err != nil {
				return err
			}
			if err = teams.UnlinkDirectoryTx(ctx, tx, team); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `DELETE FROM team_directory_group_roles WHERE team_id=$1`, team); err != nil {
				return err
			}
		}
		if err = s.noticeTx(ctx, tx, account, team, noticeDirectory, what); err != nil {
			return err
		}
		if err = s.groupsChangedTx(ctx, tx, team); err != nil {
			return err
		}
		return teams.AuditDirectoryChangeTx(ctx, tx, account, team, action, nil)
	})
	if err != nil {
		return Status{}, err
	}
	return s.changed(ctx, account, team)
}

// readSCIMTx adds to out what the provider sent and how the last sync went.
func (s *Service) readSCIMTx(ctx context.Context, tx *db.Tx, team string, out *DirStatus) error {
	out.BaseURL = s.scimURL
	var problem *string
	err := tx.QueryRow(ctx, `SELECT synced_at,sync_error,(SELECT count(*) FROM team_scim_users u WHERE u.team_id=s.team_id AND u.active) FROM team_scim s WHERE team_id=$1`, team).
		Scan(&out.SyncedAt, &problem, &out.Users)
	if errors.Is(err, pgx.ErrNoRows) {
		return readSignInGroupsTx(ctx, tx, team, out)
	}
	if err != nil {
		return err
	}
	out.Enabled, out.Source = true, SourceSCIM
	var google GoogleStatus
	var readProblem string
	switch err = tx.QueryRow(ctx, `SELECT client_email,read_at,held,coalesce(read_error,'') FROM team_google_directory WHERE team_id=$1`, team).Scan(&google.ClientEmail, &google.ReadAt, &google.Held, &readProblem); {
	case err == nil:
		out.Source, out.Google = SourceGoogle, &google
		if problem == nil && readProblem != "" {
			problem = &readProblem
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	if problem != nil {
		out.Error = *problem
	}
	rows, err := tx.Query(ctx, `SELECT CASE WHEN k.by_link THEN 'Somebody with a setup link' ELSE coalesce((SELECT coalesce(nullif(u.display_name,''),u.primary_email) FROM users u WHERE u.id=k.maker AND u.status<>'deleted'),'Somebody who left') END
	 FROM (SELECT created_by AS maker,by_link FROM team_scim_tokens WHERE team_id=$1 UNION SELECT saved_by,by_link FROM team_google_directory WHERE team_id=$1) k
	 WHERE k.by_link OR k.maker<>(SELECT owner_account FROM teams WHERE team_id=$1) ORDER BY 1`, team)
	if err != nil {
		return err
	}
	if out.OthersMade, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `SELECT id,created_at,last_used_at FROM team_scim_tokens WHERE team_id=$1 ORDER BY created_at,id`, team)
	if err != nil {
		return err
	}
	if out.Tokens, err = pgx.CollectRows(rows, pgx.RowToStructByPos[SCIMToken]); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `SELECT g.id,g.name,coalesce(r.role,''),(SELECT count(*) FROM team_scim_members m WHERE m.team_id=g.team_id AND m.group_id=g.id)
	 FROM team_scim_groups g LEFT JOIN team_directory_group_roles r ON r.team_id=g.team_id AND r.group_id=g.id WHERE g.team_id=$1 ORDER BY lower(g.name)`, team)
	if err != nil {
		return err
	}
	out.Groups, err = pgx.CollectRows(rows, pgx.RowToStructByPos[GroupRole])
	return err
}

// DirectorySettings maps groups to roles ("" removes a mapping) and sets whether only members of mapped groups join.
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
			if err = setGroupRoleTx(ctx, tx, t, account, team, group, role); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, `UPDATE teams SET directory_mapped_only=$2 WHERE team_id=$1`, team, mappedOnly); err != nil {
			return err
		}
		if err = changedSCIMTx(ctx, tx, team); err != nil {
			return err
		}
		if len(in.GroupRoles) > 0 { // who is in a newly mapped Google group is read first
			if _, err = tx.Exec(ctx, `UPDATE team_google_directory SET due_at=now(),mapped_at=clock_timestamp() WHERE team_id=$1`, team); err != nil {
				return err
			}
		}
		return teams.AuditDirectoryChangeTx(ctx, tx, account, team, "directory.settings_changed", nil, audit.Change{Field: "mapped_only", Before: t.mappedOnly, After: mappedOnly})
	})
	if err != nil {
		return Status{}, err
	}
	return s.changed(ctx, account, team)
}

// setGroupRoleTx records each mapping that changes as its own event, so that the log says who changed which group's role.
func setGroupRoleTx(ctx context.Context, tx *db.Tx, t teamRow, account, team, group, role string) error {
	if !oidclogin.GroupName(group) || role != "" && !teams.AssignableRole(role) {
		return ErrInvalid
	}
	var there bool
	var previous string
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_scim_groups WHERE team_id=$1 AND id=$2) OR NOT EXISTS(SELECT 1 FROM team_scim WHERE team_id=$1)
	  AND EXISTS(SELECT 1 FROM team_oidc_providers WHERE team_id=$1 AND kind<>'google'),
	 coalesce((SELECT role FROM team_directory_group_roles WHERE team_id=$1 AND group_id=$2),'')`, team, group).Scan(&there, &previous); err != nil {
		return err
	}
	if role != "" && !there {
		return ErrInvalid // not a group of SCIM, and no provider that names groups at sign-in
	}
	if previous == role {
		return nil
	}
	if role != "" && !teams.MayGrantRole(t.role, role) || previous != "" && !teams.MayGrantRole(t.role, previous) {
		return ErrAdminGroup
	}
	if err := teams.AuditDirectoryChangeTx(ctx, tx, account, team, "directory.group_role_changed", map[string]any{"group_id": group}, audit.Change{Field: "role", Before: previous, After: role}); err != nil {
		return err
	}
	if role == "" {
		_, err := tx.Exec(ctx, `DELETE FROM team_directory_group_roles WHERE team_id=$1 AND group_id=$2`, team, group)
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO team_directory_group_roles(team_id,group_id,role) VALUES($1,$2,$3) ON CONFLICT(team_id,group_id) DO UPDATE SET role=EXCLUDED.role`, team, group, role)
	return err
}

// changedSCIMTx makes the next sync apply what the transaction changed.
func changedSCIMTx(ctx context.Context, tx *db.Tx, team string) error {
	_, err := tx.Exec(ctx, `UPDATE team_scim SET revision=revision+1,retry_after=NULL WHERE team_id=$1`, team)
	return err
}
