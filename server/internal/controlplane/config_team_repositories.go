package controlplane

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/configsync"
)

// A team connects repositories of its own (team_config_repositories): GitHub ones, which the rest of this comment is about,
// and any other by its address (ConnectTeamRepositoryAddress). Which machines use one is only the policy's
// config_sync rules. A machine's owner then has a control_config_repositories row for it whose capability is
// teamRepositoryCapability and whose authorization_ref is the team, and the server reads it with the GitHub App's
// installation token, or without an app with the access token given for it: nobody's own GitHub connection is used, and
// nothing is ever written to it.
const teamRepositoryCapability = "team_repository"

const maxTeamConfigRepositories = 50

var (
	ErrTeamRepositoryLimit = errors.New("the team has too many config repositories")
	// ErrRepositoryNameTaken: another repository of the team or person has this name, and files use names.
	ErrRepositoryNameTaken = errors.New("another connected repository has this name")
	// ErrAssignmentRepositoryRefused: the workspace policy does not let this machine use the repository.
	ErrAssignmentRepositoryRefused = errors.New("the access policy chooses this machine's config repository")
	// ErrAssignmentTeamReadOnly: a team's repository is only read.
	ErrAssignmentTeamReadOnly = errors.New("a team's config repository is read only")
)

// TeamRepositoryGrant is a repository the provider confirmed the person may give their team.
type TeamRepositoryGrant struct {
	// One of the two reads it. SealedToken is encrypted; this package never opens it.
	InstallationID                              int64
	SealedToken                                 []byte
	TokenExpiresAt                              time.Time // zero: it has no end
	RepositoryID, DisplayName, CloneURL, Branch string
}

type TeamConfigRepository struct {
	// Provider is github, or git for one connected by its address, which each machine reads with its own credentials.
	Provider      string    `json:"provider"`
	RepositoryID  string    `json:"repository_id"`
	DisplayName   string    `json:"display_name"`
	URL           string    `json:"url"`
	DefaultBranch string    `json:"default_branch"`
	ConnectedBy   string    `json:"connected_by,omitempty"`
	ConnectedAt   time.Time `json:"connected_at"`
	// State is connected, ended when GitHub no longer lets Paperboat read it, or sign_in_changed when the GitHub App it was
	// connected through was removed: connecting it again repairs it.
	State string `json:"state"`
	// AccessToken: connected with an access token, not through the GitHub App.
	AccessToken  bool `json:"access_token"`
	MachineCount int  `json:"machine_count"`
}

func (s *ConfigAssignmentService) SetTeamRepositoryCheck(check func(ctx context.Context, userID, repositoryID, token string) (TeamRepositoryGrant, error)) {
	s.teamRepositoryCheck = check
}

// teamManagerTx refuses everyone but the team's owner and admins.
func teamManagerTx(ctx context.Context, tx *db.Tx, userID, teamID string) error {
	err := workspace.ValidateTx(ctx, tx, userID, workspace.Scope{ID: teamID, TeamID: teamID})
	if workspace.Refused(err) {
		return ErrAssignmentForbidden
	}
	if err != nil {
		return err
	}
	var manager bool
	err = tx.QueryRow(ctx, `SELECT team_role_allows(CASE WHEN t.owner_account=$2 THEN 'owner' ELSE m.role END,'settings.manage')
 FROM teams t JOIN team_members m USING(team_id) WHERE t.team_id=$1 AND m.account_id=$2 AND m.active AND t.deleted_at IS NULL`, teamID, userID).Scan(&manager)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if !manager {
		return ErrAssignmentForbidden
	}
	return nil
}

