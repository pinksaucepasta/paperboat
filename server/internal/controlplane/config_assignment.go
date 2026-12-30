// Package controlplane is the control plane's machine-facing core: enrollment, node and machine proof
// verification, config-sync assignments, leases, conflicts and repository access, edge and relay node
// inventory and reconciliation, route and ingress assignment, signed usage intake, and the revocation
// and operation-recovery workers. Every machine request is authenticated against a stored identity
// before any state changes.
package controlplane

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

var (
	ErrAssignmentInvalid     = errors.New("config assignment is invalid")
	ErrAssignmentConflict    = errors.New("config assignment version conflict")
	ErrAssignmentForbidden   = errors.New("config assignment is unavailable")
	ErrAssignmentUnavailable = errors.New("config assignment service is unavailable")
)

const (
	ConfigModePullOnly      = "pull_only"
	ConfigModePushOnly      = "push_only"
	ConfigModeBidirectional = "bidirectional"
)

func validConfigMode(mode string) bool {
	return mode == ConfigModePullOnly || mode == ConfigModePushOnly || mode == ConfigModeBidirectional
}

type ConfigAssignmentService struct {
	store              *db.DB
	audit              *audit.Writer
	clock              func() time.Time
	warningRevision    string
	repositoryResolver ConfigRepositoryResolver
	repositoryCatalog  ConfigRepositoryCatalog
	// teamRepositoryCheck asks the provider whether the person may give their team this repository.
	teamRepositoryCheck func(ctx context.Context, userID, repositoryID, token string) (TeamRepositoryGrant, error)
}

type ConfigRepositoryCandidate struct {
	Provider      string `json:"provider"`
	ExternalID    string `json:"external_id"`
	DisplayName   string `json:"display_name"`
	DefaultBranch string `json:"default_branch"`
}

// ConfigRepositoryCandidatePage is one page over the person's provider accounts. An account that failed is named in
// Failed (a list the provider makes) and does not hide the others'.
type ConfigRepositoryCandidatePage struct {
	Items      []ConfigRepositoryCandidate `json:"items"`
	NextCursor string                      `json:"next_cursor"`
	Failed     any                         `json:"failed_accounts"`
}

// ConfigRepositoryCatalog lists a page of the repositories a person may connect.
type ConfigRepositoryCatalog func(ctx context.Context, userID, cursor string, limit int) (ConfigRepositoryCandidatePage, error)

func (s *ConfigAssignmentService) SetRepositoryCatalog(catalog ConfigRepositoryCatalog) {
	s.repositoryCatalog = catalog
}

func (s *ConfigAssignmentService) RepositoryCandidateInventory(ctx context.Context, userID, cursor string, limit int) (ConfigRepositoryCandidatePage, error) {
	if userID == "" || limit < 1 || limit > paging.MaximumLimit {
		return ConfigRepositoryCandidatePage{}, ErrAssignmentForbidden
	}
	if s.repositoryCatalog == nil {
		return ConfigRepositoryCandidatePage{}, ErrAssignmentUnavailable
	}
	return s.repositoryCatalog(ctx, userID, cursor, limit)
}

func NewConfigAssignmentService(store *db.DB, writer *audit.Writer, warningRevision string) *ConfigAssignmentService {
	return &ConfigAssignmentService{store: store, audit: writer, clock: func() time.Time { return time.Now().UTC() }, warningRevision: strings.TrimSpace(warningRevision)}
}

type ConfigRepositoryConnection struct {
	ProviderAccountID    string
	ExternalRepositoryID string
	DisplayName          string
	CloneURL             string
	PublishURL           string
	DefaultBranch        string
	AuthorizationRef     string
	CredentialCapability string
	ObservedRevision     string
}

type ConfigRepositoryResolver interface {
	ResolveConfigRepository(context.Context, string, string, string) (ConfigRepositoryConnection, error)
}

type ConfigRepositoryResolverFunc func(context.Context, string, string, string) (ConfigRepositoryConnection, error)

func (f ConfigRepositoryResolverFunc) ResolveConfigRepository(ctx context.Context, userID, provider, externalID string) (ConfigRepositoryConnection, error) {
	return f(ctx, userID, provider, externalID)
}

func (s *ConfigAssignmentService) SetRepositoryResolver(resolver ConfigRepositoryResolver) {
	s.repositoryResolver = resolver
}

