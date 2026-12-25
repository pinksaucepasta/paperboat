package recordings

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/policy"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/viewerallow"
)

// Sharing one recording by link (shared/recording share.go). The server decides who may read the bytes; it holds no key
// that opens them. A share lives as long as its creator may replay the recording, the workspace's policy and plan allow
// its audience, and it has not expired: all of it is checked again each time a share is opened and while it is read.

var (
	ErrShareEnded      = errors.New("this recording is not shared any more")
	ErrShareSignIn     = errors.New("this recording is shared with people who sign in: sign in")
	ErrShareNotAllowed = errors.New("this recording is not shared with this account")
	ErrShareExists     = errors.New("the recording is already shared")
	ErrShareRunning    = errors.New("a recording can be shared once it has ended")
	ErrShareNoKey      = errors.New("the machine did not report this recording's key")
)

// ShareRefusedError is an audience the workspace does not share with: its policy (recording.ShareRefusedPolicy) or its
// plan (recording.ShareRefusedPlan).
type ShareRefusedError struct{ Audience, Reason string }

func (e *ShareRefusedError) Error() string {
	return "the workspace's " + e.Reason + " does not share recordings with " + e.Audience
}

const stateEnded = "ended"

// shareRow is one recording_shares row that has not expired.
type shareRow struct {
	recording.Share
	recordingID           string
	keySealed, nameSealed []byte
}

func (s *Service) shareRowTx(ctx context.Context, tx *db.Tx, column, id string) (shareRow, error) {
	var r shareRow
	err := tx.QueryRow(ctx, `SELECT id, recording_id, created_by, audience, allowed_emails, expires_at, secret_sealed, key_sealed, name_sealed, created_at
 FROM recording_shares WHERE `+column+` = $1 AND (expires_at IS NULL OR expires_at > $2)`, id, s.now().UTC()).
		Scan(&r.ID, &r.recordingID, &r.CreatedBy, &r.Audience, &r.AllowedEmails, &r.ExpiresAt, &r.SecretSealed, &r.keySealed, &r.nameSealed, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrShareEnded
	}
	return r, err
}

// shareRefusalsTx is why scope cannot share with everybody, and with chosen people or its team ("" when it can).
func shareRefusalsTx(ctx context.Context, tx *db.Tx, scope string) (public, emails string, err error) {
	workspace := teams.Workspace{TeamID: scope}
	if isPersonalScope(scope) {
		workspace = teams.Workspace{Owner: strings.TrimPrefix(scope, personalPrefix)}
		var gated bool
		if err := tx.QueryRow(ctx, `SELECT paperboat.workspace_navigation_gated('recording', $1, $2, NULL)`, scope, workspace.Owner).Scan(&gated); err != nil {
			return "", "", err
		}
		if gated {
			public = recording.ShareRefusedPlan
		}
	}
	mode, err := teams.RecordingSharingTx(ctx, tx, workspace)
	switch mode {
	case policy.RecordingSharingAnyone:
	case policy.RecordingSharingEmails:
		public = recording.ShareRefusedPolicy
	default:
		public, emails = recording.ShareRefusedPolicy, recording.ShareRefusedPolicy
	}
	return public, emails, err
}

func shareRefusalTx(ctx context.Context, tx *db.Tx, scope, audience string) error {
	if audience == recording.ShareTeam && isPersonalScope(scope) {
		return ErrInvalid // nobody but its owner is in a personal workspace
	}
	public, emails, err := shareRefusalsTx(ctx, tx, scope)
	if err != nil {
		return err
	}
	if reason := map[string]string{recording.SharePublic: public, recording.ShareEmails: emails, recording.ShareTeam: emails}[audience]; reason != "" {
		return &ShareRefusedError{Audience: audience, Reason: reason}
	}
	return nil
}

// liveShareTx is the share in column = id and its recording, when nothing has ended it; else ErrShareEnded.
func (s *Service) liveShareTx(ctx context.Context, tx *db.Tx, column, id string) (shareRow, target, error) {
	row, err := s.shareRowTx(ctx, tx, column, id)
	if err != nil {
		return row, target{}, err
	}
	var active bool
	if err := tx.QueryRow(ctx, `SELECT status = 'active' FROM users WHERE id = $1`, row.CreatedBy).Scan(&active); err != nil {
		return row, target{}, err
	}
	if !active {
		return row, target{}, ErrShareEnded
	}
	t, err := replayableTx(ctx, tx, row.CreatedBy, row.recordingID, false)
	if err == nil {
		err = shareRefusalTx(ctx, tx, t.team, row.Audience)
	}
	var refused *ShareRefusedError
	if errors.As(err, &refused) || errors.Is(err, ErrNotFound) || errors.Is(err, ErrForbidden) || errors.Is(err, ErrDeleted) || errors.Is(err, ErrNeedsTeam) {
		err = ErrShareEnded
	}
	return row, t, err
}

