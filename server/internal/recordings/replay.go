package recordings

import (
	"bytes"
	"context"
	"errors"
	"slices"

	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"github.com/pinksaucepasta/paperboat/shared/recording"
)

// Filter narrows List.
type Filter struct {
	MachineID string
	SessionID string
	Kind      string // recording.KindTerminal, recording.KindExec or "" for both
	Deleted   bool   // only the deleted ones; without it they are left out
	Q         string // the machine, session or recording id contains it
	// WithoutCommands leaves the sealed command lines out (and so writes no recording_commands_listed event).
	WithoutCommands bool
	Limit           int
	Offset          int
}

const maxListLimit = paging.MaximumLimit

// List is GET /v1/teams/{team}/recordings: owners and admins see every recording of the team, other members those
// on machines where they may replay.
func (s *Service) List(ctx context.Context, account, workspace string, f Filter) (recording.List, error) {
	if f.Limit == 0 {
		f.Limit = 50
	}
	if f.Limit < 1 || f.Limit > maxListLimit || f.Offset < 0 || len(f.MachineID) > 128 || len(f.SessionID) > 128 ||
		f.Kind != "" && f.Kind != recording.KindTerminal && f.Kind != recording.KindExec {
		return recording.List{}, ErrInvalid
	}
	out := recording.List{Recordings: []recording.Recording{}}
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		out = recording.List{Recordings: []recording.Recording{}}
		team, role, err := scopeTx(ctx, tx, account, workspace, teams.PermissionTeamRead)
		if err != nil {
			return err
		}
		var machines, viewable []string // machines nil: every machine; viewable: where the account may replay (team scope)
		if !isPersonalScope(team) {
			if viewable, err = textColumn(ctx, tx, `SELECT m FROM (SELECT DISTINCT machine_id AS m FROM session_recordings WHERE team_id = $1) d
 WHERE NOT isempty(paperboat.workspace_policy_rule_ports($2, $1, m, 'recording_view'))`, team, account); err != nil {
				return err
			}
		}
		if role != "owner" && role != "admin" {
			machines = viewable
		}
		where := `team_id = $1 AND ($2 = '' OR machine_id = $2) AND ($3 = '' OR session_id = $3) AND ($4::text[] IS NULL OR machine_id = ANY($4))
 AND ($5 = '' OR kind = $5) AND ($7::text IS NULL OR paperboat.api_token_scope_sees($7, machine_id, ARRAY['recording_view']))
 AND ($6 = '' OR position(lower($6) in lower(machine_name||' '||session_id||' '||id))>0)`
		if f.Deleted {
			where += ` AND state = 'deleted'`
		} else {
			where += ` AND state <> 'deleted'`
		}
		args := []any{team, f.MachineID, f.SessionID, machines, f.Kind, f.Q, auth.ScopedToken(ctx)}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM session_recordings WHERE `+where, args...).Scan(&out.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, machine_id, machine_name, session_id, kind, name_sealed, command_sealed, run_as, exit_code, key_generation, trigger, coalesce(started_by, ''), accounts, started_at, ended_at, bytes, segments, archived_segments, state, key_sealed IS NOT NULL
 FROM session_recordings WHERE `+where+` ORDER BY started_at DESC, id LIMIT $8 OFFSET $9`, append(args, f.Limit, f.Offset)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r recording.Recording
			if err := rows.Scan(&r.ID, &r.MachineID, &r.MachineName, &r.SessionID, &r.Kind, &r.NameSealed, &r.CommandSealed, &r.RunAs, &r.ExitCode, &r.KeyGeneration, &r.Trigger, &r.StartedBy, &r.Accounts, &r.StartedAt, &r.EndedAt, &r.Bytes, &r.Segments, &r.ArchivedSegments, &r.State, &r.Shareable); err != nil {
				return err
			}
			// Owners and admins list every recording but open its name and command only where they may replay
			// (authorizeTx). A deleted recording is replayable only from its archive, so are they.
			mayReplay := isPersonalScope(team) || slices.Contains(viewable, r.MachineID)
			r.Shareable = r.Shareable && mayReplay && r.State == stateEnded
			if f.WithoutCommands || !mayReplay || r.State == recording.StateDeleted && r.ArchivedSegments == 0 {
				r.NameSealed, r.CommandSealed = nil, nil
			}
			out.Recordings = append(out.Recordings, r)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		if err := s.shareStatusTx(ctx, tx, team, out.Recordings); err != nil {
			return err
		}
		return s.commandKeysTx(ctx, tx, account, team, &out)
	})
	if err == nil {
		out.Pagination = paging.Offsets(f.Limit, f.Offset, len(out.Recordings), int(out.Total))
	}
	return out, err
}