func (s *ConfigAssignmentService) ConnectRepository(ctx context.Context, userID, provider, externalRef, displayName string, branch ...string) (dbsqlc.ControlConfigRepository, error) {
	provider, externalRef = strings.ToLower(strings.TrimSpace(provider)), strings.TrimSpace(externalRef)
	if userID == "" || provider == "" || externalRef == "" {
		return dbsqlc.ControlConfigRepository{}, ErrAssignmentInvalid
	}
	var connection ConfigRepositoryConnection
	var err error
	if provider == "git" {
		defaultBranch := ""
		if len(branch) > 0 {
			defaultBranch = branch[0]
		}
		if displayName, defaultBranch, err = customRepository(externalRef, displayName, defaultBranch); err != nil {
			return dbsqlc.ControlConfigRepository{}, err
		}
		connection = ConfigRepositoryConnection{DisplayName: displayName, CloneURL: externalRef, PublishURL: externalRef, DefaultBranch: defaultBranch, CredentialCapability: "machine_repository"}
	} else {
		if len(externalRef) > 128 {
			return dbsqlc.ControlConfigRepository{}, ErrAssignmentInvalid
		}
		if s.repositoryResolver == nil {
			return dbsqlc.ControlConfigRepository{}, ErrAssignmentUnavailable
		}
		connection, err = s.repositoryResolver.ResolveConfigRepository(ctx, userID, provider, externalRef)
		if err != nil {
			return dbsqlc.ControlConfigRepository{}, err
		}
		if strings.TrimSpace(connection.ExternalRepositoryID) != externalRef || strings.TrimSpace(connection.ProviderAccountID) == "" || strings.TrimSpace(connection.DisplayName) == "" || len(connection.DisplayName) > 128 || strings.TrimSpace(connection.CloneURL) == "" || strings.TrimSpace(connection.PublishURL) == "" || strings.TrimSpace(connection.DefaultBranch) == "" || strings.TrimSpace(connection.AuthorizationRef) == "" || strings.TrimSpace(connection.CredentialCapability) == "" {
			return dbsqlc.ControlConfigRepository{}, ErrAssignmentForbidden
		}
	}
	id, err := randomHex("repository")
	if err != nil {
		return dbsqlc.ControlConfigRepository{}, err
	}
	var item dbsqlc.ControlConfigRepository
	err = s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if connection.DisplayName, err = PersonalRepositoryNameTx(ctx, tx, userID, provider, externalRef, strings.TrimSpace(connection.DisplayName)); err != nil {
			return err
		}
		item, err = tx.Queries().CreateControlConfigRepository(ctx, dbsqlc.CreateControlConfigRepositoryParams{
			ID: id, OwnerUserID: userID, Provider: provider, ExternalRef: externalRef, DisplayName: connection.DisplayName,
			ProviderAccountID: nullableString(connection.ProviderAccountID), ExternalRepositoryID: nullableString(connection.ExternalRepositoryID),
			CloneUrl: nullableString(connection.CloneURL), PublishUrl: nullableString(connection.PublishURL),
			DefaultBranch: nullableString(connection.DefaultBranch), AuthorizationRef: nullableString(connection.AuthorizationRef),
			CredentialCapability: nullableString(connection.CredentialCapability), ObservedRevision: nullableString(connection.ObservedRevision),
		})
		if err != nil {
			return err
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "config.repository_connected",
			ResourceType: "config_repository", ResourceID: item.ID, IdempotencyKey: "config.repository.connect:" + item.ID, TargetName: item.DisplayName,
			Metadata: map[string]any{"provider": provider, "external_repository_id": item.ExternalRepositoryID.String}})
	})
	if errors.Is(err, sql.ErrNoRows) {
		return dbsqlc.ControlConfigRepository{}, ErrAssignmentConflict
	}
	if err != nil {
		return dbsqlc.ControlConfigRepository{}, err
	}
	return item, nil
}

// customRepository checks the address, name and branch of a repository connected by its address. The name stays empty when
// none is given.
func customRepository(address, name, branch string) (string, string, error) {
	name = strings.TrimSpace(name)
	if branch == "" {
		branch = "main"
	}
	// A policy file writes "#<id>" for a repository that is gone, so no name starts like that.
	if _, ok := ConfigRepositoryTransport(address); !ok || name != "" && !safeCoordinateText(name) || len(name) > 128 || strings.HasPrefix(name, "#") || !validConfigBranch(branch) {
		return "", "", ErrAssignmentInvalid
	}
	return name, branch, nil
}

// repositoryName is the name a repository gets among those of its person or team (taken, by lower-case name). One
// connected by its address has the name asked for, refused when another has it, else the address's last part. A GitHub
// repository has the name it has there (github). A name nobody chose gets a number when it is taken.
func repositoryName(github bool, address, asked string, taken map[string]bool) (string, error) {
	base := asked
	if asked == "" {
		base = addressName(address)
	} else if !github && taken[strings.ToLower(asked)] {
		return "", ErrRepositoryNameTaken
	}
	name := base
	for i := 2; taken[strings.ToLower(name)]; i++ {
		name = base + "-" + strconv.Itoa(i)
	}
	return name, nil
}

