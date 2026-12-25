package teaminbox

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/policy"
	"github.com/pinksaucepasta/paperboat/shared/recording"
)

// Holding files for an offline computer without storage. The send is an ordinary stored one (stored.go): the same
// request, approval, sealed keys and recipient-side opening. Only the place of the sealed parts differs: a machine (the
// holder) keeps them, and once the computer is back it hands them over with the pb sign-in it has. The holder can open
// none of it, and the send stays its sender's.

// holderGone: the machine that keeps request r's files was removed, and the files with it.
const holderGone = `(r.held_machine_id IS NOT NULL AND NOT EXISTS(SELECT 1 FROM paperboat.user_machines h WHERE h.id=r.held_machine_id AND h.deleted_at IS NULL AND h.revoked_at IS NULL))`

// signedInTo is whether machine h has a pb sign-in whose person may send files to machine destination, an SQL expression. A sign-in of
// an API token or a recipe is limited to other work.
func signedInTo(destination string) string {
	return `EXISTS(SELECT 1 FROM ` + holderSignIn + ` AND paperboat.machine_capability_allowed(c.user_id,` + destination + `,'files'))`
}

const holderSignIn = `paperboat.machine_sign_ins i JOIN paperboat.cli_client_sessions c ON c.id=i.session_id
 WHERE i.machine_id=h.id AND c.state='active' AND c.revoked_at IS NULL AND c.recipe_id IS NULL AND c.api_token_id IS NULL
 AND (h.owner_team_id IS NULL AND c.user_id=h.user_id
  OR EXISTS(SELECT 1 FROM paperboat.team_members tm WHERE tm.team_id=h.owner_team_id AND tm.account_id=c.user_id AND tm.active))`

// holderKind is whose machine h is for a send by sender in team, an SQL expression in the policy's words (hold_files): own,
// team, or any for another member's that is shared with the team. Any other machine is ”, which no policy lets hold.
func holderKind(sender, team string) string {
	return `CASE WHEN h.user_id=` + sender + ` AND h.owner_team_id IS NULL THEN '` + policy.HoldFilesOwn + `' WHEN h.owner_team_id=` + team + ` THEN '` + policy.HoldFilesTeam + `'
 WHEN h.owner_team_id IS NULL AND EXISTS(SELECT 1 FROM paperboat.team_resource_bindings hb WHERE hb.team_id=` + team + ` AND hb.resource_kind='machine' AND hb.resource_id=h.id AND hb.active) THEN '` + policy.HoldFilesAny + `' ELSE '' END`
}

// heldColumns are the machine that keeps request r's files, its name, and why they have not arrived yet: they are still
// on their way to it (uploading), nobody accepted them (approval), it is offline (holder_offline), nobody who may send
// files to the computer is signed in to pb on it (holder_signed_out), or the computer is offline (destination_offline) or its
// Paperboat is starting (destination_starting).
var heldColumns = `coalesce(r.held_machine_id,''),coalesce((SELECT h.alias FROM paperboat.user_machines h WHERE h.id=r.held_machine_id),''),
 CASE WHEN r.held_machine_id IS NULL OR r.status NOT IN('pending','approved','consumed') OR r.expires_at<=now() THEN ''
 WHEN NOT r.stored_uploaded THEN 'uploading' WHEN r.status='pending' THEN 'approval'
 WHEN NOT EXISTS(SELECT 1 FROM paperboat.user_machines h WHERE h.id=r.held_machine_id AND h.online) THEN 'holder_offline'
 WHEN NOT EXISTS(SELECT 1 FROM paperboat.user_machines h WHERE h.id=r.held_machine_id AND ` + signedInTo("r.stored_machine_id") + `) THEN 'holder_signed_out'
 WHEN NOT EXISTS(SELECT 1 FROM paperboat.user_machines d WHERE d.id=r.stored_machine_id AND d.online) THEN 'destination_offline'
 WHEN NOT EXISTS(SELECT 1 FROM paperboat.user_machines d WHERE d.id=r.stored_machine_id AND ` + receiving("d") + `) THEN 'destination_starting'
 ELSE 'delivering' END`

