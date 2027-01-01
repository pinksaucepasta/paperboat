package controlplane

import (
	"context"
	"database/sql"
	"errors"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/shared/configsync"
)

// ErrConfigSyncPlanInvalid reports that what the machine worked out from the config files cannot be saved.
var ErrConfigSyncPlanInvalid = errors.New("the config sync files make an unusable plan")

// SyncStart is what a machine's owner chose in the console.
type SyncStart struct {
	// RepositoryID is empty for the repository the policy's config_sync rule names.
	RepositoryID string
	// Mode is empty for the direction the config files say.
	Mode string
	// WarningRevision is the warning the owner read and accepted.
	WarningRevision string
	ExpectedVersion int64
}

// StartSync does for the owner in the console what `pb config sync apply --repository` does on the machine, also to change
// the repository or direction: the machine works out the effective configuration with its own file (plan), and it is saved
// and consented to here, in the owner's name. Everything that can be refused here is refused before the machine is asked,
// because the machine writes a changed direction into its file.
func (s *ConfigAssignmentService) StartSync(ctx context.Context, access *ConfigRepositoryAccessService, userID, machineID string, in SyncStart, plan func(context.Context, configsync.PlanRequest) (configsync.Plan, error)) (dbsqlc.ControlConfigAssignment, error) {
	none := dbsqlc.ControlConfigAssignment{}
	if in.Mode != "" && !validConfigMode(in.Mode) || in.ExpectedVersion < 0 {
		return none, ErrAssignmentInvalid
	}
	current, err := s.Assignment(ctx, userID, machineID)
	if err != nil {
		return none, err
	}
	if s.warningRevision == "" || in.WarningRevision != s.warningRevision || in.ExpectedVersion != current.Version {
		return none, ErrAssignmentConflict
	}
	rule, err := s.MachineRule(ctx, userID, machineID)
	if err != nil {
		return none, err
	}
	source := ConfigSourceMachine
	if in.RepositoryID == "" {
		if !rule.Matched || rule.RepositoryID == "" {
			return none, ErrAssignmentInvalid
		}
		in.RepositoryID, source = rule.RepositoryID, ConfigSourceTagRule
	}
	if rule, err = ruleForRepository(ctx, s.store, userID, machineID, in.RepositoryID); err != nil {
		return none, err
	}
	repository, err := s.store.Queries().GetOwnedControlConfigRepository(ctx, dbsqlc.GetOwnedControlConfigRepositoryParams{ID: in.RepositoryID, OwnerUserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		return none, ErrAssignmentForbidden
	}
	if err != nil {
		return none, err
	}
	if !rule.allows(repository) {
		return none, repositoryRefused(ctx, s.store, userID, repository)
	}
	teamPolicy := rule.Start != "" && in.RepositoryID == rule.RepositoryID && ConfigRepositoryTeam(repository) != ""
	if teamPolicy {
		source = ConfigSourceTeamPolicy
	}
	if ConfigRepositoryTeam(repository) != "" {
		if in.Mode != "" && in.Mode != ConfigModePullOnly {
			return none, ErrAssignmentTeamReadOnly
		}
		in.Mode = ConfigModePullOnly
	}
	machine, err := s.store.Queries().GetUserMachineForUser(ctx, dbsqlc.GetUserMachineForUserParams{ID: machineID, UserID: userID})
	if err != nil {
		return none, err
	}
	read, err := access.readForPlan(ctx, userID, repository)
	if err != nil {
		return none, err
	}
	planned, err := plan(ctx, configsync.PlanRequest{MachineName: machine.Alias, RepositoryID: read.RepositoryID, RepositoryName: repository.DisplayName, CloneURL: read.CloneURL, Branch: read.Branch, Transport: read.Transport, Mode: configsync.AssignmentMode(in.Mode), SharedConfig: read.SharedConfig, TeamPolicy: teamPolicy, ReadOnly: ConfigRepositoryTeam(repository) != ""})
	if err != nil {
		return none, err
	}
	if in.Mode != "" && string(planned.Mode) != in.Mode || !validConfigurationRevision(planned.Revision) {
		return none, ErrConfigSyncPlanInvalid
	}
	started, err := s.assignProjection(ctx, userID, machineID, in.RepositoryID, in.RepositoryID, string(planned.Mode), planned.AutomaticUpdates, in.WarningRevision, in.ExpectedVersion, planned.PathRules, nil, planned.Revision, source, true)
	if errors.Is(err, ErrAssignmentInvalid) {
		return none, errors.Join(ErrConfigSyncPlanInvalid, err)
	}
	return started, err
}

// readForPlan is IssueReadAccess without a credential in it: the plan request passes the edge, so the shared file of a
// provider's repository is read here and only the file goes on.
func (s *ConfigRepositoryAccessService) readForPlan(ctx context.Context, userID string, repository dbsqlc.ControlConfigRepository) (ConfigRepositoryReadAccess, error) {
	access, err := s.IssueReadAccess(ctx, userID, repository.ID, "")
	if err != nil || access.Password == "" {
		return access, err
	}
	file, err := s.issuer.ReadSharedFileWithToken(ctx, access.Password, repository.ExternalRepositoryID.String, access.Branch)
	if err != nil {
		if errors.Is(err, ErrConfigRepositoryUnreachable) {
			return ConfigRepositoryReadAccess{}, err
		}
		return ConfigRepositoryReadAccess{}, errors.Join(ErrConfigRepositoryAccessUncertain, err)
	}
	access.Username, access.Password, access.SharedConfig = "", "", file
	return access, nil
}