func addressName(address string) string {
	base := strings.TrimSuffix(path.Base(strings.TrimRight(strings.ReplaceAll(address, "\\", "/"), "/")), ".git")
	if at := strings.LastIndexByte(base, ':'); at >= 0 { // git@host:config.git
		base = base[at+1:]
	}
	base = strings.TrimSpace(strings.TrimLeft(strings.ToValidUTF8(base[:min(len(base), 120)], ""), "#"))
	if base == "" || base == "." || base == "/" {
		base = "config"
	}
	return base
}

// PersonalRepositoryNameTx is repositoryName among the person's own repositories, and lets nobody else choose one of theirs
// until tx ends; one connected again without a name keeps the name it has.
func PersonalRepositoryNameTx(ctx context.Context, tx *db.Tx, userID, provider, externalRef, asked string) (string, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('config_repository_names:'||$1,0))`, userID); err != nil {
		return "", err
	}
	rows, err := tx.Query(ctx, `SELECT display_name,provider=$2 AND external_ref=$3 FROM control_config_repositories
 WHERE owner_user_id=$1 AND state='active' AND credential_capability IS DISTINCT FROM $4`, userID, provider, externalRef, teamRepositoryCapability)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	taken := map[string]bool{}
	for rows.Next() {
		var name string
		var same bool
		if err := rows.Scan(&name, &same); err != nil {
			return "", err
		}
		if same && asked == "" {
			asked = name
		} else if !same {
			taken[strings.ToLower(name)] = true
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return repositoryName(provider == "github", externalRef, asked, taken)
}

func (s *ConfigAssignmentService) ListRepositories(ctx context.Context, userID string, limit, offset int32) ([]dbsqlc.ControlConfigRepository, error) {
	if userID == "" || limit < 1 || limit > 100 || offset < 0 {
		return nil, ErrAssignmentInvalid
	}
	return s.store.Queries().ListControlConfigRepositories(ctx, dbsqlc.ListControlConfigRepositoriesParams{OwnerUserID: userID, RowLimit: limit, RowOffset: offset})
}

func (s *ConfigAssignmentService) DisconnectRepository(ctx context.Context, userID, repositoryID string) error {
	if userID == "" || repositoryID == "" {
		return ErrAssignmentInvalid
	}
	now := s.clock().UTC()
	err := s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// Who added a machine the team owns does not decide over its sync.
		var teams bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM control_config_assignments a JOIN live_user_machines m ON m.id=a.machine_id WHERE a.repository_id=$1 AND a.revoked_at IS NULL AND m.owner_team_id=a.adopted_team_id)`, repositoryID).Scan(&teams); err != nil {
			return err
		}
		if teams {
			return ErrAssignmentForbidden
		}
		item, err := tx.Queries().DisconnectOwnedControlConfigRepository(ctx, dbsqlc.DisconnectOwnedControlConfigRepositoryParams{
			Now: sql.NullTime{Time: now, Valid: true}, ID: repositoryID, OwnerUserID: userID,
		})
		if err != nil {
			return err
		}
		if err := endRepositoryUseTx(ctx, tx, repositoryID, now); err != nil {
			return err
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "config.repository_disconnected",
			ResourceType: "config_repository", ResourceID: repositoryID, IdempotencyKey: "config.repository.disconnect:" + repositoryID + ":" + strconv.FormatInt(item.Version, 10),
			Metadata: map[string]any{"provider": item.Provider}})
	})
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAssignmentForbidden
	}
	return err
}

// endRepositoryUseTx revokes what machines hold for a repository that is no longer theirs to use.
func endRepositoryUseTx(ctx context.Context, tx *db.Tx, repositoryID string, now time.Time) error {
	if _, err := tx.Queries().RevokeControlConfigCredentialsForRepository(ctx, dbsqlc.RevokeControlConfigCredentialsForRepositoryParams{
		Now: sql.NullTime{Time: now, Valid: true}, RepositoryID: sql.NullString{String: repositoryID, Valid: true},
	}); err != nil {
		return err
	}
	if _, err := tx.Queries().RevokeControlConfigRepositoryAccessForRepository(ctx, dbsqlc.RevokeControlConfigRepositoryAccessForRepositoryParams{
		Now: now, RepositoryID: repositoryID,
	}); err != nil {
		return err
	}
	if _, err := tx.Queries().RevokeControlConfigRepositoryLease(ctx, dbsqlc.RevokeControlConfigRepositoryLeaseParams{
		Now: sql.NullTime{Time: now, Valid: true}, RepositoryID: repositoryID,
	}); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.Queries().DisableControlConfigAssignmentsForRepository(ctx, dbsqlc.DisableControlConfigAssignmentsForRepositoryParams{
		Now: sql.NullTime{Time: now, Valid: true}, RepositoryID: sql.NullString{String: repositoryID, Valid: true},
	}); err != nil {
		return err
	}
	return nil
}