// Holder is a machine that can keep a send for an offline computer. Kind is whose it is, in the policy's words
// (hold_files): own, team or any (another member's).
type Holder struct {
	MachineID string `json:"machine_id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
}

// HolderList are the machines a sender can choose from. Stored says that storage keeps the files, so no machine needs to;
// NotAllowed that a machine could, but the policy (hold_files) does not let it.
type HolderList struct {
	Holders    []Holder `json:"holders"`
	Stored     bool     `json:"stored"`
	NotAllowed bool     `json:"not_allowed"`
}

// holdersTx are the machines that can keep what sender sends to destination, a machine of team ("" is personal): online,
// receiving files from the sender, signed in to pb by somebody who may send files to destination, and allowed by the
// policy, the sender's own first. only names one machine to ask about, "" asks for all.
func holdersTx(ctx context.Context, tx *db.Tx, sender, destination, team, only string) (found []Holder, refused bool, err error) {
	mayHold, err := teams.HoldFilesTx(ctx, tx, team)
	if err != nil {
		return nil, false, err
	}
	rows, err := tx.Query(ctx, `SELECT h.id,h.alias,`+holderKind("$1", "$3")+`
 FROM user_machines h WHERE h.id IN (SELECT id FROM user_machines WHERE user_id=$1
  UNION SELECT b.resource_id FROM team_resource_bindings b WHERE b.team_id=$3 AND b.resource_kind='machine' AND b.active)
 AND ($4='' OR h.id=$4) AND h.id<>$2 AND h.deleted_at IS NULL AND h.revoked_at IS NULL AND `+receiving("h")+`
 AND machine_capability_allowed($1,h.id,'files') AND `+signedInTo("$2")+` ORDER BY h.user_id=$1 AND h.owner_team_id IS NULL DESC,h.owner_team_id=$3 DESC NULLS LAST,2,1 LIMIT 200`, sender, destination, team, only)
	if err != nil {
		return nil, false, err
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Holder])
	found = []Holder{}
	for _, h := range all {
		if mayHold(h.Kind) {
			found = append(found, h)
		} else if h.Kind != "" {
			refused = true
		}
	}
	return found, refused && len(found) == 0, err
}

// Holders are the machines the sender can choose to keep files for an offline computer. It authorizes like Create.
func (s *Service) Holders(ctx context.Context, sender, source, destination string) (HolderList, error) {
	for _, value := range []string{sender, source, destination} {
		if !safeID.MatchString(value) {
			return HolderList{}, ErrInvalid
		}
	}
	var out HolderList
	err := s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = HolderList{Holders: []Holder{}} // a replay starts over (InReadOnlySnapshot)
		r, err := s.routeTx(ctx, tx, sender, source, destination, "")
		if err != nil || !r.configured || r.receiving() || auth.ScopedToken(ctx).Valid {
			return err // delivered now, or refused whoever holds it
		}
		out.Stored = r.holder == "" && r.storedPrefix != nil
		if recipient := cmp.Or(r.recipient, sender); !out.Stored || recipient == sender {
			if err := hasKeyTx(ctx, tx, recipient, destination); err != nil {
				return err
			}
		}
		if out.Stored {
			return nil
		}
		team, err := machineTeamTx(ctx, tx, destination, r)
		if err != nil {
			return err
		}
		out.Holders, out.NotAllowed, err = holdersTx(ctx, tx, sender, destination, team, "")
		return err
	})
	return out, err
}

// machineTeamTx is the team whose policy speaks for a send along r, "" for a personal computer.
func machineTeamTx(ctx context.Context, tx *db.Tx, destination string, r route) (team string, err error) {
	if !r.own && r.recipient != "" && r.team != "" && r.team != recording.PersonalScope(r.recipient) {
		return r.team, nil
	}
	err = tx.QueryRow(ctx, `SELECT coalesce(owner_team_id,'') FROM user_machines WHERE id=$1`, destination).Scan(&team)
	return team, err
}

// holdTx turns a send to an offline computer that no storage keeps into one whose sealed parts wait on a machine: holder,
// or the machine it is sent from, whose own sign-in sends. A phone holds nothing, nor does a scoped API token.
func holdTx(ctx context.Context, tx *db.Tx, sender, source, destination, holder string, out *route) error {
	if out.storedPrefix != nil || !out.configured || out.receiving() || source == destination || auth.ScopedToken(ctx).Valid {
		return nil
	}
	if phone, err := fromPhoneTx(ctx, tx, source); err != nil || phone {
		return err
	}
	team, err := machineTeamTx(ctx, tx, destination, *out)
	if err != nil {
		return err
	}
	if holder == "" || holder == source {
		holder = source
		var kind string
		err := tx.QueryRow(ctx, `SELECT `+holderKind("$1", "$3")+`
 FROM user_machines h WHERE h.id=$2 AND `+receiving("h")+` AND machine_capability_allowed($1,h.id,'files')`, sender, source, team).Scan(&kind)
		if noRows(err) {
			return nil // it does not take files itself, so it keeps none
		}
		if err != nil {
			return err
		}
		mayHold, err := teams.HoldFilesTx(ctx, tx, team)
		if err != nil {
			return err
		}
		if out.holdRefused = !mayHold(kind); out.holdRefused {
			return nil
		}
	} else {
		found, refused, err := holdersTx(ctx, tx, sender, destination, team, holder)
		if err != nil {
			return err
		}
		if out.holdRefused = refused; refused {
			return nil
		}
		if len(found) == 0 {
			return ErrHolder
		}
	}
	if out.own {
		out.own, out.recipient = false, sender
		if team == "" {
			team = recording.PersonalScope(sender)
		}
		out.team = team
	}
	out.holder, out.storedPrefix = holder, new(string)
	return nil
}

// receiving is whether machine alias takes files right now.
func receiving(alias string) string {
	return alias + `.online AND ` + alias + `.state='online' AND ` + alias + `.configured_capabilities @> ARRAY['file_receive'] AND ` + alias + `.observed_capabilities @> ARRAY['file_receive']`
}

// HeldSend is one leg of a held send's sealed parts: the machine they go to and their size.
type HeldSend struct {
	MachineID, SourceMachineID string
	Bytes                      int64
}

// UploadHeld is the leg from the sender to the machine that keeps the files, while they may still be put there.
func (s *Service) UploadHeld(ctx context.Context, sender, id string) (HeldSend, error) {
	var out HeldSend
	err := s.inStoredTeamTx(ctx, id, func(ctx context.Context, tx *db.Tx) error {
		r, err := readTx(ctx, tx, id, sender)
		if err != nil {
			return err
		}
		if r.SenderAccount != sender || r.HeldMachineID == "" {
			return ErrNotFound
		}
		if err := uploaderTx(ctx, tx, r); err != nil {
			return err
		}
		if r.StoredUploaded || !r.ExpiresAt.After(s.now()) || r.Status != "pending" && r.Status != "approved" {
			return ErrConflict
		}
		m, _, err := readStoredTx(ctx, tx, id) // the parts are named before they are sent
		if err != nil {
			return err
		}
		out = HeldSend{MachineID: r.HeldMachineID, SourceMachineID: r.SourceMachineID}
		for _, part := range m.Parts {
			out.Bytes += part.Bytes
		}
		return nil
	})
	return out, err
}

// PushHeld is the leg from holder to the computer the files are for, while the send is approved, still allowed and the
// computer takes files. Only session, the pb sign-in holder has, hands them over.
func (s *Service) PushHeld(ctx context.Context, holder, session, id string) (HeldSend, error) {
	states, err := s.HeldRequests(ctx, holder, []string{id})
	if err != nil {
		return HeldSend{}, err
	}
	if states[id] == HeldWaits {
		return HeldSend{}, ErrPending
	}
	if states[id] != HeldReady {
		return HeldSend{}, ErrNotFound
	}
	out := HeldSend{SourceMachineID: holder}
	var raw []byte
	err = s.db.SQL().QueryRowContext(ctx, `SELECT stored_machine_id,stored_metadata FROM paperboat.team_inbox_requests WHERE request_id=$1 AND held_machine_id=$2 AND stored_machine_id IS NOT NULL AND stored_metadata IS NOT NULL
 AND EXISTS(SELECT 1 FROM paperboat.user_machines h WHERE h.id=$2 AND EXISTS(SELECT 1 FROM `+holderSignIn+` AND c.id=$3))`, id, holder, session).Scan(&out.MachineID, &raw)
	if noRows(err) {
		return HeldSend{}, ErrNotFound
	}
	if err != nil {
		return HeldSend{}, err
	}
	var parts struct {
		Parts []struct {
			Bytes int64 `json:"bytes"`
		} `json:"parts"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return HeldSend{}, err
	}
	for _, part := range parts.Parts {
		out.Bytes += part.Bytes
	}
	return out, nil
}