// visitorTx admits visitor (an account, "" for nobody signed in) to a live share of team's recording. A share for chosen
// people admits the verified addresses on its list and whoever may replay the recording anyway; a share for the team
// its members, whose team may ask for its own sign-in (ErrSSORequired).
func visitorTx(ctx context.Context, tx *db.Tx, row shareRow, team, visitor string) error {
	if row.Audience == recording.SharePublic {
		return nil
	}
	if visitor == "" {
		return ErrShareSignIn
	}
	var email string
	var verified, active bool
	err := tx.QueryRow(ctx, `SELECT primary_email, email_verified, status = 'active' FROM users WHERE id = $1`, visitor).Scan(&email, &verified, &active)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !active {
		return ErrShareNotAllowed
	}
	if err != nil {
		return err
	}
	if row.Audience == recording.ShareTeam {
		_, err := membershipTx(ctx, tx, visitor, team, teams.PermissionTeamRead)
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrForbidden) || errors.Is(err, ErrNeedsTeam) {
			return ErrShareNotAllowed
		}
		if err == nil {
			_, err = teams.SSOCheckTx(ctx, tx, team, visitor)
		}
		return err
	}
	if verified && viewerallow.Allows(row.AllowedEmails, email) {
		return nil
	}
	_, err = authorizeReadTx(ctx, tx, visitor, row.recordingID)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrForbidden) || errors.Is(err, ErrNeedsTeam) {
		return ErrShareNotAllowed
	}
	return err
}

// ShareState is GET /v1/recordings/{id}/share.
func (s *Service) ShareState(ctx context.Context, account, id string) (recording.ShareState, error) {
	var out recording.ShareState
	err := s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = recording.ShareState{}
		t, err := authorizeReadTx(ctx, tx, account, id)
		if err := shareable(t, err); err != nil {
			return err
		}
		out.TeamID, out.KeyGeneration, out.KeySealed, out.NameSealed, out.CommandSealed = t.team, t.keyGeneration, t.keySealed, t.nameSealed, t.commandSealed
		if out.PublicRefused, out.EmailsRefused, err = shareRefusalsTx(ctx, tx, t.team); err != nil {
			return err
		}
		row, _, err := s.liveShareTx(ctx, tx, "recording_id", id)
		if err == nil {
			out.Share = &row.Share
		} else if !errors.Is(err, ErrShareEnded) {
			return err
		}
		if out.ViewerKey, err = s.viewerKeyTx(ctx, tx, account, t.team, t.keyGeneration); err != nil {
			return err
		}
		out.Chain, err = chainTx(ctx, tx, t.team, t.keyGeneration, out.ViewerKey.Generation)
		return err
	})
	return out, err
}

// shareable is why an authorized recording (authorizeTx's answer) cannot be shared: it still runs, or its data key is not known.
func shareable(t target, err error) error {
	switch {
	case err != nil:
		return err
	case t.state != stateEnded:
		return ErrShareRunning
	case t.keySealed == nil:
		return ErrShareNoKey
	}
	return nil
}

// shareAudience checks who a share is for: the canonical list of a share for chosen people, none for the others.
func shareAudience(audience string, emails []string) ([]string, error) {
	switch audience {
	case recording.SharePublic, recording.ShareTeam:
		if len(emails) == 0 {
			return []string{}, nil
		}
	case recording.ShareEmails:
		if list, err := viewerallow.Canonical(emails); err == nil {
			return list, nil
		}
	}
	return nil, ErrInvalid
}

func (s *Service) shareExpiry(ttl int64) *time.Time {
	if ttl == 0 {
		return nil
	}
	at := s.now().UTC().Add(time.Duration(ttl) * time.Second)
	return &at
}