func (s *ConfigAssignmentService) Assignment(ctx context.Context, userID, machineID string) (dbsqlc.ControlConfigAssignment, error) {
	environmentID, err := s.ownedMachineEnvironment(ctx, userID, machineID)
	if err != nil {
		return dbsqlc.ControlConfigAssignment{}, err
	}
	assignment, err := s.store.Queries().GetControlConfigAssignment(ctx, environmentID)
	if errors.Is(err, sql.ErrNoRows) {
		// Ownership is already checked. An unassigned machine is a valid
		// disabled configuration, not a missing or forbidden machine.
		return dbsqlc.ControlConfigAssignment{MachineID: machineID, EnvironmentID: environmentID}, nil
	}
	return assignment, err
}

func (s *ConfigAssignmentService) Assign(ctx context.Context, userID, machineID, repositoryID, mode, warningRevision string, expectedVersion int64) (dbsqlc.ControlConfigAssignment, error) {
	return s.AssignTargets(ctx, userID, machineID, repositoryID, repositoryID, mode, false, warningRevision, expectedVersion)
}

func (s *ConfigAssignmentService) AssignTargets(ctx context.Context, userID, machineID, pullRepositoryID, pushRepositoryID, mode string, automaticUpdates bool, warningRevision string, expectedVersion int64) (dbsqlc.ControlConfigAssignment, error) {
	return s.assignProjection(ctx, userID, machineID, pullRepositoryID, pushRepositoryID, mode, automaticUpdates, warningRevision, expectedVersion, nil, nil, "", ConfigSourceMachine, false)
}

// Who chose an assignment's repository: the owner for this machine, or a workspace policy
// config_sync rule (a rule-chosen assignment follows the rule on the next apply).
const (
	ConfigSourceMachine = "machine"
	ConfigSourceTagRule = "tag_rule"
	// ConfigSourceTeamPolicy: the rule also starts it ("sync"); it stops with the rule (config_team_sync.go).
	ConfigSourceTeamPolicy = "team_policy"
)

// ConfigureProjection approves the effective file configuration supplied by the owner.
func (s *ConfigAssignmentService) ConfigureProjection(ctx context.Context, userID, machineID, pullRepositoryID, pushRepositoryID, mode string, automaticUpdates bool, warningRevision string, expectedVersion int64, rules []ConfigPathRule, bindings []ConfigRepositoryBinding, configurationRevision, source string) (dbsqlc.ControlConfigAssignment, error) {
	if !validConfigurationRevision(configurationRevision) || source != ConfigSourceMachine && source != ConfigSourceTagRule && source != ConfigSourceTeamPolicy {
		return dbsqlc.ControlConfigAssignment{}, ErrAssignmentInvalid
	}
	return s.assignProjection(ctx, userID, machineID, pullRepositoryID, pushRepositoryID, mode, automaticUpdates, warningRevision, expectedVersion, rules, bindings, configurationRevision, source, false)
}