func (s *ConfigAssignmentService) TeamRepositories(ctx context.Context, userID, teamID string) ([]TeamConfigRepository, error) {
	var out []TeamConfigRepository
	err := s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = []TeamConfigRepository{}
		if err := teamManagerTx(ctx, tx, userID, teamID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT CASE WHEN num_nonnulls(c.installation_id,c.token_ciphertext)=0 THEN 'git' ELSE 'github' END,c.external_repository_id,c.display_name,c.clone_url,c.default_branch,coalesce(nullif(u.display_name,''),u.primary_email,''),c.connected_at,
 CASE WHEN c.app_removed THEN 'sign_in_changed' WHEN c.ended_at IS NULL THEN 'connected' ELSE 'ended' END,c.token_ciphertext IS NOT NULL,
 (SELECT count(*) FROM control_config_assignments a JOIN control_config_repositories r ON r.id=a.repository_id JOIN live_user_machines m ON m.id=a.machine_id
  WHERE a.revoked_at IS NULL AND CASE WHEN num_nonnulls(c.installation_id,c.token_ciphertext)>0 THEN a.adopted_team_id=c.team_id AND r.external_repository_id=c.external_repository_id
   ELSE a.source='tag_rule' AND r.provider='git' AND r.external_ref=c.clone_url AND EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id=c.team_id AND b.resource_kind='machine' AND b.resource_id=m.id AND b.active) END)::int
 FROM team_config_repositories c LEFT JOIN users u ON u.id=c.connected_by WHERE c.team_id=$1 ORDER BY lower(c.display_name),c.external_repository_id`, teamID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (r TeamConfigRepository, err error) {
			return r, row.Scan(&r.Provider, &r.RepositoryID, &r.DisplayName, &r.URL, &r.DefaultBranch, &r.ConnectedBy, &r.ConnectedAt, &r.State, &r.AccessToken, &r.MachineCount)
		})
		return err
	})
	return out, err
}

// ConnectTeamRepository gives the team a repository userID administers on GitHub, or, without a GitHub app, the one the
// access token reads (repositoryID may then be empty). It also repairs a connection that ended.
func (s *ConfigAssignmentService) ConnectTeamRepository(ctx context.Context, userID, teamID, repositoryID, token string) error {
	if s.teamRepositoryCheck == nil {
		return ErrAssignmentUnavailable
	}
	manager := func(ctx context.Context, tx *db.Tx) error { return teamManagerTx(ctx, tx, userID, teamID) }
	if err := s.store.InTx(ctx, manager); err != nil {
		return err
	}
	grant, err := s.teamRepositoryCheck(ctx, userID, repositoryID, token)
	if err != nil {
		return err
	}
	return s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockFor(ctx, tx, teamID); err != nil {
			return err
		}
		if err := manager(ctx, tx); err != nil {
			return err
		}
		if _, err := teamRepositoryNameTx(ctx, tx, teamID, grant.RepositoryID, grant.CloneURL, grant.DisplayName); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO team_config_repositories(team_id,external_repository_id,installation_id,display_name,clone_url,default_branch,connected_by,token_ciphertext,token_expires_at)
 VALUES($1,$2,nullif($3::bigint,0),$4,$5,$6,$7,$8,$9) ON CONFLICT(team_id,external_repository_id) DO UPDATE SET installation_id=EXCLUDED.installation_id,display_name=EXCLUDED.display_name,
 clone_url=EXCLUDED.clone_url,default_branch=EXCLUDED.default_branch,connected_by=EXCLUDED.connected_by,token_ciphertext=EXCLUDED.token_ciphertext,token_expires_at=EXCLUDED.token_expires_at,connected_at=now(),ended_at=NULL,app_removed=false`,
			teamID, grant.RepositoryID, grant.InstallationID, grant.DisplayName, grant.CloneURL, grant.Branch, userID, grant.SealedToken, sql.NullTime{Time: grant.TokenExpiresAt, Valid: !grant.TokenExpiresAt.IsZero()}); err != nil {
			return err
		}
		// Machines that were told the repository is unreachable wait for this.
		rows, err := tx.Query(ctx, `SELECT a.machine_id FROM control_config_assignments a JOIN control_config_repositories r ON r.id=a.repository_id
 WHERE a.adopted_team_id=$1 AND a.revoked_at IS NULL AND r.external_repository_id=$2`, teamID, grant.RepositoryID)
		if err != nil {
			return err
		}
		machines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for chunk := range slices.Chunk(machines, 1024) {
			if err := machineevents.Publish(ctx, tx, chunk, machineevents.TopicConfig); err != nil {
				return err
			}
		}
		return s.auditTeamRepositoryTx(ctx, tx, userID, teamID, "config.team_repository_connected", grant.RepositoryID)
	})
}