// commandKeysTx adds the caller's key copy and the chain down to the oldest key generation of the page's sealed
// names and commands, when there is one and the caller holds a copy sealed to their current vault.
func (s *Service) commandKeysTx(ctx context.Context, tx *db.Tx, account, team string, out *recording.List) error {
	s.auditCommandsTx(ctx, tx, account, team, out)
	oldest := int64(0)
	for _, r := range out.Recordings {
		if (r.NameSealed != nil || r.CommandSealed != nil) && (oldest == 0 || r.KeyGeneration < oldest) {
			oldest = r.KeyGeneration
		}
	}
	if oldest == 0 {
		return nil
	}
	key, err := s.viewerKeyTx(ctx, tx, account, team, 0)
	if errors.Is(err, ErrKeyPending) {
		return nil
	}
	if err != nil {
		return err
	}
	out.TeamID, out.ViewerKey = team, &key
	if oldest < key.Generation {
		out.Chain, err = chainLinksTx(ctx, tx, team, oldest, key.Generation)
	}
	return err
}

// auditCommandsTx writes, before a page hands out execs' sealed command lines, one recording_commands_listed event (one per
// viewer, workspace and minute: a reload adds none). When the write fails the page is served without the commands.
func (s *Service) auditCommandsTx(ctx context.Context, tx *db.Tx, account, team string, out *recording.List) {
	count, ids := 0, []string{}
	for _, r := range out.Recordings {
		if r.Kind != recording.KindExec || r.CommandSealed == nil {
			continue
		}
		count++
		// Team activity metadata holds at most 1 KiB per value: 20 recording ids fit.
		if len(ids) < 20 {
			ids = append(ids, r.ID)
		}
	}
	if count == 0 {
		return
	}
	operation := "recording-commands:" + s.now().UTC().Truncate(time.Minute).Format(time.RFC3339)
	_, err := tx.Exec(ctx, `SAVEPOINT recording_commands_audit`)
	if err == nil {
		if err = auditTx(ctx, tx, account, team, "recording.commands_listed", operation, map[string]any{"count": count, "recording_ids": ids}); err != nil {
			_, _ = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT recording_commands_audit`)
		}
	}
	if err == nil {
		return
	}
	for i := range out.Recordings {
		if out.Recordings[i].Kind == recording.KindExec {
			out.Recordings[i].CommandSealed = nil
		}
	}
}

// target is a recording a viewer may replay now.
type target struct {
	team, machine, session, environment  string
	owner                                string // the machine's account: its transport root signs the machine's certificate
	keyGeneration                        int64
	kind                                 string
	nameSealed, commandSealed, keySealed []byte
	runAs                                *string
	exitCode                             *int32
	state                                string
	started                              time.Time
	ended                                *time.Time
	archived                             int64
}

// authorizeTx checks, in order: the recording exists, the account is the owner of its personal scope or a member of its team on
// the Team plan with a recording_view rule covering its machine, it is not deleted and its machine still exists.
func authorizeTx(ctx context.Context, tx *db.Tx, account, id string, archive bool) (target, error) {
	t, err := replayableTx(ctx, tx, account, id, archive)
	if signInMatters(t, err) {
		if sso := teams.SSOGuardTx(ctx, tx, t.team, account); sso != nil {
			return t, sso
		}
	}
	return t, err
}

// signInMatters is whether a team member's request goes on to the SSO sign-in: also where the policy refuses it, which it
// does to everybody whose sign-in is due.
func signInMatters(t target, err error) bool {
	return (err == nil || errors.Is(err, ErrForbidden)) && !isPersonalScope(t.team)
}

// authorizeReadTx is authorizeTx in a read-only transaction: it records nothing.
func authorizeReadTx(ctx context.Context, tx *db.Tx, account, id string) (target, error) {
	t, err := replayableTx(ctx, tx, account, id, false)
	if signInMatters(t, err) {
		if _, sso := teams.SSOCheckTx(ctx, tx, t.team, account); sso != nil {
			return t, sso
		}
	}
	return t, err
}

// replayableTx is authorizeTx without the team's SSO session, which only the account's own request needs: a share
// outlives its creator's sign-in.
func replayableTx(ctx context.Context, tx *db.Tx, account, id string, archive bool) (target, error) {
	var t target
	if !recording.ValidRecordingID(id) {
		return t, ErrNotFound
	}
	err := tx.QueryRow(ctx, `SELECT team_id, machine_id, session_id, key_generation, state, kind, name_sealed, command_sealed, key_sealed, run_as, exit_code, started_at, ended_at, archived_segments FROM session_recordings WHERE id = $1`, id).
		Scan(&t.team, &t.machine, &t.session, &t.keyGeneration, &t.state, &t.kind, &t.nameSealed, &t.commandSealed, &t.keySealed, &t.runAs, &t.exitCode, &t.started, &t.ended, &t.archived)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	if err != nil {
		return t, err
	}
	if isPersonalScope(t.team) {
		if t.team != personalScope(account) {
			return t, ErrNotFound
		}
	} else {
		if _, err := membershipTx(ctx, tx, account, t.team, teams.PermissionTeamRead); err != nil {
			if errors.Is(err, ErrForbidden) {
				return t, ErrNotFound
			}
			return t, err
		}
		var allowed bool
		if err := tx.QueryRow(ctx, `SELECT NOT isempty(paperboat.workspace_policy_rule_ports($1, $2, $3, 'recording_view'))`, account, t.team, t.machine).Scan(&allowed); err != nil {
			return t, err
		}
		if !allowed {
			return t, ErrForbidden
		}
	}
	if t.state == recording.StateDeleted && !archive {
		return t, ErrDeleted
	}
	err = tx.QueryRow(ctx, `SELECT environment_id, user_id FROM user_machines WHERE id = $1 AND deleted_at IS NULL AND revoked_at IS NULL`, t.machine).Scan(&t.environment, &t.owner)
	if errors.Is(err, pgx.ErrNoRows) && !archive {
		return t, ErrDeleted // the machine, and the recording with it, is gone
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return t, nil // the archive outlives its machine
	}
	return t, err
}

// ResolveReplay re-checks a browser replay channel at its admission (browserterminal.RecordingReplays).
func (s *Service) ResolveReplay(ctx context.Context, account, id string) (team, machine, owner string, err error) {
	var t target
	err = s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		t, err = authorizeReadTx(ctx, tx, account, id)
		return err
	})
	return recording.WorkspaceOf(t.team), t.machine, t.owner, err
}

// Replay is POST /v1/recordings/{id}/replay. In one transaction: authorizeTx, the viewer's sealed copy, the replay
// audit event, and only then the ticket. Without the audit event there is no ticket; a ticket the transaction did
// not commit is never returned. The native form also admits the CLI endpoint to the machine for the ticket's
// lifetime. The browser form returns no ticket: the caller then issues the browser ticket (the audit event is
// already committed), and the host credential is minted at edge admission.
func (s *Service) Replay(ctx context.Context, account, id string, in recording.ReplayRequest) (recording.Replay, error) {
	archive := in.Source == recording.SourceBucket
	if archive && (in.CLIClientSessionID != "" || in.BrowserPublicKeySHA256 != "") || (in.Source != "" || in.Complete) && !archive ||
		!archive && ((in.CLIClientSessionID == "") == (in.BrowserPublicKeySHA256 == "") || len(in.CLIClientSessionID) > 128) {
		return recording.Replay{}, ErrInvalid
	}
	var out recording.Replay
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		t, err := authorizeTx(ctx, tx, account, id, archive)
		if err != nil {
			return err
		}
		out.MachineID, out.TeamID, out.KeyGeneration = t.machine, t.team, t.keyGeneration
		out.Kind, out.NameSealed, out.CommandSealed, out.RunAs, out.ExitCode = t.kind, t.nameSealed, t.commandSealed, t.runAs, t.exitCode
		if out.ViewerKey, err = s.viewerKeyTx(ctx, tx, account, t.team, t.keyGeneration); err != nil {
			return err
		}
		if out.Chain, err = chainTx(ctx, tx, t.team, t.keyGeneration, out.ViewerKey.Generation); err != nil {
			return err
		}
		jti := "token_" + uuid.NewString()
		if err := auditTx(ctx, tx, account, t.team, "recording.replayed", jti, map[string]any{"recording_id": id, "machine_id": t.machine, "session_id": t.session, "generation": t.keyGeneration, "source": sourceName(archive)}); err != nil {
			return err
		}
		if archive {
			return s.archiveReplayTx(ctx, tx, t, id, in.Complete, &out)
		}
		if in.CLIClientSessionID == "" {
			return nil
		}
		now := s.now().UTC()
		expires := now.Add(recording.TicketLifetime)
		if err := admitNativeTx(ctx, tx, jti, id, account, in.CLIClientSessionID, t.machine, expires); err != nil {
			return err
		}
		issuer, err := admission.New(s.signer, recording.TicketLifetime)
		if err != nil {
			return err
		}
		credential, err := issuer.Issue(mint.CredentialInput{Issuer: s.issuer, Audience: "paperboat-machine", Subject: account, JTI: jti, IssuedAt: now, ExpiresAt: expires,
			CredentialClass: recording.CredentialClass, Scopes: []string{recording.Scope}, EnvironmentID: t.environment, AccountID: account, UserID: account, WorkspaceID: recording.WorkspaceOf(t.team),
			MachineID: t.machine, ResourceKind: recording.ResourceKind, ResourceID: id, CLIClientSessionID: in.CLIClientSessionID})
		if err != nil {
			return err
		}
		out.Ticket = credential.Token
		return nil
	})
	if err != nil {
		return recording.Replay{}, err
	}
	return out, nil
}

// Rename is PUT /v1/recordings/{id}/name: whoever may replay a recording, and so holds its key, may name it.
func (s *Service) Rename(ctx context.Context, account, id string, in recording.Name) error {
	if !recording.ValidNameSealed(in.NameSealed) || in.ShareNameSealed != nil && !recording.ValidNameSealed(in.ShareNameSealed) {
		return ErrInvalid
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		t, err := authorizeTx(ctx, tx, account, id, true)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE session_recordings SET name_sealed = $2 WHERE id = $1`, id, in.NameSealed); err != nil {
			return err
		}
		if in.ShareNameSealed != nil {
			if _, err := tx.Exec(ctx, `UPDATE recording_shares SET name_sealed = $2, updated_at = now() WHERE recording_id = $1`, id, in.ShareNameSealed); err != nil {
				return err
			}
		}
		return auditTx(ctx, tx, account, t.team, "recording.renamed", "recording-name:"+uuid.NewString(), map[string]any{"recording_id": id, "machine_id": t.machine})
	})
}