// assignProjection saves an assignment; accept also records its owner's consent, in the same transaction.
func (s *ConfigAssignmentService) assignProjection(ctx context.Context, userID, machineID, pullRepositoryID, pushRepositoryID, mode string, automaticUpdates bool, warningRevision string, expectedVersion int64, rules []ConfigPathRule, bindings []ConfigRepositoryBinding, configurationRevision, source string, accept bool) (dbsqlc.ControlConfigAssignment, error) {
	mode = strings.TrimSpace(mode)
	if mode == "" {
		mode = ConfigModePullOnly
	}
	pullRepositoryID, pushRepositoryID = strings.TrimSpace(pullRepositoryID), strings.TrimSpace(pushRepositoryID)
	if mode == ConfigModePullOnly {
		pushRepositoryID = ""
	}
	if mode == ConfigModePushOnly {
		pullRepositoryID = ""
	}
	if userID == "" || machineID == "" || !validConfigMode(mode) || expectedVersion < 0 ||
		(mode != ConfigModePushOnly && pullRepositoryID == "") || (mode != ConfigModePullOnly && pushRepositoryID == "") {
		return dbsqlc.ControlConfigAssignment{}, ErrAssignmentInvalid
	}
	if err := ValidateConfigMachineRules(rules, bindings, pullRepositoryID, pushRepositoryID); err != nil {
		return dbsqlc.ControlConfigAssignment{}, err
	}
	if bindings == nil {
		bindings = []ConfigRepositoryBinding{}
	}
	rulesJSON, _ := json.Marshal(emptyRuleLists(rules))
	bindingsJSON, _ := json.Marshal(bindings)
	environmentID, err := s.ownedMachineEnvironment(ctx, userID, machineID)
	if err != nil {
		return dbsqlc.ControlConfigAssignment{}, err
	}
	environment, err := s.store.Queries().GetControlEnvironment(ctx, environmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return dbsqlc.ControlConfigAssignment{}, ErrAssignmentForbidden
	}
	if err != nil {
		return dbsqlc.ControlConfigAssignment{}, err
	}
	if !environment.OwnerUserID.Valid || environment.OwnerUserID.String != userID || environment.DesiredState != "active" {
		return dbsqlc.ControlConfigAssignment{}, ErrAssignmentForbidden
	}
	rule, err := ruleForRepository(ctx, s.store, userID, machineID, cmp.Or(pullRepositoryID, pushRepositoryID))
	if err != nil {
		return dbsqlc.ControlConfigAssignment{}, err
	}
	if source == ConfigSourceTeamPolicy && (rule.Sync != mode || !rule.ReadOnly || rule.RepositoryID == "" || rule.RepositoryID != pullRepositoryID || !automaticUpdates || len(bindings) > 0) {
		return dbsqlc.ControlConfigAssignment{}, ErrAssignmentConflict
	}
	teamID := ""
	for _, repositoryID := range []string{pullRepositoryID, pushRepositoryID} {
		if repositoryID == "" {
			continue
		}
		repository, err := s.store.Queries().GetOwnedControlConfigRepository(ctx, dbsqlc.GetOwnedControlConfigRepositoryParams{ID: repositoryID, OwnerUserID: userID})
		if errors.Is(err, sql.ErrNoRows) {
			return dbsqlc.ControlConfigAssignment{}, ErrAssignmentForbidden
		}
		if err != nil {
			return dbsqlc.ControlConfigAssignment{}, err
		}
		if !rule.allows(repository) {
			return dbsqlc.ControlConfigAssignment{}, repositoryRefused(ctx, s.store, userID, repository)
		}
		if teamID = ConfigRepositoryTeam(repository); teamID != "" && mode != ConfigModePullOnly {
			return dbsqlc.ControlConfigAssignment{}, ErrAssignmentTeamReadOnly
		}
		for _, binding := range bindings {
			if binding.RepositoryID == repositoryID && (repository.Provider != "git" || repository.CredentialCapability.String != "machine_repository") {
				return dbsqlc.ControlConfigAssignment{}, ErrAssignmentInvalid
			}
		}
	}
	assignmentID, err := randomHex("assignment")
	if err != nil {
		return dbsqlc.ControlConfigAssignment{}, err
	}
	warningRevision = strings.TrimSpace(warningRevision)
	if s.warningRevision == "" || (warningRevision != "" && warningRevision != s.warningRevision) {
		return dbsqlc.ControlConfigAssignment{}, ErrAssignmentConflict
	}
	warningRevision = s.warningRevision
	var assignment dbsqlc.ControlConfigAssignment
	now := s.clock().UTC()
	err = s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		if source != ConfigSourceTeamPolicy { // the owner's own choice takes an earlier yes to a team back
			if _, err := tx.Exec(ctx, `UPDATE team_config_syncs SET accepted=NULL,answered_at=NULL WHERE machine_id=$1 AND accepted`, machineID); err != nil {
				return err
			}
		}
		primaryRepositoryID := pullRepositoryID
		if primaryRepositoryID == "" {
			primaryRepositoryID = pushRepositoryID
		}
		assignment, err = s.saveAssignmentTx(ctx, tx, userID, dbsqlc.SetControlConfigAssignmentParams{
			AssignmentID: assignmentID, EnvironmentID: environmentID,
			RepositoryID:     sql.NullString{String: primaryRepositoryID, Valid: true},
			PushRepositoryID: sql.NullString{String: pushRepositoryID, Valid: pushRepositoryID != ""},
			Mode:             mode, ConsentState: "pending", WarningRevision: sql.NullString{String: warningRevision, Valid: true},
			AutomaticUpdates: automaticUpdates, ExpectedVersion: expectedVersion, Now: now, PathRules: rulesJSON, RepositoryBindings: bindingsJSON, ConfigurationRevision: configurationRevision, Source: source, AdoptedTeamID: nullableString(teamID),
		})
		if err != nil {
			return err
		}
		if !accept {
			return nil
		}
		assignment, err = s.acceptConsentTx(ctx, tx, userID, environmentID, warningRevision, assignment.Version)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return dbsqlc.ControlConfigAssignment{}, ErrAssignmentConflict
	}
	if err != nil {
		return dbsqlc.ControlConfigAssignment{}, err
	}
	return assignment, nil
}

