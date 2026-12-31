package controlplane

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/configsync"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// Config sync a team's policy starts: a config_sync rule with "start". On a machine the team owns it starts by itself; on
// a member's own machine only after that member accepted this repository and branch, and again after the paths it writes
// changed. The rule is read from the policy on every step, never kept: what it no longer says stops.
// Prior art: Tailscale and Headscale nodeAttrs (a setting for the devices a target names); neither asks a device's owner.

type teamSyncState string

const (
	teamSyncNone     teamSyncState = "none"     // no rule starts it here, or the owner's own choice comes first
	teamSyncStop     teamSyncState = "stop"     // it runs, and nothing allows it any more
	teamSyncHeld     teamSyncState = "held"     // the owner's team sign-in is due: nothing starts or stops
	teamSyncMissing  teamSyncState = "missing"  // the team has not connected the rule's repository
	teamSyncWaiting  teamSyncState = "waiting"  // its owner has not answered
	teamSyncDeclined teamSyncState = "declined" // its owner said no
	teamSyncStart    teamSyncState = "start"
	teamSyncRunning  teamSyncState = "running"
)

const (
	teamSyncRetry         = time.Minute
	teamSyncRefusedRetry  = 5 * time.Minute
	teamSyncsAtOnce       = 8
	teamSyncsPerIteration = 200
)

// teamSync is what the policy of a team wants on one machine, and how far that is.
type teamSync struct {
	state         teamSyncState
	changed       bool // the paths changed since it was last accepted
	rule          ConfigMachineRuleView
	userID        string // the account the machine is enrolled for
	alias         string
	environmentID string
	teamOwned     bool
	assignment    dbsqlc.ControlConfigAssignment // zero without one
}

// live: the policy started this assignment and nothing ended it.
func (t teamSync) live() bool {
	return t.assignment.Source == ConfigSourceTeamPolicy && !t.assignment.RevokedAt.Valid && t.assignment.RepositoryID.Valid
}

// mayRead: the machine may read the team's repository for what the policy started.
func (t teamSync) mayRead() bool {
	return t.state == teamSyncRunning || t.state == teamSyncStart || t.state == teamSyncWaiting && t.changed
}

// teamSyncs is what the policies want on one machine: one entry for each rule, in the order of machineRules. The machine
// syncs from one place; main says from which.
type teamSyncs struct {
	base  teamSync // the machine without a rule
	rules []teamSync
}

// teamSyncAnswer is a row of team_config_syncs.
type teamSyncAnswer struct {
	Team, Owner, Repository string
	Accepted                *bool
	At                      *time.Time
}

func teamSyncsOf(ctx context.Context, store *db.DB, machineID string) (teamSyncs, error) {
	t := teamSync{state: teamSyncNone, rule: noConfigRule}
	var statusCode, statusAssignment string
	var observedAt sql.NullTime
	err := store.SQL().QueryRowContext(ctx, `SELECT m.user_id,m.alias,m.environment_id,m.owner_team_id IS NOT NULL,coalesce(st.error_code,''),coalesce(st.assignment_id,''),st.observed_at
 FROM paperboat.live_user_machines m LEFT JOIN paperboat.control_config_sync_statuses st ON st.environment_id=m.environment_id WHERE m.id=$1`, machineID).
		Scan(&t.userID, &t.alias, &t.environmentID, &t.teamOwned, &statusCode, &statusAssignment, &observedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return teamSyncs{base: t}, ErrAssignmentForbidden
	}
	if err != nil {
		return teamSyncs{base: t}, err
	}
	t.assignment, err = store.Queries().GetControlConfigAssignment(ctx, t.environmentID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return teamSyncs{base: t}, err
	}
	out := teamSyncs{base: t}
	rows, err := store.Pool().Query(ctx, `SELECT team_id,coalesce(owner_account,''),coalesce(repository_id,''),accepted,answered_at FROM paperboat.team_config_syncs WHERE machine_id=$1`, machineID)
	if err != nil {
		return out, err
	}
	answers, err := pgx.CollectRows(rows, pgx.RowToStructByPos[teamSyncAnswer])
	if err != nil {
		return out, err
	}
	rules, err := machineRules(ctx, store, t.userID, machineID)
	if err != nil {
		return out, err
	}
	paused := statusCode == "configuration_changed" && statusAssignment == t.assignment.ID && observedAt.Valid && observedAt.Time.After(t.assignment.UpdatedAt)
	for _, rule := range rules {
		each, answer := t, teamSyncAnswer{}
		if i := slices.IndexFunc(answers, func(a teamSyncAnswer) bool { return a.Team == rule.TeamID }); i >= 0 {
			answer = answers[i]
		}
		each.rule = rule
		each.state, each.changed = each.judge(answer, paused)
		out.rules = append(out.rules, each)
	}
	return out, nil
}