func sourceName(archive bool) string {
	if archive {
		return recording.SourceBucket
	}
	return "machine"
}

// maxNativeAdmissions bounds one account's live replay admissions (each one peer network scope).
const maxNativeAdmissions = 32

// admitNativeTx lets the account's CLI endpoint reach the machine for capability recording until expires
// (peersessions reads recording_native_admissions), and moves both endpoints' peer network so they pick it up now.
func admitNativeTx(ctx context.Context, tx *db.Tx, jti, id, account, cli, machine string, expires time.Time) error {
	var active bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM cli_client_sessions WHERE id = $1 AND user_id = $2 AND state = 'active' AND revoked_at IS NULL)`, cli, account).Scan(&active); err != nil {
		return err
	}
	if !active {
		return ErrInvalid
	}
	var live int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM recording_native_admissions WHERE account_id = $1 AND expires_at > now()`, account).Scan(&live); err != nil {
		return err
	}
	if live >= maxNativeAdmissions {
		return ErrTooMany
	}
	if _, err := tx.Exec(ctx, `INSERT INTO recording_native_admissions(id, recording_id, account_id, native_cli_session_id, machine_id, expires_at) VALUES ($1, $2, $3, $4, $5, $6)`,
		jti, id, account, cli, machine, expires); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE peer_network_identities n SET config_generation = config_generation + 1, updated_at = now()
 WHERE (n.user_id = $1 AND n.endpoint_id = $2) OR (n.endpoint_id = $3 AND n.user_id = (SELECT user_id FROM user_machines WHERE id = $3))`, account, cli, machine); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `SELECT paperboat.publish_machine_topic(ARRAY[$1::text], 'peer_network')`, machine)
	return err
}

// viewerKeyTx is account's sealed copy, still sealed to their current vault and new enough to open a recording of
// generation want.
func (s *Service) viewerKeyTx(ctx context.Context, tx *db.Tx, account, team string, want int64) (recording.SealedKey, error) {
	var k recording.SealedKey
	var sealedTo []byte
	err := tx.QueryRow(ctx, `SELECT generation, recipient_sharing_public, sealed FROM recording_key_grants WHERE team_id = $1 AND account_id = $2`, team, account).Scan(&k.Generation, &sealedTo, &k.Sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return k, ErrKeyPending
	}
	if err != nil {
		return k, err
	}
	current, err := s.sharingKeyTx(ctx, tx, account)
	if err != nil {
		return k, err
	}
	if current == nil || !bytes.Equal(current, sealedTo) || k.Generation < want {
		return k, ErrKeyPending
	}
	return k, nil
}

// chainTx lists the links from generation top down to from+1: each opens the generation below it.
func chainTx(ctx context.Context, tx *db.Tx, team string, from, top int64) ([]recording.ChainLink, error) {
	out, err := chainLinksTx(ctx, tx, team, from, top)
	if err == nil && int64(len(out)) != top-from {
		return nil, ErrKeyUnavailable // a reset generation carries no bundle: older recordings cannot be opened
	}
	return out, err
}

// chainLinksTx lists the links from generation top down to from+1, stopping at the first one missing or reset.
func chainLinksTx(ctx context.Context, tx *db.Tx, team string, from, top int64) ([]recording.ChainLink, error) {
	rows, err := tx.Query(ctx, `SELECT generation, sealed_previous FROM recording_keys WHERE team_id = $1 AND generation > $2 AND generation <= $3 ORDER BY generation DESC`, team, from, top)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []recording.ChainLink{}
	for rows.Next() {
		var l recording.ChainLink
		if err := rows.Scan(&l.Generation, &l.SealedPrevious); err != nil {
			return nil, err
		}
		if l.Generation != top-int64(len(out)) || len(l.SealedPrevious) == 0 {
			break
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