// saveAssignmentTx saves an assignment nobody has consented to yet and takes back what the machine held for the one before.
// actor is empty when a team's policy started it.
func (s *ConfigAssignmentService) saveAssignmentTx(ctx context.Context, tx *db.Tx, actor string, in dbsqlc.SetControlConfigAssignmentParams) (dbsqlc.ControlConfigAssignment, error) {
	assignment, err := tx.Queries().SetControlConfigAssignment(ctx, in)
	if err != nil {
		return assignment, err
	}
	if err := revokeEnvironmentConfigTx(ctx, tx, in.EnvironmentID, in.Now); err != nil {
		return assignment, err
	}
	return assignment, s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: actorType(actor), EventType: "config.assigned", ResourceType: "environment", ResourceID: in.EnvironmentID, IdempotencyKey: "config.assignment:" + in.EnvironmentID + ":" + strconv.FormatInt(assignment.Version, 10), Metadata: map[string]any{"pull_repository_id": pullRepositoryID(assignment), "push_repository_id": pushRepositoryID(assignment), "mode": in.Mode, "automatic_updates": in.AutomaticUpdates, "consent_state": in.ConsentState, "source": in.Source}})
}

// emptyRuleLists is rules as they are stored: no list is null.
func emptyRuleLists(rules []ConfigPathRule) []ConfigPathRule {
	out := append([]ConfigPathRule{}, rules...)
	for i := range out {
		if out[i].Include == nil {
			out[i].Include = []string{}
		}
		if out[i].Exclude == nil {
			out[i].Exclude = []string{}
		}
	}
	return out
}

func (s *ConfigAssignmentService) acceptConsentTx(ctx context.Context, tx *db.Tx, userID, environmentID, warningRevision string, expectedVersion int64) (dbsqlc.ControlConfigAssignment, error) {
	assignment, err := tx.Queries().AcceptControlConfigConsent(ctx, dbsqlc.AcceptControlConfigConsentParams{EnvironmentID: environmentID, WarningRevision: sql.NullString{String: warningRevision, Valid: true}, ExpectedVersion: expectedVersion, Now: sql.NullTime{Time: s.clock().UTC(), Valid: true}})
	if err != nil {
		return assignment, err
	}
	if assignment.Source == ConfigSourceTeamPolicy { // starting it here is the answer to the team's request
		if err := recordTeamSyncAnswer(ctx, tx, userID, assignment.MachineID, assignment.AdoptedTeamID.String, assignment.RepositoryID.String, true, assignment.UpdatedAt); err != nil {
			return assignment, err
		}
	}
	return assignment, s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "config.sync_allowed", ResourceType: "environment", ResourceID: environmentID, IdempotencyKey: "config.consent:" + environmentID + ":" + strconv.FormatInt(assignment.Version, 10), Metadata: map[string]any{"warning_revision": warningRevision}})
}

func (s *ConfigAssignmentService) AcceptConsent(ctx context.Context, userID, machineID, warningRevision string, expectedVersion int64) (dbsqlc.ControlConfigAssignment, error) {
	if userID == "" || machineID == "" || warningRevision == "" || expectedVersion < 1 {
		return dbsqlc.ControlConfigAssignment{}, ErrAssignmentInvalid
	}
	if warningRevision != s.warningRevision {
		return dbsqlc.ControlConfigAssignment{}, ErrAssignmentConflict
	}
	environmentID, err := s.ownedMachineEnvironment(ctx, userID, machineID)
	if err != nil {
		return dbsqlc.ControlConfigAssignment{}, err
	}
	var assignment dbsqlc.ControlConfigAssignment
	err = s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		assignment, err = s.acceptConsentTx(ctx, tx, userID, environmentID, warningRevision, expectedVersion)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return dbsqlc.ControlConfigAssignment{}, ErrAssignmentConflict
	}
	if err != nil {
		return dbsqlc.ControlConfigAssignment{}, err
	}
	return assignment, nil
}