// ConnectTeamRepositoryAddress gives the team a repository by its address: GitLab, a Git server of its own, ssh or a path on
// the machines. Each machine reads it with credentials of its own; the server has none and never asks the address. Its ID
// comes from the address, so another address is another repository.
func (s *ConfigAssignmentService) ConnectTeamRepositoryAddress(ctx context.Context, userID, teamID, address, name, branch string) error {
	address = strings.TrimSpace(address)
	name, branch, err := customRepository(address, name, branch)
	if err != nil || len(address) > 512 {
		return ErrAssignmentInvalid
	}
	sum := sha256.Sum256([]byte(address))
	id := "git_" + hex.EncodeToString(sum[:16])
	return s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockFor(ctx, tx, teamID); err != nil {
			return err
		}
		if err := teamManagerTx(ctx, tx, userID, teamID); err != nil {
			return err
		}
		if name, err = teamRepositoryNameTx(ctx, tx, teamID, id, address, name); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO team_config_repositories(team_id,external_repository_id,display_name,clone_url,default_branch,connected_by) VALUES($1,$2,$3,$4,$5,$6)
 ON CONFLICT(team_id,external_repository_id) DO UPDATE SET display_name=EXCLUDED.display_name,default_branch=EXCLUDED.default_branch,connected_by=EXCLUDED.connected_by,connected_at=now()`,
			teamID, id, name, address, branch, userID); err != nil {
			return err
		}
		return s.auditTeamRepositoryTx(ctx, tx, userID, teamID, "config.team_repository_connected", id)
	})
}

// teamRepositoryNameTx is repositoryName among the team's repositories, and holds the team to their number. The team's lock
// must be held.
func teamRepositoryNameTx(ctx context.Context, tx *db.Tx, teamID, repositoryID, address, asked string) (string, error) {
	rows, err := tx.Query(ctx, `SELECT external_repository_id,display_name,ended_at IS NULL FROM team_config_repositories WHERE team_id=$1`, teamID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	taken, others := map[string]bool{}, 0
	for rows.Next() {
		var id, name string
		var live bool
		if err := rows.Scan(&id, &name, &live); err != nil {
			return "", err
		}
		if id == repositoryID {
			asked = cmp.Or(asked, name)
			continue
		}
		taken[strings.ToLower(name)] = true
		if live {
			others++
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if others >= maxTeamConfigRepositories {
		return "", ErrTeamRepositoryLimit
	}
	return repositoryName(address, asked, taken)
}

// DisconnectTeamRepository ends the team's connection; the machines that use it stop syncing now.
func (s *ConfigAssignmentService) DisconnectTeamRepository(ctx context.Context, userID, teamID, repositoryID string) error {
	return s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockFor(ctx, tx, teamID); err != nil {
			return err
		}
		if err := teamManagerTx(ctx, tx, userID, teamID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM team_config_repositories WHERE team_id=$1 AND external_repository_id=$2`, teamID, repositoryID)
		if err != nil || tag.RowsAffected() == 0 { // already gone is what was asked
			return err
		}
		rows, err := tx.Query(ctx, `UPDATE control_config_repositories SET state='disconnected',disconnected_at=now(),version=version+1,updated_at=now()
 WHERE credential_capability=$3 AND authorization_ref=$1 AND external_repository_id=$2 AND state='active' RETURNING id`, teamID, repositoryID, teamRepositoryCapability)
		if err != nil {
			return err
		}
		used, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, id := range used { // one per member and branch
			if err := endRepositoryUseTx(ctx, tx, id, s.clock().UTC()); err != nil {
				return err
			}
		}
		return s.auditTeamRepositoryTx(ctx, tx, userID, teamID, "config.team_repository_disconnected", repositoryID)
	})
}

func (s *ConfigAssignmentService) auditTeamRepositoryTx(ctx context.Context, tx *db.Tx, userID, teamID, action, repositoryID string) error {
	return teams.AuditTx(ctx, tx, userID, teamID, action, fmt.Sprintf("%s:%s:%d", action, repositoryID, s.clock().UnixNano()), map[string]any{"repository_id": repositoryID})
}