// judge is the state of one rule, whatever other rules want.
func (t teamSync) judge(answer teamSyncAnswer, paused bool) (state teamSyncState, changed bool) {
	a := t.assignment
	switch {
	case t.rule.Start == "":
		return teamSyncNone, false
	case !t.teamOwned && answer.Accepted != nil && !*answer.Accepted && (t.rule.blocked || t.rule.signInDue):
		return teamSyncDeclined, false // nothing to hold: another team's yes ended it
	case t.rule.blocked:
		if t.live() && a.AdoptedTeamID.String == t.rule.TeamID {
			return teamSyncHeld, false
		}
		return teamSyncNone, false
	case t.rule.signInDue:
		return teamSyncHeld, false
	case !t.rule.ReadOnly || t.rule.RepositoryID == "":
		return teamSyncMissing, false
	}
	same := a.RepositoryID.String == t.rule.RepositoryID && a.AdoptedTeamID.String == t.rule.TeamID
	again := t.live() && same && (a.ConsentState != "accepted" || paused) // the terms were replaced, or its paths changed
	state = teamSyncStart
	if t.live() && same && !again {
		state = teamSyncRunning
	}
	switch {
	case t.teamOwned:
		return state, false
	case t.ownChoice() && (same || t.rule.AllowOtherRepository): // it comes first; with this repository it is theirs
		return teamSyncNone, false
	case answer.Accepted == nil || answer.Owner != t.userID || answer.Repository != t.rule.RepositoryID:
		return teamSyncWaiting, false
	case !*answer.Accepted:
		return teamSyncDeclined, false
	case again && !answer.At.After(a.UpdatedAt):
		return teamSyncWaiting, true
	}
	return state, false
}

// ownChoice: the machine syncs, and its owner started that.
func (t teamSync) ownChoice() bool {
	return t.assignment.Source != ConfigSourceTeamPolicy && t.running()
}

// running: something syncs on the machine, whoever started it.
func (t teamSync) running() bool {
	return t.assignment.RepositoryID.Valid && !t.assignment.RevokedAt.Valid && t.assignment.ConsentState == "accepted"
}

// main is the one that counts. What a team's policy runs stays while that team's rule wants it: another team only asks.
func (s teamSyncs) main() teamSync {
	best := s.base
	if best.live() {
		for _, t := range s.rules {
			if t.rule.TeamID == t.assignment.AdoptedTeamID.String && (t.state == teamSyncRunning || t.state == teamSyncStart || t.state == teamSyncHeld || t.changed) {
				return t
			}
		}
	}
	order := []teamSyncState{teamSyncStart, teamSyncWaiting, teamSyncHeld, teamSyncMissing, teamSyncDeclined, teamSyncNone}
	for _, t := range s.rules {
		if !best.rule.Matched || slices.Index(order, t.state) < slices.Index(order, best.state) {
			best = t
		}
	}
	if best.live() && best.state != teamSyncStart {
		best.state = teamSyncStop
	}
	return best
}

// waiting are the teams the owner has not answered.
func (s teamSyncs) waiting() (out []teamSync) {
	for _, t := range s.rules {
		if t.state == teamSyncWaiting {
			out = append(out, t)
		}
	}
	return out
}

func teamSyncOf(ctx context.Context, store *db.DB, machineID string) (teamSync, error) {
	syncs, err := teamSyncsOf(ctx, store, machineID)
	return syncs.main(), err
}

// ConfigSyncSource is the repository a machine syncs from now.
type ConfigSyncSource struct {
	RepositoryID string `json:"repository_id"`
	Name         string `json:"name"`
	Branch       string `json:"branch"`
}