func (s *ConfigAssignmentService) ApprovePullRevision(ctx context.Context, userID, machineID, revision string, expectedVersion int64) (dbsqlc.ControlConfigAssignment, error) {
	revision = strings.TrimSpace(revision)
	if len(revision) != 40 || expectedVersion < 1 {
		return dbsqlc.ControlConfigAssignment{}, ErrAssignmentInvalid
	}
	environmentID, err := s.ownedMachineEnvironment(ctx, userID, machineID)
	if err != nil {
		return dbsqlc.ControlConfigAssignment{}, err
	}
	var item dbsqlc.ControlConfigAssignment
	err = s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		item, err = tx.Queries().ApproveControlConfigPullRevision(ctx, dbsqlc.ApproveControlConfigPullRevisionParams{
			RemoteRevision: sql.NullString{String: revision, Valid: true}, Now: sql.NullTime{Time: s.clock().UTC(), Valid: true}, EnvironmentID: environmentID, ExpectedVersion: expectedVersion,
		})
		if err != nil {
			return err
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser,
			EventType: "config.update_approved", ResourceType: "environment", ResourceID: environmentID,
			IdempotencyKey: "config.update_approved:" + item.ID + ":" + strconv.FormatInt(item.Version, 10),
			Metadata:       map[string]any{"remote_revision": revision}})
	})
	if errors.Is(err, sql.ErrNoRows) {
		return dbsqlc.ControlConfigAssignment{}, ErrAssignmentConflict
	}
	if err != nil {
		return dbsqlc.ControlConfigAssignment{}, err
	}
	return item, nil
}

type ConfigWarningFacts struct {
	Revision string `json:"revision"`
	Text     string `json:"text"`
	// SyncsFrom is what runs on the machine now, so a change can say what it replaces.
	SyncsFrom *ConfigSyncSource `json:"syncs_from,omitempty"`
}

func (s *ConfigAssignmentService) Warning(ctx context.Context, userID, machineID string) (ConfigWarningFacts, error) {
	if userID == "" || machineID == "" || s.warningRevision == "" {
		return ConfigWarningFacts{}, ErrAssignmentInvalid
	}
	environmentID, err := s.ownedMachineEnvironment(ctx, userID, machineID)
	if err != nil {
		return ConfigWarningFacts{}, err
	}
	item, err := s.store.Queries().GetControlConfigWarningContext(ctx, dbsqlc.GetControlConfigWarningContextParams{
		EnvironmentID: environmentID, OwnerUserID: sql.NullString{String: userID, Valid: true},
	})
	// Without an assignment there is no repository to name yet: the owner reads the warning before starting in the console.
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ConfigWarningFacts{}, err
	}
	repository := strings.TrimSpace(item.RepositoryName)
	if repository == "" {
		repository = "this repository"
	}
	assignment, err := s.store.Queries().GetControlConfigAssignment(ctx, environmentID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ConfigWarningFacts{}, err
	}
	source, err := teamSync{assignment: assignment}.syncSource(ctx, s.store)
	if err != nil {
		return ConfigWarningFacts{}, err
	}
	return ConfigWarningFacts{
		Revision: s.warningRevision, SyncsFrom: source,
		Text: "Anyone who can open " + repository + " can read the synced files, old versions included.",
	}, nil
}

func (s *ConfigAssignmentService) RemoveConsent(ctx context.Context, userID, machineID string, expectedVersion int64) (dbsqlc.ControlConfigAssignment, error) {
	if userID == "" || machineID == "" || expectedVersion < 1 || s.warningRevision == "" {
		return dbsqlc.ControlConfigAssignment{}, ErrAssignmentForbidden
	}
	environmentID, err := s.ownedMachineEnvironment(ctx, userID, machineID)
	if err != nil {
		return dbsqlc.ControlConfigAssignment{}, err
	}
	if declined, err := s.declineTeamSync(ctx, userID, machineID, expectedVersion); err != nil {
		return dbsqlc.ControlConfigAssignment{}, err
	} else if declined {
		return s.store.Queries().GetControlConfigAssignment(ctx, environmentID)
	}
	now := s.clock().UTC()
	var assignment dbsqlc.ControlConfigAssignment
	err = s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		assignment, err = tx.Queries().RemoveControlConfigConsent(ctx, dbsqlc.RemoveControlConfigConsentParams{
			WarningRevision: sql.NullString{String: s.warningRevision, Valid: true}, Now: now,
			EnvironmentID: environmentID, ExpectedVersion: expectedVersion,
		})
		if err != nil {
			return err
		}
		if err = revokeEnvironmentConfigTx(ctx, tx, environmentID, now); err != nil {
			return err
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "config.sync_stopped",
			ResourceType: "environment", ResourceID: environmentID, IdempotencyKey: "config.consent.remove:" + environmentID + ":" + strconv.FormatInt(assignment.Version, 10),
			Metadata: map[string]any{"warning_revision": s.warningRevision}})
	})
	if errors.Is(err, sql.ErrNoRows) {
		return dbsqlc.ControlConfigAssignment{}, ErrAssignmentConflict
	}
	return assignment, err
}