// What a machine does with the sealed parts it has of a request.
const (
	HeldWaits = "waits" // keep them
	HeldReady = "ready" // hand them to the computer they are for, which takes files now
	HeldEnded = "ended" // delete them: delivered, declined, canceled, expired, or a right for the send was lost
)

// HeldRequests answers machine about the requests whose sealed parts it has, as their holder or, handed over and not yet
// opened, as the computer they are for. An id that is no request of machine's is left out.
func (s *Service) HeldRequests(ctx context.Context, machine string, ids []string) (map[string]string, error) {
	states := map[string]string{}
	if len(ids) == 0 {
		return states, nil
	}
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		clear(states) // a replay starts over
		rows, err := tx.Query(ctx, `SELECT r.request_id,
 r.status IN('pending','approved','consumed') AND r.expires_at>$3 AND (`+storedKept+`) IS TRUE,
 coalesce(r.held_machine_id=$1 AND r.status IN('approved','consumed') AND r.stored_uploaded AND `+storedAuthorized+` AND `+receiving("d")+`,false),
 CASE WHEN r.team_id LIKE 'personal:%' THEN '' ELSE r.team_id END,
 `+holderKind("r.sender_account", "r.team_id")+`
 FROM team_inbox_requests r JOIN user_machines h ON h.id=r.held_machine_id LEFT JOIN user_machines d ON d.id=r.stored_machine_id
 WHERE r.request_id=ANY($2) AND $1 IN(r.held_machine_id,r.stored_machine_id)`, machine, ids, s.now())
		if err != nil {
			return err
		}
		type row struct {
			ID          string
			Live, Ready bool
			Team, Kind  string
		}
		found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
		if err != nil {
			return err
		}
		rules := map[string]func(kind string) bool{}
		for _, r := range found {
			if r.Live {
				if rules[r.Team] == nil {
					if rules[r.Team], err = teams.HoldFilesTx(ctx, tx, r.Team); err != nil {
						return err
					}
				}
				if r.Live = rules[r.Team](r.Kind); !r.Live {
					if _, err := tx.Exec(ctx, `UPDATE team_inbox_requests SET status='revoked',decision_generation=decision_generation+1,updated_at=$2 WHERE request_id=$1 AND status IN('pending','approved','consumed')`, r.ID, s.now()); err != nil {
						return err
					}
				}
			}
			switch {
			case !r.Live:
				states[r.ID] = HeldEnded
			case r.Ready:
				states[r.ID] = HeldReady
			default:
				states[r.ID] = HeldWaits
			}
		}
		return nil
	})
	return states, err
}

// ReportSignIn records the pb sign-in machine has now, "" for none.
func (s *Service) ReportSignIn(ctx context.Context, machine, session string) error {
	if _, err := s.db.SQL().ExecContext(ctx, `DELETE FROM paperboat.machine_sign_ins WHERE machine_id=$1 AND session_id<>$2`, machine, session); err != nil || session == "" {
		return err
	}
	_, err := s.db.SQL().ExecContext(ctx, `INSERT INTO paperboat.machine_sign_ins(machine_id,session_id) SELECT $1,c.id FROM paperboat.cli_client_sessions c WHERE c.id=$2 ON CONFLICT(machine_id) DO UPDATE SET session_id=excluded.session_id`, machine, session)
	return err
}