// teamRepositoryForRule finds the repository of the team the rule holds by ID. For one the team's connection reads, the
// machine's owner gets their row of it; one the team connected by its address is read with the machine's own credentials,
// so the owner connects that address (RepositoryURL).
func teamRepositoryForRule(ctx context.Context, store *db.DB, userID string, rule *ConfigMachineRuleView) error {
	var url string
	var serverReads bool
	err := store.SQL().QueryRowContext(ctx, `SELECT display_name,clone_url,num_nonnulls(installation_id,token_ciphertext)>0 FROM paperboat.team_config_repositories WHERE team_id=$1 AND external_repository_id=$2`, rule.TeamID, rule.named).
		Scan(&rule.Repository, &url, &serverReads)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !serverReads {
		rule.RepositoryURL = url
		return nil
	}
	ref := rule.TeamID + ":" + rule.named + ":" + rule.Branch
	id, err := randomHex("repository")
	if err != nil {
		return err
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_config_repositories AS r
 (id,owner_user_id,provider,external_ref,display_name,external_repository_id,clone_url,publish_url,default_branch,authorization_ref,credential_capability)
 VALUES($1,$2,'github',$3,$4,$5,$6,$6,$7,$8,$9)
 ON CONFLICT (owner_user_id,provider,external_ref) DO UPDATE SET display_name=EXCLUDED.display_name,clone_url=EXCLUDED.clone_url,publish_url=EXCLUDED.publish_url,
  state='active',disconnected_at=NULL,version=r.version+1,updated_at=now()
 WHERE (r.state,r.display_name,r.clone_url) IS DISTINCT FROM ('active',EXCLUDED.display_name,EXCLUDED.clone_url)`,
		id, userID, ref, rule.Repository, rule.named, url, rule.Branch, rule.TeamID, teamRepositoryCapability); err != nil {
		return err
	}
	rule.ReadOnly = true
	return store.SQL().QueryRowContext(ctx, `SELECT id FROM paperboat.control_config_repositories WHERE owner_user_id=$1 AND provider='github' AND external_ref=$2`, userID, ref).Scan(&rule.RepositoryID)
}

// ConfigRepositoryTeam is the team whose connection reads the repository, "" for an owner's own repository.
func ConfigRepositoryTeam(repository dbsqlc.ControlConfigRepository) string {
	if repository.CredentialCapability.String != teamRepositoryCapability {
		return ""
	}
	return repository.AuthorizationRef.String
}

// allows is what the policy says about the machine using this repository now.
func (rule ConfigMachineRuleView) allows(repository dbsqlc.ControlConfigRepository) bool {
	return rule.RepositoryID == repository.ID || ConfigRepositoryTeam(repository) == "" && rule.AllowOtherRepository
}

// repositoryRefused is why userID may not use the repository: their SSO sign-in in the team that connected it is due (then
// no policy of the team counts for them), or the policy does not give it to the machine.
func repositoryRefused(ctx context.Context, store *db.DB, userID string, repository dbsqlc.ControlConfigRepository) error {
	if err := askRepositoryTeam(ctx, store, userID, repository); err != nil {
		return err
	}
	return ErrAssignmentRepositoryRefused
}

// askRepositoryTeam asks for the SSO sign-in of the team that connected the repository. It decides nothing else.
func askRepositoryTeam(ctx context.Context, store *db.DB, userID string, repository dbsqlc.ControlConfigRepository) error {
	team := ConfigRepositoryTeam(repository)
	if team == "" {
		return nil
	}
	if err := workspace.Validate(ctx, store, userID, workspace.Scope{ID: team, TeamID: team}); err != nil && !workspace.Refused(err) {
		return err
	}
	return nil
}

// ownerMayReadTeamRepository reports whether the policy gives the repository to one of the person's machines now.
func ownerMayReadTeamRepository(ctx context.Context, store *db.DB, userID string, repository dbsqlc.ControlConfigRepository) (bool, error) {
	rows, err := store.Pool().Query(ctx, `SELECT m.id FROM paperboat.live_user_machines m WHERE m.user_id=$1 AND m.owner_team_id IS NULL AND paperboat.team_machine_bound_for($1,$2,m.id)`, userID, ConfigRepositoryTeam(repository))
	if err != nil {
		return false, err
	}
	machines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, err
	}
	for _, machine := range machines {
		if rule, err := ruleForRepository(ctx, store, userID, machine, repository.ID); err != nil || rule.RepositoryID == repository.ID {
			return err == nil, err
		}
	}
	return false, nil
}

// issueTeam makes the credential for a repository a team connected, and keeps on the connection whether GitHub still
// lets Paperboat read it. preConsent is a caller without assignment and consent: it never gets the team's access token,
// but the shared config file read with it.
func (s *ConfigRepositoryAccessService) issueTeam(ctx context.Context, repository dbsqlc.ControlConfigRepository, preConsent bool) (issued ScopedRepositoryCredential, shared *configsync.SharedFile, err error) {
	team, external := ConfigRepositoryTeam(repository), repository.ExternalRepositoryID.String
	var installation sql.NullInt64
	var token []byte
	var ended bool
	var connectedAt time.Time
	err = s.store.SQL().QueryRowContext(ctx, `SELECT installation_id,token_ciphertext,ended_at IS NOT NULL,connected_at FROM paperboat.team_config_repositories WHERE team_id=$1 AND external_repository_id=$2`, team, external).Scan(&installation, &token, &ended, &connectedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return issued, nil, ErrConfigRepositoryUnreachable
	}
	if err != nil {
		return issued, nil, err
	}
	var issueErr error
	switch {
	case token == nil:
		issued, issueErr = s.issuer.IssueTeamRepositoryAccess(ctx, installation.Int64, external)
	case preConsent:
		shared, issueErr = s.issuer.ReadTeamSharedFile(ctx, token, external, repository.DefaultBranch.String)
	default:
		issued, issueErr = s.issuer.IssueTeamTokenAccess(ctx, token, external)
	}
	if gone := errors.Is(issueErr, ErrConfigRepositoryUnreachable); gone != ended && (gone || issueErr == nil) {
		// connected_at: not over a connection made again meanwhile.
		_, err = s.store.SQL().ExecContext(ctx, `UPDATE paperboat.team_config_repositories SET ended_at=CASE WHEN $4 THEN now() END WHERE team_id=$1 AND external_repository_id=$2 AND connected_at=$3`, team, external, connectedAt, gone)
	}
	return issued, shared, errors.Join(issueErr, err)
}
