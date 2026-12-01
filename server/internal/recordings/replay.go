package recordings

import (
	"bytes"
	"context"
	"errors"

	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/recording"
)

// Filter narrows List.
type Filter struct {
	MachineID string
	SessionID string
	Limit     int
	Offset    int
}

const maxListLimit = 200

// List is GET /v1/teams/{team}/recordings: owners and admins see every recording of the team, other members those
// on machines where they may replay.
func (s *Service) List(ctx context.Context, account, workspace string, f Filter) (recording.List, error) {
	if f.Limit == 0 {
		f.Limit = 50
	}
	if f.Limit < 1 || f.Limit > maxListLimit || f.Offset < 0 || len(f.MachineID) > 128 || len(f.SessionID) > 128 {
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
		var machines []string // nil: every machine
		if role != "owner" && role != "admin" {
			if machines, err = textColumn(ctx, tx, `SELECT m FROM (SELECT DISTINCT machine_id AS m FROM session_recordings WHERE team_id = $1) d
 WHERE NOT isempty(paperboat.workspace_policy_rule_ports($2, $1, m, 'recording_view'))`, team, account); err != nil {
				return err
			}
		}
		where := `team_id = $1 AND ($2 = '' OR machine_id = $2) AND ($3 = '' OR session_id = $3) AND ($4::text[] IS NULL OR machine_id = ANY($4))`
		args := []any{team, f.MachineID, f.SessionID, machines}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM session_recordings WHERE `+where, args...).Scan(&out.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, machine_id, machine_name, session_id, trigger, coalesce(started_by, ''), accounts, started_at, ended_at, bytes, segments, archived_segments, state
 FROM session_recordings WHERE `+where+` ORDER BY started_at DESC, id LIMIT $5 OFFSET $6`, append(args, f.Limit, f.Offset)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r recording.Recording
			if err := rows.Scan(&r.ID, &r.MachineID, &r.MachineName, &r.SessionID, &r.Trigger, &r.StartedBy, &r.Accounts, &r.StartedAt, &r.EndedAt, &r.Bytes, &r.Segments, &r.ArchivedSegments, &r.State); err != nil {
				return err
			}
			out.Recordings = append(out.Recordings, r)
		}
		return rows.Err()
	})
	return out, err
}

// target is a recording a viewer may replay now.
type target struct {
	team, machine, session, environment string
	owner                               string // the machine's account: its transport root signs the machine's certificate
	keyGeneration                       int64
}

// authorizeTx checks, in order: the recording exists, the account is the owner of its personal scope or a member of its team on
// the Teams plan with a recording_view rule covering its machine, it is not deleted and its machine still exists.
func authorizeTx(ctx context.Context, tx *db.Tx, account, id string, archive bool) (target, error) {
	var t target
	var state string
	if !recording.ValidRecordingID(id) {
		return t, ErrNotFound
	}
	err := tx.QueryRow(ctx, `SELECT team_id, machine_id, session_id, key_generation, state FROM session_recordings WHERE id = $1`, id).Scan(&t.team, &t.machine, &t.session, &t.keyGeneration, &state)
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
		if _, err := memberTx(ctx, tx, account, t.team, teams.PermissionTeamRead); err != nil {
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
	if state == recording.StateDeleted && !archive {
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
		t, err = authorizeTx(ctx, tx, account, id, false)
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
	if archive && (in.CLIClientSessionID != "" || in.BrowserPublicKeySHA256 != "") || in.Source != "" && !archive ||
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
		if out.ViewerKey, err = s.viewerKeyTx(ctx, tx, account, t.team, t.keyGeneration); err != nil {
			return err
		}
		if out.Chain, err = chainTx(ctx, tx, t.team, t.keyGeneration, out.ViewerKey.Generation); err != nil {
			return err
		}
		jti := "token_" + uuid.NewString()
		if err := auditTx(ctx, tx, account, t.team, "recording_replayed", jti, map[string]any{"recording_id": id, "machine_id": t.machine, "session_id": t.session, "generation": t.keyGeneration, "source": sourceName(archive)}); err != nil {
			return err
		}
		if archive {
			return s.archiveReplayTx(ctx, tx, t, id, &out)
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
		if len(l.SealedPrevious) == 0 {
			return nil, ErrKeyUnavailable // a reset generation carries no bundle: older recordings cannot be opened
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if int64(len(out)) != top-from {
		return nil, ErrKeyUnavailable
	}
	return out, nil
}
