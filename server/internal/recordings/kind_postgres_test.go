package recordings

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/recording"
)

// An exec recording is indexed with its kind, sealed command, OS user and exit code; a report without a kind is a
// terminal; the list returns and filters by kind and carries the key copy and chain that open the sealed commands;
// replay returns the same fields. The database refuses exec fields on a terminal row and an unknown kind.
func TestPostgresRecordingKinds(t *testing.T) {
	f := newFixture(t)
	f.paid()
	if err := f.policy(`{"rules": [{"src": ["user:` + f.member + `@example.test"], "dst": ["machine:prod"], "allow": ["recording_view"]}]}`); err != nil {
		t.Fatal(err)
	}
	k1, s1 := newKey(t, f.team, 1, nil)
	if _, err := f.s.CreateKey(f.ctx, f.owner, f.team, recording.KeyCreate{Key: k1, Grants: []recording.Grant{f.grant(f.member)}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	f.s.now = func() time.Time { return now } // one minute: a reload of the list is deduplicated
	apply := func(event string, r recording.Report) {
		t.Helper()
		if err := r.Validate(event, now); err != nil {
			t.Fatal(err)
		}
		if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error { return ApplyReportTx(ctx, tx, f.prod, event, r) }); err != nil {
			t.Fatal(err)
		}
	}
	const (
		terminalID = "rec_00000000-0000-4000-8000-000000000001"
		namedID    = "rec_00000000-0000-4000-8000-000000000002"
		execID     = "rec_00000000-0000-4000-8000-000000000003"
		laterID    = "rec_00000000-0000-4000-8000-000000000004"
	)
	command := []byte("sealed command line")
	apply(recording.KindStarted, recording.Report{RecordingID: terminalID, TeamID: f.team, SessionID: "sess_1", Trigger: recording.TriggerRule, KeyGeneration: 1, StartedAt: now.Add(-3 * time.Second)})
	name, title, dataKey := []byte("sealed name"), []byte("sealed title"), bytes.Repeat([]byte{7}, recording.KeySealedBytes)
	apply(recording.KindStarted, recording.Report{RecordingID: namedID, TeamID: f.team, SessionID: "sess_2", Kind: recording.KindTerminal, NameSealed: name, CommandSealed: []byte("first title"), KeySealed: dataKey, Trigger: recording.TriggerRule, KeyGeneration: 1, StartedAt: now.Add(-2 * time.Second)})
	execStarted := recording.Report{RecordingID: execID, TeamID: f.team, SessionID: "op_12345678", Kind: recording.KindExec, CommandSealed: command, RunAs: "deploy",
		Trigger: recording.TriggerManual, ActorAccountID: f.member, KeyGeneration: 1, StartedAt: now.Add(-time.Second)}
	apply(recording.KindStarted, execStarted)
	apply(recording.KindStarted, execStarted) // a retried upload changes nothing
	apply(recording.KindStopped, recording.Report{RecordingID: execID, ExitCode: new(int32(3)), Reason: recording.ReasonSessionEnded, Bytes: 10, Segments: 1, EndedAt: now})
	apply(recording.KindStopped, recording.Report{RecordingID: terminalID, ExitCode: new(int32(0)), Reason: recording.ReasonSessionEnded, EndedAt: now}) // not kept

	apply(recording.KindStopped, recording.Report{RecordingID: namedID, CommandSealed: title, Reason: recording.ReasonSessionEnded, EndedAt: now})

	list, err := f.s.List(f.ctx, f.member, f.team, Filter{})
	if err != nil || list.Total != 3 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	byID := map[string]recording.Recording{}
	for _, r := range list.Recordings {
		byID[r.ID] = r
	}
	if r := byID[terminalID]; r.NameSealed != nil || r.CommandSealed != nil {
		t.Fatalf("a terminal without a name or title = %+v", r)
	}
	if r := byID[namedID]; !bytes.Equal(r.NameSealed, name) || !bytes.Equal(r.CommandSealed, title) {
		t.Fatalf("a named terminal = %+v", r)
	}
	for _, id := range []string{terminalID, namedID} {
		if r := byID[id]; r.Kind != recording.KindTerminal || r.RunAs != nil || r.ExitCode != nil || r.KeyGeneration != 1 {
			t.Fatalf("terminal %s = %+v", id, r)
		}
	}
	e := byID[execID]
	if e.Kind != recording.KindExec || !bytes.Equal(e.CommandSealed, command) || e.RunAs == nil || *e.RunAs != "deploy" || e.ExitCode == nil || *e.ExitCode != 3 ||
		e.SessionID != "op_12345678" || e.State != "ended" || e.KeyGeneration != 1 {
		t.Fatalf("exec = %+v", e)
	}
	// The member holds a copy of generation 1: no chain is needed.
	if list.TeamID != f.team || list.ViewerKey == nil || list.ViewerKey.Generation != 1 || !bytes.Equal(list.ViewerKey.Sealed, sealed(f.member)) || len(list.Chain) != 0 {
		t.Fatalf("list key = %+v chain %+v", list.ViewerKey, list.Chain)
	}
	// Handing out sealed commands is audited once per viewer, workspace and minute.
	countListed := func(account string) (n int, metadataOK bool) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*), coalesce(bool_and(metadata->'count' = '1' AND metadata->'recording_ids' = $3::jsonb), false)
 FROM paperboat.audit_events WHERE event_type = 'recording.commands_listed' AND resource_id = $1 AND actor_user_id = $2`,
			f.team, account, `["`+execID+`"]`).Scan(&n, &metadataOK); err != nil {
			t.Fatal(err)
		}
		return n, metadataOK
	}
	if n, ok := countListed(f.member); n != 1 || !ok {
		t.Fatalf("listing commands wrote %d audit events (metadata ok %v), want 1", n, ok)
	}
	if _, err := f.s.List(f.ctx, f.member, f.team, Filter{}); err != nil {
		t.Fatal(err)
	}
	if n, _ := countListed(f.member); n != 1 {
		t.Fatalf("a reload within the minute wrote %d audit events, want 1", n)
	}
	if _, err := f.s.List(f.ctx, f.member, f.team, Filter{Kind: recording.KindTerminal}); err != nil {
		t.Fatal(err)
	}
	// An admin lists every recording but, without recording_view on the machine, gets no sealed command (nor a key).
	if l, err := f.s.List(f.ctx, f.admin, f.team, Filter{Kind: recording.KindExec}); err != nil || l.Total != 1 || l.Recordings[0].CommandSealed != nil ||
		l.Recordings[0].RunAs == nil || l.ViewerKey != nil {
		t.Fatalf("admin without recording_view = %+v, %v", l, err)
	}
	if n, _ := countListed(f.admin); n != 0 {
		t.Fatalf("a page without sealed commands wrote %d audit events", n)
	}
	for kind, want := range map[string][]string{recording.KindExec: {execID}, recording.KindTerminal: {namedID, terminalID}} {
		l, err := f.s.List(f.ctx, f.member, f.team, Filter{Kind: kind})
		if err != nil || l.Total != int64(len(want)) || len(l.Recordings) != len(want) {
			t.Fatalf("kind %s = %+v, %v", kind, l, err)
		}
		for i, r := range l.Recordings {
			if r.ID != want[i] || r.Kind != kind {
				t.Fatalf("kind %s listed %+v", kind, r)
			}
		}
		if l.ViewerKey == nil { // both kinds list something sealed
			t.Fatalf("kind %s lists no key", kind)
		}
	}
	if _, err := f.s.List(f.ctx, f.member, f.team, Filter{Kind: "ssh"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown kind filter = %v", err)
	}

	// The audit write fails (a new minute, so a new event): the page is served, without sealed commands or the key.
	refuse := "refuse_listed_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	for _, q := range []string{
		`CREATE FUNCTION paperboat.` + refuse + `() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'audit refused'; END $$`,
		`CREATE TRIGGER ` + refuse + ` BEFORE INSERT ON paperboat.audit_events FOR EACH ROW WHEN (NEW.event_type = 'recording.commands_listed' AND NEW.resource_id = '` + f.team + `') EXECUTE FUNCTION paperboat.` + refuse + `()`,
	} {
		if _, err := f.store.SQL().ExecContext(f.ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	dropRefusal := func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DROP TRIGGER IF EXISTS `+refuse+` ON paperboat.audit_events`)
		_, _ = f.store.SQL().ExecContext(context.Background(), `DROP FUNCTION IF EXISTS paperboat.`+refuse+`()`)
	}
	t.Cleanup(dropRefusal)
	clock := f.s.now
	f.s.now = func() time.Time { return clock().Add(time.Minute) }
	if l, err := f.s.List(f.ctx, f.member, f.team, Filter{Kind: recording.KindExec}); err != nil || l.Total != 1 || l.Recordings[0].CommandSealed != nil || l.ViewerKey != nil {
		t.Fatalf("list with a failing audit write = %+v, %v", l, err)
	}
	dropRefusal()
	f.s.now = clock

	// After a rotation the list carries the link that opens generation 1's sealed commands.
	k2, _ := newKey(t, f.team, 2, s1)
	if _, err := f.s.CreateKey(f.ctx, f.owner, f.team, recording.KeyCreate{Key: k2, SealedPrevious: sealed("gen1-sealed-to-gen2"), Grants: []recording.Grant{f.grant(f.member)}}); err != nil {
		t.Fatal(err)
	}
	apply(recording.KindStarted, recording.Report{RecordingID: laterID, TeamID: f.team, SessionID: "op_87654321", Kind: recording.KindExec, CommandSealed: command, Trigger: recording.TriggerRule, KeyGeneration: 2, StartedAt: now})
	list, err = f.s.List(f.ctx, f.member, f.team, Filter{Kind: recording.KindExec})
	if err != nil || list.Total != 2 || list.ViewerKey == nil || list.ViewerKey.Generation != 2 || len(list.Chain) != 1 || list.Chain[0].Generation != 2 ||
		!bytes.Equal(list.Chain[0].SealedPrevious, sealed("gen1-sealed-to-gen2")) {
		t.Fatalf("rotated list = %+v, %v", list, err)
	}
	if r := list.Recordings[0]; r.ID != laterID || r.RunAs != nil || r.ExitCode != nil || r.State != recording.StateRecording {
		t.Fatalf("running exec = %+v", r)
	}
	// Only the newer recording on the page: no chain.
	if l, err := f.s.List(f.ctx, f.member, f.team, Filter{Kind: recording.KindExec, Limit: 1}); err != nil || l.ViewerKey == nil || len(l.Chain) != 0 {
		t.Fatalf("page of generation 2 = %+v, %v", l, err)
	}

	// A deleted recording never archived lists no command (it cannot be replayed); an archived one keeps it.
	apply(recording.KindDeleted, recording.Report{RecordingID: laterID, Reason: recording.ReasonRetention})
	if l, err := f.s.List(f.ctx, f.member, f.team, Filter{Kind: recording.KindExec, Limit: 1, Deleted: true}); err != nil || l.Recordings[0].ID != laterID ||
		l.Recordings[0].State != recording.StateDeleted || l.Recordings[0].CommandSealed != nil {
		t.Fatalf("deleted exec = %+v, %v", l, err)
	}
	var stored bool
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT command_sealed IS NULL FROM paperboat.session_recordings WHERE id=$1`, laterID).Scan(&stored); err != nil || !stored {
		t.Fatalf("a deleted, unarchived recording kept its sealed command: %v", err)
	}
	out, err := f.s.Replay(f.ctx, f.member, execID, f.native())
	if err != nil {
		t.Fatal(err)
	}
	if out.Kind != recording.KindExec || !bytes.Equal(out.CommandSealed, command) || out.RunAs == nil || *out.RunAs != "deploy" || out.ExitCode == nil || *out.ExitCode != 3 {
		t.Fatalf("exec replay = %+v", out)
	}
	if out, err = f.s.Replay(f.ctx, f.member, terminalID, f.native()); err != nil || out.Kind != recording.KindTerminal || out.CommandSealed != nil || out.RunAs != nil || out.ExitCode != nil {
		t.Fatalf("terminal replay = %+v, %v", out, err)
	}

	// Whoever may replay a recording may rename it; an admin without replay access and an unsealed name may not.
	renamed := []byte("sealed new name")
	if err := f.s.Rename(f.ctx, f.admin, namedID, recording.Name{NameSealed: renamed}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("rename without recording_view = %v", err)
	}
	if err := f.s.Rename(f.ctx, f.member, namedID, recording.Name{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty rename = %v", err)
	}
	if err := f.s.Rename(f.ctx, f.member, namedID, recording.Name{NameSealed: renamed}); err != nil {
		t.Fatal(err)
	}
	if out, err = f.s.Replay(f.ctx, f.member, namedID, f.native()); err != nil || !bytes.Equal(out.NameSealed, renamed) || !bytes.Equal(out.CommandSealed, title) {
		t.Fatalf("renamed replay = %+v, %v", out, err)
	}

	// The checks hold without the server's validation.
	for name, q := range map[string]string{
		"unknown kind":    `INSERT INTO paperboat.session_recordings(id,team_id,machine_id,machine_name,session_id,trigger,key_generation,started_at,kind) VALUES('rec_00000000-0000-4000-8000-0000000000f1',$1,'m','m','s','rule',1,now(),'ssh')`,
		"terminal run_as": `INSERT INTO paperboat.session_recordings(id,team_id,machine_id,machine_name,session_id,trigger,key_generation,started_at,run_as) VALUES('rec_00000000-0000-4000-8000-0000000000f3',$1,'m','m','s','rule',1,now(),'root')`,
		"terminal exit":   `INSERT INTO paperboat.session_recordings(id,team_id,machine_id,machine_name,session_id,trigger,key_generation,started_at,exit_code) VALUES('rec_00000000-0000-4000-8000-0000000000f4',$1,'m','m','s','rule',1,now(),0)`,
		"long command":    `INSERT INTO paperboat.session_recordings(id,team_id,machine_id,machine_name,session_id,trigger,key_generation,started_at,kind,command_sealed) VALUES('rec_00000000-0000-4000-8000-0000000000f5',$1,'m','m','s','rule',1,now(),'exec',decode(repeat('00',2161),'hex'))`,
		"long run_as":     `INSERT INTO paperboat.session_recordings(id,team_id,machine_id,machine_name,session_id,trigger,key_generation,started_at,kind,run_as) VALUES('rec_00000000-0000-4000-8000-0000000000f6',$1,'m','m','s','rule',1,now(),'exec',repeat('u',129))`,
	} {
		if _, err := f.store.SQL().ExecContext(f.ctx, q, f.team); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