// syncSource names what runs on the machine, nil for nothing. It is for the machine's owner: also a repository of a
// workspace they do not look at.
func (t teamSync) syncSource(ctx context.Context, store *db.DB) (*ConfigSyncSource, error) {
	if !t.running() {
		return nil, nil
	}
	source := &ConfigSyncSource{RepositoryID: t.assignment.RepositoryID.String}
	return source, store.SQL().QueryRowContext(ctx, `SELECT display_name,coalesce(default_branch,'') FROM paperboat.control_config_repositories WHERE id=$1`, source.RepositoryID).Scan(&source.Name, &source.Branch)
}

// TeamSyncRequest is a team that wants to sync its config to the person's own machine.
type TeamSyncRequest struct {
	MachineID    string `json:"machine_id"`
	MachineName  string `json:"machine_name"`
	TeamID       string `json:"team_id"`
	TeamName     string `json:"team_name"`
	RepositoryID string `json:"repository_id"`
	// RepositoryName and Branch are what is accepted; another repository or branch is asked again.
	RepositoryName string `json:"repository_name"`
	Branch         string `json:"branch"`
	// Changed: accepted before, and the paths it writes changed since.
	Changed bool `json:"changed"`
	// Replaces is what the machine syncs from now and no longer will.
	Replaces *ConfigSyncSource `json:"replaces,omitempty"`
}

// TeamSyncRequests are the requests that wait for the person's answer.
func (s *ConfigAssignmentService) TeamSyncRequests(ctx context.Context, userID string) ([]TeamSyncRequest, error) {
	return teamSyncRequests(ctx, s.store, userID, nil)
}