// CreateShare is POST /v1/recordings/{id}/share. It takes the place of a share that ended; a live one is changed or
// stopped instead, so a link somebody holds never dies by surprise.
func (s *Service) CreateShare(ctx context.Context, account, id string, in recording.ShareCreate) (recording.Share, error) {
	emails, err := shareAudience(in.Audience, in.AllowedEmails)
	if err != nil || !in.ShareKeys.Valid() || !recording.ValidShareTTL(in.TTLSeconds) {
		return recording.Share{}, ErrInvalid
	}
	var row shareRow
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		t, err := authorizeTx(ctx, tx, account, id, false)
		if err := shareable(t, err); err != nil {
			return err
		}
		if err := shareRefusalTx(ctx, tx, t.team, in.Audience); err != nil {
			return err
		}
		if _, _, err := s.liveShareTx(ctx, tx, "recording_id", id); err == nil {
			return ErrShareExists
		} else if !errors.Is(err, ErrShareEnded) {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM recording_shares WHERE recording_id = $1`, id); err != nil {
			return err
		}
		random := make([]byte, 16)
		if _, err := rand.Read(random); err != nil {
			return err
		}
		share := "rsh_" + base64.RawURLEncoding.EncodeToString(random)
		tag, err := tx.Exec(ctx, `INSERT INTO recording_shares(id, recording_id, machine_id, created_by, audience, allowed_emails, expires_at, secret_sealed, key_sealed, name_sealed)
 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) ON CONFLICT (recording_id) DO NOTHING`, share, id, t.machine, account, in.Audience, emails, s.shareExpiry(in.TTLSeconds), in.SecretSealed, in.KeySealed, in.NameSealed)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrShareExists
		}
		if err := shareAuditTx(ctx, tx, account, t, id, share, "recording.shared", in.Audience); err != nil {
			return err
		}
		row, err = s.shareRowTx(ctx, tx, "id", share)
		return err
	})
	return row.Share, err
}

// UpdateShare is PATCH /v1/recordings/{id}/share: who opens it and until when. The link stays the same.
func (s *Service) UpdateShare(ctx context.Context, account, id string, in recording.ShareUpdate) (recording.Share, error) {
	if in.Audience == "" && (in.TTLSeconds == nil || in.AllowedEmails != nil) || in.TTLSeconds != nil && !recording.ValidShareTTL(*in.TTLSeconds) {
		return recording.Share{}, ErrInvalid
	}
	var emails []string
	if in.Audience != "" {
		var err error
		if emails, err = shareAudience(in.Audience, in.AllowedEmails); err != nil {
			return recording.Share{}, err
		}
	}
	var row shareRow
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		t, err := authorizeTx(ctx, tx, account, id, false)
		if err != nil {
			return err
		}
		if row, err = s.shareRowTx(ctx, tx, "recording_id", id); err != nil {
			return err
		}
		if err := shareRefusalTx(ctx, tx, t.team, cmp.Or(in.Audience, row.Audience)); err != nil {
			return err
		}
		if in.Audience != "" {
			if _, err := tx.Exec(ctx, `UPDATE recording_shares SET audience = $2, allowed_emails = $3, updated_at = now() WHERE id = $1`, row.ID, in.Audience, emails); err != nil {
				return err
			}
		}
		if in.TTLSeconds != nil {
			if _, err := tx.Exec(ctx, `UPDATE recording_shares SET expires_at = $2, updated_at = now() WHERE id = $1`, row.ID, s.shareExpiry(*in.TTLSeconds)); err != nil {
				return err
			}
		}
		if row, err = s.shareRowTx(ctx, tx, "id", row.ID); err != nil {
			return err
		}
		return shareAuditTx(ctx, tx, account, t, id, row.ID, "recording.share_changed", row.Audience)
	})
	return row.Share, err
}

// StopShare is DELETE /v1/recordings/{id}/share: the link stops at once, also for whoever is reading. Stopping what is
// not shared is done already.
func (s *Service) StopShare(ctx context.Context, account, id string) error {
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		t, err := authorizeTx(ctx, tx, account, id, true)
		if err != nil {
			return err
		}
		var share, audience string
		err = tx.QueryRow(ctx, `DELETE FROM recording_shares WHERE recording_id = $1 RETURNING id, audience`, id).Scan(&share, &audience)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return shareAuditTx(ctx, tx, account, t, id, share, "recording.share_stopped", audience)
	})
}

func shareAuditTx(ctx context.Context, tx *db.Tx, account string, t target, id, share, action, audience string) error {
	return auditTx(ctx, tx, account, t.team, action, "recording-share:"+uuid.NewString(), map[string]any{"recording_id": id, "machine_id": t.machine, "share_id": share, "audience": audience})
}

// OpenShare is POST /v1/recording-shares/{id}/open for visitor (an account, "" for nobody signed in): what the page
// shows, and with in.Source the copy in the team bucket. The browser ticket for the machine's copy is the caller's to
// issue. Opening a link meant for everybody is recorded without saying which account did.
func (s *Service) OpenShare(ctx context.Context, visitor, share string, in recording.ShareOpen) (out recording.SharedRecording, audience string, err error) {
	archive := in.Source == recording.SourceBucket
	if !recording.ValidShareID(share) {
		return out, "", ErrShareEnded
	}
	if in.Source != "" && !archive || in.Complete && !archive || archive == (in.BrowserPublicKeySHA256 != "") {
		return out, "", ErrInvalid
	}
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = recording.SharedRecording{}
		row, t, err := s.liveShareTx(ctx, tx, "id", share)
		if err != nil {
			return err
		}
		if err := visitorTx(ctx, tx, row, t.team, visitor); err != nil {
			return err
		}
		if row.Audience == recording.ShareTeam { // records who came in without the team's sign-in
			if err := teams.SSOGuardTx(ctx, tx, t.team, visitor); err != nil {
				return err
			}
		}
		audience = row.Audience
		out = recording.SharedRecording{RecordingID: row.recordingID, KeyGeneration: t.keyGeneration, KeySealed: row.keySealed, NameSealed: row.nameSealed,
			Kind: t.kind, StartedAt: t.started, Archived: t.archived > 0}
		if t.ended != nil {
			out.EndedAt = *t.ended
		}
		if archive {
			var replay recording.Replay
			if err := s.archiveReplayTx(ctx, tx, t, row.recordingID, in.Complete, &replay); err != nil {
				return err
			}
			out.Segments, out.Final = replay.Segments, replay.Final
		}
		actor := visitor
		if audience == recording.SharePublic {
			actor = ""
		}
		return s.auditOpenTx(ctx, tx, actor, t, row, sourceName(archive))
	})
	return out, audience, err
}

// auditOpenTx records an opened share, once a minute for each visitor (an open link's visitors count as one).
func (s *Service) auditOpenTx(ctx context.Context, tx *db.Tx, actor string, t target, row shareRow, source string) error {
	kind := audit.ActorUser
	if actor == "" {
		kind = audit.ActorSystem
	}
	event := audit.Event{ActorUserID: actor, ActorType: kind, EventType: "recording.share_opened", ResourceType: "team", ResourceID: t.team,
		IdempotencyKey: "recording-share-opened:" + row.ID + ":" + actor + ":" + s.now().UTC().Truncate(time.Minute).Format(time.RFC3339),
		Metadata:       map[string]any{"recording_id": row.recordingID, "machine_id": t.machine, "share_id": row.ID, "audience": row.Audience, "source": source}}
	if isPersonalScope(t.team) {
		event.ResourceType, event.ResourceID = "personal_recording", strings.TrimPrefix(t.team, personalPrefix)
	}
	return audit.NewWriter(nil).WriteTx(ctx, tx, event)
}

// ResolveShare re-checks a visitor's channel at its admission and while it is open (browserterminal.RecordingReplays):
// the recording it reads, and where that is.
func (s *Service) ResolveShare(ctx context.Context, visitor, share string) (id, team, machine, owner string, err error) {
	var row shareRow
	var t target
	err = s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		if row, t, err = s.liveShareTx(ctx, tx, "id", share); err != nil {
			return err
		}
		return visitorTx(ctx, tx, row, t.team, visitor)
	})
	return row.recordingID, recording.WorkspaceOf(t.team), t.machine, t.owner, err
}

// shareStatusTx marks the listed recordings that are shared now, as liveShareTx decides it.
func (s *Service) shareStatusTx(ctx context.Context, tx *db.Tx, team string, list []recording.Recording) error {
	at := map[string]int{}
	ids := []string{}
	for i, r := range list {
		if r.Shareable {
			at[r.ID] = i
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	shared, err := textColumn(ctx, tx, `SELECT recording_id FROM recording_shares WHERE recording_id = ANY($1)`, ids)
	if err != nil || len(shared) == 0 {
		return err
	}
	for _, id := range shared {
		row, _, err := s.liveShareTx(ctx, tx, "recording_id", id)
		if errors.Is(err, ErrShareEnded) {
			continue
		}
		if err != nil {
			return err
		}
		list[at[id]].Share = &row.ShareStatus
	}
	return nil
}