func (s *ConfigAssignmentService) ReconcileWarning(ctx context.Context) ([]string, error) {
	if s == nil || s.store == nil || s.warningRevision == "" {
		return nil, ErrAssignmentInvalid
	}
	now := s.clock().UTC()
	var environments []string
	err := s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		environments, err = tx.Queries().ReconcileStaleControlConfigWarning(ctx, dbsqlc.ReconcileStaleControlConfigWarningParams{
			WarningRevision: sql.NullString{String: s.warningRevision, Valid: true}, Now: now,
		})
		if err != nil {
			return err
		}
		for _, environmentID := range environments {
			if err := s.audit.WriteTx(ctx, tx, audit.Event{ActorType: audit.ActorSystem, EventType: "config.warning_replaced",
				ResourceType: "environment", ResourceID: environmentID,
				IdempotencyKey: "config.warning.superseded:" + environmentID + ":" + s.warningRevision,
				Metadata:       map[string]any{"warning_revision": s.warningRevision}}); err != nil {
				return err
			}
		}
		return nil
	})
	return environments, err
}

func (s *ConfigAssignmentService) WarningReconciliationWorker(interval time.Duration) func(context.Context) error {
	if interval <= 0 {
		interval = time.Minute
	}
	return func(ctx context.Context) error {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			finishProgress := workers.BeginIteration(ctx, interval)
			cycleErr := func() error {
				if _, err := s.ReconcileWarning(ctx); err != nil {
					return err
				}

				return nil
			}()
			finishProgress(cycleErr)
			if cycleErr != nil {
				return cycleErr
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
		}
	}
}

func (s *ConfigAssignmentService) Clear(ctx context.Context, userID, machineID string, expectedVersion int64) error {
	if userID == "" || machineID == "" {
		return ErrAssignmentForbidden
	}
	environmentID, err := s.ownedMachineEnvironment(ctx, userID, machineID)
	if err != nil {
		return err
	}
	// Without an assignment (version 0) only a team's request can be answered.
	if declined, err := s.declineTeamSync(ctx, userID, machineID, expectedVersion); err != nil || declined {
		return err
	}
	if expectedVersion < 1 {
		return ErrAssignmentInvalid
	}
	var assignment dbsqlc.ControlConfigAssignment
	now := s.clock().UTC()
	err = s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		assignment, err = tx.Queries().ClearControlConfigAssignment(ctx, dbsqlc.ClearControlConfigAssignmentParams{EnvironmentID: environmentID, ExpectedVersion: expectedVersion, Now: sql.NullTime{Time: now, Valid: true}})
		if err != nil {
			return err
		}
		if err = revokeEnvironmentConfigTx(ctx, tx, environmentID, now); err != nil {
			return err
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "config.unassigned", ResourceType: "environment", ResourceID: environmentID, IdempotencyKey: "config.assignment.clear:" + environmentID + ":" + strconv.FormatInt(assignment.Version, 10), Metadata: map[string]any{}})
	})
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAssignmentConflict
	}
	if err != nil {
		return err
	}
	return nil
}

func (s *ConfigAssignmentService) ownedMachineEnvironment(ctx context.Context, userID, machineID string) (string, error) {
	machine, err := s.store.Queries().GetUserMachineForUser(ctx, dbsqlc.GetUserMachineForUserParams{ID: machineID, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrAssignmentForbidden
	}
	if err != nil {
		return "", err
	}
	environment, err := s.store.Queries().GetControlEnvironment(ctx, machine.EnvironmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrAssignmentForbidden
	}
	if err != nil {
		return "", err
	}
	if !environment.OwnerUserID.Valid || environment.OwnerUserID.String != userID || environment.DesiredState != "active" {
		return "", ErrAssignmentForbidden
	}
	if scope, selected := workspace.FromContext(ctx); selected {
		if err := workspace.Validate(ctx, s.store, userID, scope); err != nil {
			if workspace.Refused(err) {
				return "", ErrAssignmentForbidden
			}
			return "", err
		}
		assignment, assignmentErr := s.store.Queries().GetControlConfigAssignment(ctx, machine.EnvironmentID)
		if assignmentErr != nil && !errors.Is(assignmentErr, sql.ErrNoRows) {
			return "", assignmentErr
		}
		// Only a live assignment of the team's repository puts the machine's config sync in the team's workspace. The
		// owner reaches their machine from Personal either way.
		adopted := assignmentErr == nil && assignment.AdoptedTeamID.Valid && !assignment.RevokedAt.Valid
		if scope.TeamID != "" && (!adopted || assignment.AdoptedTeamID.String != scope.TeamID) {
			return "", ErrAssignmentForbidden
		}
	}
	return machine.EnvironmentID, nil
}