// teamSyncRequests looks at every machine of the person, or only at the named ones.
func teamSyncRequests(ctx context.Context, store *db.DB, userID string, only []string) ([]TeamSyncRequest, error) {
	out := []TeamSyncRequest{}
	machines, err := queryStrings(ctx, store, `SELECT DISTINCT m.id FROM paperboat.live_user_machines m
 JOIN paperboat.team_resource_bindings b ON b.resource_kind='machine' AND b.resource_id=m.id AND b.active
 JOIN paperboat.workspace_policies p ON p.team_id=b.team_id AND `+policyStartsSync+`
 WHERE m.user_id=$1 AND m.owner_team_id IS NULL AND ($2::text[] IS NULL OR m.id=ANY($2)) ORDER BY m.id`, userID, only)
	if err != nil {
		return nil, err
	}
	for _, machine := range machines {
		syncs, err := teamSyncsOf(ctx, store, machine)
		if errors.Is(err, ErrAssignmentForbidden) { // removed meanwhile
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, t := range syncs.waiting() {
			request := TeamSyncRequest{MachineID: machine, MachineName: t.alias, TeamID: t.rule.TeamID, RepositoryID: t.rule.RepositoryID, Branch: t.rule.Branch, Changed: t.changed}
			if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(t.display_name,t.team_id),r.display_name FROM paperboat.teams t, paperboat.control_config_repositories r WHERE t.team_id=$1 AND r.id=$2`,
				t.rule.TeamID, t.rule.RepositoryID).Scan(&request.TeamName, &request.RepositoryName); err != nil {
				return nil, err
			}
			if t.assignment.RepositoryID.String != t.rule.RepositoryID {
				if request.Replaces, err = t.syncSource(ctx, store); err != nil {
					return nil, err
				}
			}
			out = append(out, request)
		}
	}
	return out, nil
}

// policyStartsSync picks the policies p worth reading: a rule with "start" has the word in its file.
const policyStartsSync = `position('"start"' IN p.source)>0`

func queryStrings(ctx context.Context, store *db.DB, query string, args ...any) ([]string, error) {
	rows, err := store.Pool().Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// AnswerTeamSync records what the owner of a machine said to the team's request for this repository. Declining also takes
// an earlier acceptance back. Nothing is written on the machine here: an accepted one starts when it is online.
func (s *ConfigAssignmentService) AnswerTeamSync(ctx context.Context, userID, machineID, repositoryID string, accept bool) error {
	syncs, err := teamSyncsOf(ctx, s.store, machineID)
	if err != nil {
		return err
	}
	if syncs.base.teamOwned || syncs.base.userID != userID {
		return ErrAssignmentForbidden
	}
	i := slices.IndexFunc(syncs.rules, func(t teamSync) bool {
		return t.rule.Start != "" && !t.rule.blocked && repositoryID != "" && t.rule.RepositoryID == repositoryID
	})
	if i < 0 {
		if slices.ContainsFunc(syncs.rules, func(t teamSync) bool { return t.rule.Start != "" && t.rule.signInDue }) {
			return workspace.ErrSSORequired
		}
		return ErrAssignmentConflict
	}
	t := syncs.rules[i]
	if accept && t.state != teamSyncWaiting && t.state != teamSyncDeclined && t.state != teamSyncStart && t.state != teamSyncRunning {
		return ErrAssignmentConflict
	}
	return s.answerTeamSync(ctx, userID, machineID, t, accept)
}

func (s *ConfigAssignmentService) answerTeamSync(ctx context.Context, userID, machineID string, t teamSync, accept bool) error {
	return s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := recordTeamSyncAnswer(ctx, tx, userID, machineID, t.rule.TeamID, t.rule.RepositoryID, accept, s.clock().UTC()); err != nil {
			return err
		}
		// Read here, behind the answer: a start that ran at the same time is stopped too. A no ends this team's sync, a yes
		// another team's.
		current, err := tx.Queries().GetControlConfigAssignment(ctx, t.environmentID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if t.assignment = current; t.live() && (current.AdoptedTeamID.String == t.rule.TeamID) != accept {
			if err := s.stopTeamSyncTx(ctx, tx, userID, current); err != nil || !accept {
				return err
			}
		}
		event := "config.sync_allowed"
		if !accept {
			event = "config.sync_stopped"
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: event, ResourceType: "environment", ResourceID: t.environmentID,
			IdempotencyKey: fmt.Sprintf("config.team_sync:%s:%d", machineID, s.clock().UnixNano()), Metadata: map[string]any{"team_id": t.rule.TeamID, "source": ConfigSourceTeamPolicy}})
	})
}

func recordTeamSyncAnswer(ctx context.Context, tx *db.Tx, userID, machineID, teamID, repositoryID string, accept bool, at time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO team_config_syncs(machine_id,team_id,owner_account,repository_id,accepted,answered_at,next_attempt_at) VALUES($1,$2,$3,$4,$5,$6,$6)
 ON CONFLICT(machine_id,team_id) DO UPDATE SET owner_account=EXCLUDED.owner_account,repository_id=EXCLUDED.repository_id,accepted=EXCLUDED.accepted,
 answered_at=EXCLUDED.answered_at,failure='',next_attempt_at=EXCLUDED.next_attempt_at`, machineID, teamID, userID, repositoryID, accept, at)
	if err != nil || !accept {
		return err
	}
	// One place at a time: a yes to this team ends the yes to another.
	_, err = tx.Exec(ctx, `UPDATE team_config_syncs SET accepted=false,answered_at=$3 WHERE machine_id=$1 AND team_id<>$2 AND accepted`, machineID, teamID, at)
	return err
}

// declineTeamSync is an owner stopping config sync with the controls every sync has: for one the team's policy started or
// asks for, that is the answer no. It reports whether nothing else is left to stop.
func (s *ConfigAssignmentService) declineTeamSync(ctx context.Context, userID, machineID string, expectedVersion int64) (bool, error) {
	t, err := teamSyncOf(ctx, s.store, machineID)
	if err != nil {
		return false, err
	}
	if t.ownChoice() { // stopping what the owner started is no answer to a team
		return false, nil
	}
	asked := !t.teamOwned && (t.state == teamSyncWaiting || t.state == teamSyncStart || t.state == teamSyncRunning)
	if !asked && !t.live() {
		return false, nil
	}
	if t.teamOwned || expectedVersion != t.assignment.Version {
		return false, ErrAssignmentConflict
	}
	if asked {
		return t.live() || expectedVersion == 0, s.answerTeamSync(ctx, userID, machineID, t, false)
	}
	return true, s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE team_config_syncs SET accepted=false,answered_at=$3 WHERE machine_id=$1 AND team_id=$2 AND accepted`, machineID, t.assignment.AdoptedTeamID.String, s.clock().UTC()); err != nil {
			return err
		}
		return s.stopTeamSyncTx(ctx, tx, userID, t.assignment)
	})
}

// stopTeamSyncTx ends what the policy started; the files stay on the machine. actor is empty when the policy ended it.
func (s *ConfigAssignmentService) stopTeamSyncTx(ctx context.Context, tx *db.Tx, actor string, a dbsqlc.ControlConfigAssignment) error {
	now := s.clock().UTC()
	tag, err := tx.Exec(ctx, `UPDATE control_config_assignments SET consent_state='revoked',accepted_at=NULL,revoked_at=$3,approved_pull_revision=NULL,approved_at=NULL,version=version+1,updated_at=$3
 WHERE id=$1 AND version=$2 AND source='team_policy' AND revoked_at IS NULL`, a.ID, a.Version, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrAssignmentConflict
	}
	if err := revokeEnvironmentConfigTx(ctx, tx, a.EnvironmentID, now); err != nil {
		return err
	}
	return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: actorType(actor), EventType: "config.sync_stopped", ResourceType: "environment", ResourceID: a.EnvironmentID,
		IdempotencyKey: fmt.Sprintf("config.team_sync_stopped:%s:%d", a.EnvironmentID, a.Version+1), Metadata: map[string]any{"team_id": a.AdoptedTeamID.String, "source": ConfigSourceTeamPolicy}})
}

func actorType(userID string) audit.ActorType {
	if userID == "" {
		return audit.ActorSystem
	}
	return audit.ActorUser
}

// revokeEnvironmentConfigTx takes back what a machine holds for the assignment it had.
func revokeEnvironmentConfigTx(ctx context.Context, tx *db.Tx, environmentID string, now time.Time) error {
	if _, err := tx.Queries().RevokeControlConfigCredentialsForEnvironment(ctx, dbsqlc.RevokeControlConfigCredentialsForEnvironmentParams{EnvironmentID: environmentID, RevokedAt: sql.NullTime{Time: now, Valid: true}}); err != nil {
		return err
	}
	if _, err := tx.Queries().RevokeControlConfigRepositoryAccessForEnvironment(ctx, dbsqlc.RevokeControlConfigRepositoryAccessForEnvironmentParams{EnvironmentID: environmentID, Now: now}); err != nil {
		return err
	}
	_, err := tx.Queries().RevokeControlConfigRepositoryLeasesForEnvironment(ctx, dbsqlc.RevokeControlConfigRepositoryLeasesForEnvironmentParams{EnvironmentID: sql.NullString{String: environmentID, Valid: true}, Now: sql.NullTime{Time: now, Valid: true}})
	return err
}

// TeamSyncPlanner has an online machine work out its config sync, by the request the console's start uses. account is the
// one the machine is enrolled for. refusal is what the person fixes, "" when it is not theirs to fix.
type TeamSyncPlanner func(ctx context.Context, account, machineID string, request configsync.PlanRequest) (plan configsync.Plan, refusal string, err error)

// ReconcileTeamSyncs starts what the policies of teams want started and stops what they no longer do. One machine's
// failure goes to failed and never holds up the others: that machine is tried again after teamSyncRetry.
func (s *ConfigAssignmentService) ReconcileTeamSyncs(ctx context.Context, access *ConfigRepositoryAccessService, plan TeamSyncPlanner, failed func(machineID string, err error)) error {
	machines, err := s.unsettledTeamSyncs(ctx)
	if err != nil {
		return err
	}
	group := errgroup.Group{}
	group.SetLimit(teamSyncsAtOnce)
	for _, machine := range machines {
		group.Go(func() error {
			if err := s.reconcileTeamSync(ctx, access, plan, machine); err != nil && !errors.Is(err, ErrAssignmentConflict) && !errors.Is(err, ErrAssignmentForbidden) {
				failed(machine, err)
			}
			return nil
		})
	}
	return group.Wait()
}

// unsettledTeamSyncs are the machines to look at: due, online ones a policy may start, and running ones it may no longer
// want. It only leaves out what is plainly in order; teamSyncOf decides.
func (s *ConfigAssignmentService) unsettledTeamSyncs(ctx context.Context) ([]string, error) {
	rows, err := s.store.Pool().Query(ctx, `SELECT p.team_id,p.source FROM paperboat.workspace_policies p WHERE p.team_id IS NOT NULL AND `+policyStartsSync+` AND paperboat.team_paid_entitled(p.team_id)`)
	if err != nil {
		return nil, err
	}
	type teamPolicy struct{ TeamID, Source string }
	policies, err := pgx.CollectRows(rows, pgx.RowToStructByPos[teamPolicy])
	if err != nil {
		return nil, err
	}
	type due struct {
		id string
		at time.Time
	}
	var start []due
	settled, wanted, wantedBy := []string{}, []string{}, []string{}
	for _, p := range policies {
		document, errs := policy.Parse([]byte(p.Source))
		if len(errs) > 0 {
			continue
		}
		type machine struct {
			ID, Tags, Repository, Branch string
			Due, Settled                 bool
			At                           time.Time
		}
		rows, err := s.store.Pool().Query(ctx, `SELECT m.id,coalesce((SELECT string_agg(t.tag,' ') FROM paperboat.workspace_policy_tags t JOIN paperboat.workspace_policies w ON w.id=t.policy_id WHERE w.team_id=$1 AND t.machine_id=m.id),''),
 CASE WHEN r.credential_capability='team_repository' THEN coalesce(r.external_repository_id,'') ELSE '' END,coalesce(r.default_branch,''),
 m.online AND m.state='online' AND m.seat_state='occupied' AND m.disconnected_at IS NULL AND coalesce(m.owner_team_id=$1 OR s.accepted,false) AND coalesce(s.next_attempt_at<=$2,true),
 coalesce(a.source='team_policy' AND a.adopted_team_id=$1 AND a.revoked_at IS NULL AND a.consent_state='accepted' AND r.state='active'
  AND (coalesce(m.owner_team_id=$1,false) OR s.accepted AND s.owner_account=m.user_id AND s.repository_id=a.repository_id
   AND NOT EXISTS(SELECT 1 FROM paperboat.workspace_policies own WHERE own.owner_account=m.user_id AND position('config_sync' IN own.source)>0))
  AND NOT coalesce(st.error_code='configuration_changed' AND st.assignment_id=a.id AND st.observed_at>a.updated_at,false),false),
 coalesce(s.next_attempt_at,m.created_at)
 FROM paperboat.team_resource_bindings b JOIN paperboat.live_user_machines m ON m.id=b.resource_id
 LEFT JOIN paperboat.control_config_assignments a ON a.machine_id=m.id LEFT JOIN paperboat.control_config_repositories r ON r.id=a.repository_id
 LEFT JOIN paperboat.control_config_sync_statuses st ON st.environment_id=m.environment_id LEFT JOIN paperboat.team_config_syncs s ON s.machine_id=m.id AND s.team_id=$1
 WHERE b.team_id=$1 AND b.resource_kind='machine' AND b.active`, p.TeamID, s.clock().UTC())
		if err != nil {
			return nil, err
		}
		machines, err := pgx.CollectRows(rows, pgx.RowToStructByPos[machine])
		if err != nil {
			return nil, err
		}
		for _, m := range machines {
			rule, _, ok := document.ConfigSyncFor(strings.Fields(m.Tags))
			if !ok || rule.Start == "" {
				continue
			}
			wanted, wantedBy = append(wanted, m.ID), append(wantedBy, p.TeamID)
			branch := rule.Branch
			if branch == "" {
				branch = "main"
			}
			if named, _ := policy.RepositoryRef(rule.Repository); m.Settled && branch == m.Branch && named != "" && named == m.Repository {
				settled = append(settled, m.ID)
			} else if m.Due {
				start = append(start, due{m.ID, m.At})
			}
		}
	}
	// What kept a sync from starting says nothing where no rule starts one any more.
	if _, err := s.store.Pool().Exec(ctx, `UPDATE paperboat.team_config_syncs SET failure='' WHERE failure<>'' AND (machine_id,team_id) NOT IN (SELECT * FROM unnest($1::text[],$2::text[]))`, wanted, wantedBy); err != nil {
		return nil, err
	}
	// Longest waiting first, whatever the team, so no team's machines keep the others out.
	slices.SortFunc(start, func(a, b due) int { return cmp.Or(a.at.Compare(b.at), strings.Compare(a.id, b.id)) })
	// Stops come first: they need no machine and take something away.
	out, err := queryStrings(ctx, s.store, `SELECT machine_id FROM paperboat.control_config_assignments WHERE source='team_policy' AND revoked_at IS NULL AND NOT (machine_id=ANY($1::text[])) ORDER BY machine_id`, settled)
	if err != nil {
		return nil, err
	}
	for _, machine := range start[:min(len(start), teamSyncsPerIteration)] {
		if !slices.Contains(out, machine.id) {
			out = append(out, machine.id)
		}
	}
	return out, nil
}

func (s *ConfigAssignmentService) reconcileTeamSync(ctx context.Context, access *ConfigRepositoryAccessService, plan TeamSyncPlanner, machineID string) error {
	t, err := teamSyncOf(ctx, s.store, machineID)
	if err != nil {
		return err
	}
	switch t.state {
	case teamSyncStop:
		return s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return s.stopTeamSyncTx(ctx, tx, "", t.assignment) })
	case teamSyncStart, teamSyncMissing:
	default: // nothing to do now: others go first the next time
		_, err := s.store.Pool().Exec(ctx, `UPDATE paperboat.team_config_syncs SET failure=CASE WHEN $4 THEN '' ELSE failure END,next_attempt_at=greatest(next_attempt_at,$2) WHERE machine_id=$1 AND next_attempt_at<=$3`,
			machineID, s.clock().UTC().Add(teamSyncRetry), s.clock().UTC(), t.state == teamSyncNone)
		return err
	}
	if claimed, err := s.claimTeamSync(ctx, machineID, t); err != nil || !claimed {
		return err
	}
	if t.state == teamSyncMissing {
		return s.teamSyncFailed(ctx, machineID, t.rule.TeamID, "The team has not connected this repository. Connect it on Config sync.")
	}
	repository, err := s.store.Queries().GetOwnedControlConfigRepository(ctx, dbsqlc.GetOwnedControlConfigRepositoryParams{ID: t.rule.RepositoryID, OwnerUserID: t.userID})
	if err != nil {
		return err
	}
	read, err := access.readTeamForPlan(ctx, repository)
	if errors.Is(err, ErrConfigRepositoryUnreachable) {
		return s.teamSyncFailed(ctx, machineID, t.rule.TeamID, "GitHub no longer lets the team read this repository. Connect it again on Config sync.")
	}
	if err != nil {
		return err
	}
	planned, refusal, err := plan(ctx, t.userID, machineID, configsync.PlanRequest{MachineName: t.alias, RepositoryID: read.RepositoryID, RepositoryName: repository.DisplayName, CloneURL: read.CloneURL, Branch: read.Branch,
		Transport: read.Transport, Mode: configsync.ModePullOnly, SharedConfig: read.SharedConfig, TeamPolicy: true, ReadOnly: true})
	if refusal != "" {
		return s.teamSyncFailed(ctx, machineID, t.rule.TeamID, refusal)
	}
	if err != nil {
		return err
	}
	return s.startTeamSync(ctx, machineID, t, planned)
}

// claimTeamSync gives one server the next try, so two do not ask the machine at once.
func (s *ConfigAssignmentService) claimTeamSync(ctx context.Context, machineID string, t teamSync) (bool, error) {
	now := s.clock().UTC()
	tag, err := s.store.Pool().Exec(ctx, `INSERT INTO paperboat.team_config_syncs AS s(machine_id,team_id,next_attempt_at) VALUES($1,$2,$3)
 ON CONFLICT(machine_id,team_id) DO UPDATE SET next_attempt_at=EXCLUDED.next_attempt_at WHERE s.next_attempt_at<=$4`, machineID, t.rule.TeamID, now.Add(teamSyncRetry), now)
	return err == nil && tag.RowsAffected() == 1, err
}

// teamSyncFailed keeps what a person has to fix; it holds names and paths of the config files, never their content.
func (s *ConfigAssignmentService) teamSyncFailed(ctx context.Context, machineID, teamID, reason string) error {
	if runes := []rune(reason); len(runes) > 500 {
		reason = string(runes[:500])
	}
	_, err := s.store.Pool().Exec(ctx, `UPDATE paperboat.team_config_syncs SET failure=$3,next_attempt_at=$4 WHERE machine_id=$1 AND team_id=$2`, machineID, teamID, reason, s.clock().UTC().Add(teamSyncRefusedRetry))
	return err
}

// startTeamSync saves what the machine worked out. The policy and the owner's answer are asked again first, and once more
// each time the machine reads the repository.
func (s *ConfigAssignmentService) startTeamSync(ctx context.Context, machineID string, t teamSync, planned configsync.Plan) error {
	if planned.Mode != configsync.ModePullOnly || !planned.AutomaticUpdates || !validConfigurationRevision(planned.Revision) {
		return errors.Join(ErrConfigSyncPlanInvalid, s.teamSyncFailed(ctx, machineID, t.rule.TeamID, "The machine did not work out its config sync."))
	}
	if err := ValidateConfigMachineRules(planned.PathRules, nil, t.rule.RepositoryID, ""); err != nil {
		return s.teamSyncFailed(ctx, machineID, t.rule.TeamID, "The config sync files of the machine or the repository cannot be used as they are. Run `pb config sync validate` on the machine to see why.")
	}
	current, err := teamSyncOf(ctx, s.store, machineID)
	if err != nil {
		return err
	}
	if current.state != teamSyncStart || current.rule.RepositoryID != t.rule.RepositoryID || current.assignment.Version != t.assignment.Version || s.warningRevision == "" {
		return ErrAssignmentConflict
	}
	rules, err := json.Marshal(emptyRuleLists(planned.PathRules))
	if err != nil {
		return err
	}
	id, err := randomHex("assignment")
	if err != nil {
		return err
	}
	return s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// Held until the end: an owner who says no at this moment either comes first, or finds it started and stops it.
		tag, err := tx.Exec(ctx, `UPDATE team_config_syncs SET failure='' WHERE machine_id=$1 AND team_id=$5 AND ($2 OR accepted AND owner_account=$3 AND repository_id=$4)`, machineID, t.teamOwned, t.userID, t.rule.RepositoryID, t.rule.TeamID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrAssignmentConflict
		}
		started, err := s.saveAssignmentTx(ctx, tx, "", dbsqlc.SetControlConfigAssignmentParams{
			AssignmentID: id, EnvironmentID: t.environmentID, RepositoryID: sql.NullString{String: t.rule.RepositoryID, Valid: true}, Mode: ConfigModePullOnly, ConsentState: "pending",
			WarningRevision: sql.NullString{String: s.warningRevision, Valid: true}, AutomaticUpdates: true, ExpectedVersion: t.assignment.Version, Now: s.clock().UTC(), PathRules: rules,
			RepositoryBindings: []byte("[]"), ConfigurationRevision: planned.Revision, Source: ConfigSourceTeamPolicy, AdoptedTeamID: nullableString(t.rule.TeamID)})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAssignmentConflict
		}
		if err != nil {
			return err
		}
		if _, err := tx.Queries().AcceptControlConfigConsent(ctx, dbsqlc.AcceptControlConfigConsentParams{EnvironmentID: t.environmentID, WarningRevision: started.WarningRevision,
			ExpectedVersion: started.Version, Now: sql.NullTime{Time: s.clock().UTC(), Valid: true}}); err != nil {
			return err
		}
		return nil
	})
}

// readTeamForPlan is readForPlan for what the team's policy starts: nobody's own right to the repository counts.
func (s *ConfigRepositoryAccessService) readTeamForPlan(ctx context.Context, repository dbsqlc.ControlConfigRepository) (ConfigRepositoryReadAccess, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	branch, cloneURL := repository.DefaultBranch.String, repository.CloneUrl.String
	if ConfigRepositoryTeam(repository) == "" || !validConfigBranch(branch) || !safeRepositoryCoordinate(cloneURL) || s.issuer == nil {
		return ConfigRepositoryReadAccess{}, ErrConfigRepositoryAccessInvalid
	}
	issued, shared, err := s.issueTeam(ctx, repository, true)
	if err == nil && shared == nil {
		shared, err = s.issuer.ReadSharedFileWithToken(ctx, issued.Token, repository.ExternalRepositoryID.String, branch)
	}
	if err != nil {
		return ConfigRepositoryReadAccess{}, err
	}
	return ConfigRepositoryReadAccess{RepositoryID: repository.ID, CloneURL: cloneURL, Branch: branch, Transport: "https", SharedConfig: shared}, nil
}
