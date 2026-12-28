package teaminbox

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

var storedRange = wire.Range{First: 0, Count: 1}

// machine adds a computer that receives files and has a registered key.
func (f *storedFixture) machine(id, account string, online bool) {
	f.t.Helper()
	state := "offline"
	if online {
		state = "online"
	}
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities)
 VALUES($1,$2,$3,replace($1,'_','-'),'linux','amd64','/workspace',$4,'occupied',$5,ARRAY['file_receive'],ARRAY['file_receive'])`, id, account, "env_"+id, state, online)
	host, err := hybridkemtest.NewKey()
	if err != nil {
		f.t.Fatal(err)
	}
	f.exec(`INSERT INTO paperboat.environment_vault_hosts(machine_id,account_id,installation_generation,host_key_generation,host_public) VALUES($1,$2,1,1,$3)`, id, account, host.Public)
}

// signIn is pb login by account on machine, as the machine reports it.
func (f *storedFixture) signIn(machine, account string) string {
	f.t.Helper()
	session := "signin_" + machine
	f.exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at)
 VALUES($1,$2,'client','cli','desktop','linux',ARRAY['machines:connect'],'active',now(),now())`, session, account)
	if err := f.s.ReportSignIn(f.ctx, machine, session); err != nil {
		f.t.Fatal(err)
	}
	return session
}

func (f *storedFixture) online(machine string, on bool) {
	f.t.Helper()
	state := "offline"
	if on {
		state = "online"
	}
	f.exec(`UPDATE paperboat.user_machines SET state=$2,online=$3 WHERE id=$1`, machine, state, on)
}

// held sends one file that waits on holder ("" is the source) and is there completely.
func (f *storedFixture) held(holder string) Request {
	f.t.Helper()
	in := f.input()
	in.HolderMachineID = holder
	r, err := f.s.Create(f.ctx, in)
	if err != nil {
		f.t.Fatal(err)
	}
	f.keep(r, f.destination)
	return r
}

func (f *storedFixture) keep(r Request, destination string) {
	f.t.Helper()
	recipients, err := f.s.StoredRecipients(f.ctx, f.sender, r.RequestID)
	if err != nil || !slices.ContainsFunc(recipients, func(m wire.Recipient) bool { return m.MachineID == destination }) {
		f.t.Fatalf("the machines to seal for = %+v, %v", recipients, err)
	}
	metadata := f.metadata()
	key := metadata.SealedKeys[f.destination]
	metadata.SealedKeys = map[string][]byte{}
	for _, m := range recipients {
		metadata.SealedKeys[m.MachineID] = key
	}
	if err := f.s.PutStored(f.ctx, f.sender, r.RequestID, metadata); err != nil {
		f.t.Fatal(err)
	}
	leg, err := f.s.UploadHeld(f.ctx, f.sender, r.RequestID)
	if err != nil || leg.MachineID != r.HeldMachineID || leg.SourceMachineID != r.SourceMachineID || leg.Bytes != 33 {
		f.t.Fatalf("upload to the holder = %+v, %v", leg, err)
	}
	if err := f.s.StoredUploaded(f.ctx, f.sender, r.RequestID); err != nil {
		f.t.Fatal(err)
	}
}

// woken counts what machine heard about files it keeps or gets.
func (f *storedFixture) woken(machine string) (generation int64) {
	f.t.Helper()
	if err := f.db.SQL().QueryRowContext(f.ctx, `SELECT coalesce((SELECT generation FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='stored_files'),0)`, machine).Scan(&generation); err != nil {
		f.t.Fatal(err)
	}
	return generation
}

func (f *storedFixture) state(machine, id string) string {
	f.t.Helper()
	states, err := f.s.HeldRequests(f.ctx, machine, []string{id})
	if err != nil {
		f.t.Fatal(err)
	}
	return states[id]
}

func (f *storedFixture) waiting(id string) string {
	f.t.Helper()
	r, err := f.s.Get(f.ctx, f.sender, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return r.Waiting
}

func (f *storedFixture) holdFiles(value string) {
	f.t.Helper()
	f.exec(`UPDATE paperboat.workspace_policies SET source='{"hold_files":"'||$2||'","rules":[]}' WHERE team_id=$1`, f.team, value)
}

// Files for one's own offline computer wait on the machine they are sent from, 7 days, and go out once it is back.
func TestPostgresHeldForOneselfOnTheSendingMachine(t *testing.T) {
	f := newStoredFixture(t)
	f.b.missing = true
	mine := "own_" + f.destination
	f.machine(mine, f.sender, false)
	in := f.input()
	in.DestinationMachineID = mine
	mode, err := f.s.SendMode(f.ctx, f.sender, f.source, mine, "")
	if err != nil || mode.Own || !mode.Stored || mode.HostKeys[mine] == nil {
		t.Fatalf("send mode = %+v, %v", mode, err)
	}
	r, err := f.s.Create(f.ctx, in)
	if err != nil || r.Status != "approved" || !r.Stored || r.HeldMachineID != f.source || r.TeamID != recording.PersonalScope(f.sender) || !r.ExpiresAt.Equal(f.now.Add(7*24*time.Hour)) {
		t.Fatalf("create = %+v, %v", r, err)
	}
	if to, err := f.s.StoredRecipients(f.ctx, f.sender, r.RequestID); err != nil || !slices.ContainsFunc(to, func(m wire.Recipient) bool {
		return m.MachineID == mine && len(m.HostPublic) == hybridkem.PublicKeySize
	}) {
		t.Fatalf("the machines to seal for = %+v, %v", to, err)
	}
	if got := f.waiting(r.RequestID); got != "uploading" {
		t.Errorf("before the parts are there: %q", got)
	}
	f.keep(r, mine)
	if _, err := f.s.UploadHeld(f.ctx, f.sender, r.RequestID); !errors.Is(err, ErrConflict) {
		t.Errorf("a second upload = %v, want ErrConflict", err)
	}
	// The Transfers list is asked for alone: 60 newer requests that are over do not push this one off its first page.
	f.exec(`INSERT INTO paperboat.team_inbox_requests SELECT (jsonb_populate_record(NULL::paperboat.team_inbox_requests,to_jsonb(r)||jsonb_build_object(
		'request_id','over_'||n,'operation_id','over_'||n,'batch_id','over_'||n,'status','revoked','held_machine_id',NULL,'stored_prefix',NULL,'transfer_state',NULL,'created_at',r.created_at+n*interval '1 second'))).*
		FROM paperboat.team_inbox_requests r CROSS JOIN generate_series(1,60) n WHERE r.request_id=$1`, r.RequestID)
	if page, total, err := f.s.Inventory(f.ctx, f.sender, "", "transfer", "", 50, 0); err != nil || total != 1 || len(page.Requests) != 1 || page.Requests[0].RequestID != r.RequestID {
		t.Fatalf("transfers = %+v of %d, %v", page.Requests, total, err)
	}
	f.exec(`DELETE FROM paperboat.team_inbox_requests WHERE request_id LIKE 'over\_%'`)
	if got := f.waiting(r.RequestID); got != "holder_signed_out" {
		t.Errorf("nobody signed in on the holder: %q", got)
	}
	f.signIn(f.source, f.sender)
	if got := f.waiting(r.RequestID); got != "destination_offline" {
		t.Errorf("the computer is offline: %q", got)
	}
	if got := f.state(f.source, r.RequestID); got != HeldWaits {
		t.Errorf("the holder does %q, want waits", got)
	}
	if _, err := f.s.PushHeld(f.ctx, f.source, "signin_"+f.source, r.RequestID); !errors.Is(err, ErrPending) {
		t.Errorf("push to an offline computer = %v, want ErrPending", err)
	}
	woken := f.woken(f.source)
	f.online(mine, true)
	if f.woken(f.source) == woken {
		t.Error("the holder does not hear that the computer is back")
	}
	if got := f.waiting(r.RequestID); got != "delivering" {
		t.Errorf("both are on: %q", got)
	}
	if got := f.state(f.source, r.RequestID); got != HeldReady {
		t.Errorf("the holder does %q, want ready", got)
	}
	if leg, err := f.s.PushHeld(f.ctx, f.source, "signin_"+f.source, r.RequestID); err != nil || leg.MachineID != mine || leg.SourceMachineID != f.source || leg.Bytes != 33 {
		t.Errorf("push = %+v, %v", leg, err)
	}
	other := f.signIn(mine, f.sender) // the same person, signed in on another machine
	if _, err := f.s.PushHeld(f.ctx, f.source, other, r.RequestID); !errors.Is(err, ErrNotFound) {
		t.Errorf("a sign-in of another machine pushes: %v", err)
	}
	if _, err := f.s.PushHeld(f.ctx, f.alternate, "signin_"+f.source, r.RequestID); !errors.Is(err, ErrNotFound) {
		t.Errorf("a machine that keeps nothing pushes: %v", err)
	}
	f.received(r, mine)
	if got := f.state(f.source, r.RequestID); got != HeldEnded {
		t.Errorf("after it arrived the holder does %q, want ended", got)
	}
	if got := f.state(f.alternate, r.RequestID); got != "" {
		t.Errorf("another machine hears %q", got)
	}
}

// A computer that is online but does not take files yet (its Paperboat is starting) gets them like one that was offline.
func TestPostgresHeldUntilTheComputerTakesFiles(t *testing.T) {
	f := newStoredFixture(t)
	f.b.missing = true
	mine := "own_" + f.destination
	f.machine(mine, f.sender, true)
	f.exec(`UPDATE paperboat.user_machines SET observed_capabilities='{}' WHERE id=$1`, mine)
	f.signIn(f.source, f.sender)
	in := f.input()
	in.DestinationMachineID = mine

	var key []byte
	if err := f.db.SQL().QueryRowContext(f.ctx, `DELETE FROM paperboat.environment_vault_hosts WHERE machine_id=$1 RETURNING host_public`, mine).Scan(&key); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Holders(f.ctx, f.sender, f.source, mine); !errors.Is(err, ErrNoKey) {
		t.Errorf("who can keep files nobody could open = %v, want ErrNoKey", err)
	}
	if _, err := f.s.Create(f.ctx, in); !errors.Is(err, ErrNoKey) {
		t.Errorf("a send nobody could open = %v, want ErrNoKey", err)
	}
	f.exec(`INSERT INTO paperboat.environment_vault_hosts(machine_id,account_id,installation_generation,host_key_generation,host_public) VALUES($1,$2,1,1,$3)`, mine, f.sender, key)

	list, err := f.s.Holders(f.ctx, f.sender, f.source, mine)
	if err != nil || !slices.ContainsFunc(list.Holders, func(h Holder) bool { return h.MachineID == f.source }) {
		t.Fatalf("holders = %+v, %v", list, err)
	}
	r, err := f.s.Create(f.ctx, in)
	if err != nil || r.Status != "approved" || r.HeldMachineID != f.source {
		t.Fatalf("create = %+v, %v", r, err)
	}
	f.keep(r, mine)
	if waiting, state := f.waiting(r.RequestID), f.state(f.source, r.RequestID); waiting != "destination_starting" || state != HeldWaits {
		t.Errorf("before it takes files: %q, the holder does %q", waiting, state)
	}
	woken := f.woken(f.source)
	f.exec(`UPDATE paperboat.user_machines SET observed_capabilities=ARRAY['file_receive'] WHERE id=$1`, mine)
	if f.woken(f.source) == woken {
		t.Error("the holder does not hear that the computer takes files")
	}
	if leg, err := f.s.PushHeld(f.ctx, f.source, "signin_"+f.source, r.RequestID); err != nil || leg.MachineID != mine {
		t.Fatalf("push = %+v, %v", leg, err)
	}
	f.received(r, mine)
}

// received is the computer opening what was handed over.
func (f *storedFixture) received(r Request, machine string) {
	f.t.Helper()
	page, err := f.s.StoredDeliverable(f.ctx, machine)
	if err != nil || len(page.Transfers) != 1 || !page.Transfers[0].Held || page.Transfers[0].SenderAccount != f.sender || page.Transfers[0].RequestID != r.RequestID {
		f.t.Fatalf("deliverable = %+v, %v", page, err)
	}
	urls, err := f.s.StoredDownloadURLs(f.ctx, machine, r.RequestID, storedRange)
	if err != nil || len(urls.URLs) != 0 {
		f.t.Fatalf("download = %+v, %v: the parts are on the computer already", urls, err)
	}
	if err := f.s.StoredReceived(f.ctx, machine, r.RequestID, r.ManifestDigest); err != nil {
		f.t.Fatal(err)
	}
	if page, err := f.s.StoredDeliverable(f.ctx, machine); err != nil || len(page.Transfers) != 0 {
		f.t.Errorf("it is offered again: %+v, %v", page, err)
	}
	if len(f.b.puts)+len(f.b.gets)+len(f.b.deleted) != 0 {
		f.t.Error("a held send touched storage")
	}
}

// A machine that another member added with pb login and moved into the team keeps the sign-in, and so keeps files a
// teammate sends to a third machine. Request, approval and activity log name the sender, never that member.
func TestPostgresTeamMachineHoldsAnotherMembersSend(t *testing.T) {
	f := newStoredFixture(t)
	f.b.missing = true
	adder, box := "adder_"+f.sender, "box_"+f.sender
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, adder)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, f.team, adder)
	f.machine(box, adder, true)
	session, boxName := f.signIn(box, adder), strings.ReplaceAll(box, "_", "-")
	authority := teams.NewService(f.db)
	current, err := authority.Get(f.ctx, adder, f.team)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authority.Machine(f.ctx, adder, f.team, teams.MachineRequest{OperationID: "move_" + box, ExpectedGeneration: current.Generation, MachineID: box, Action: "transfer_to_team", Confirmation: box}); err != nil {
		t.Fatal(err)
	}
	teamstest.SetMachineAccess(t, f.db, f.team, box, "", "files")

	list, err := f.s.Holders(f.ctx, f.sender, f.source, f.destination)
	if err != nil || slices.ContainsFunc(list.Holders, func(h Holder) bool { return h.MachineID == box }) {
		t.Fatalf("holders = %+v, %v: its person may not send files to the computer", list, err)
	}
	in := f.input()
	in.HolderMachineID = box
	if _, err := f.s.Create(f.ctx, in); !errors.Is(err, ErrHolder) {
		t.Fatalf("a holder that could not hand the files over = %v, want ErrHolder", err)
	}
	teamstest.SetMachineAccess(t, f.db, f.team, f.destination, adder, "files")
	list, err = f.s.Holders(f.ctx, f.sender, f.source, f.destination)
	if err != nil || list.Stored || !slices.Contains(list.Holders, Holder{MachineID: box, Name: boxName, Kind: "team"}) {
		t.Fatalf("holders = %+v, %v", list, err)
	}

	r := f.held(box)
	if r.Status != "pending" || r.SenderAccount != f.sender || r.RecipientAccount != f.recipient || r.SourceMachineID != f.source || r.HeldMachineID != box || r.HeldMachineName != boxName {
		t.Fatalf("request = %+v", r)
	}
	if got := f.waiting(r.RequestID); got != "approval" {
		t.Errorf("nobody accepted yet: %q", got)
	}
	if _, err := f.s.Decide(f.ctx, adder, r.RequestID, "approved", r.DecisionGeneration, ""); err == nil {
		t.Error("the holder's person answered for the recipient")
	}
	if _, err := f.s.Decide(f.ctx, f.recipient, r.RequestID, "approved", r.DecisionGeneration, f.alternate); err != nil {
		t.Fatal(err)
	}
	// Accepted on another computer, they still go to the one they were sent to.
	f.online(f.destination, true)
	if got := f.state(box, r.RequestID); got != HeldReady {
		t.Errorf("the team's machine does %q, want ready", got)
	}
	if leg, err := f.s.PushHeld(f.ctx, box, session, r.RequestID); err != nil || leg.MachineID != f.destination {
		t.Fatalf("push = %+v, %v", leg, err)
	}
	// Signed out, the machine says why it stopped.
	f.exec(`UPDATE paperboat.cli_client_sessions SET state='revoked',revoked_at=now() WHERE id=$1`, session)
	if got := f.waiting(r.RequestID); got != "holder_signed_out" {
		t.Errorf("signed out on the holder: %q", got)
	}
	f.received(r, f.destination)

	rows, err := f.db.SQL().QueryContext(f.ctx, `SELECT event_type,actor_user_id FROM paperboat.audit_events WHERE resource_type='team' AND resource_id=$1 AND event_type LIKE 'file.%' AND metadata->>'request_id'=$2 ORDER BY cursor_sequence`, f.team, r.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var log []string
	for rows.Next() {
		var event, actor string
		if err := rows.Scan(&event, &actor); err != nil {
			t.Fatal(err)
		}
		log = append(log, event+" "+actor)
	}
	if want := []string{"file.requested " + f.sender, "file.answered " + f.recipient, "file.completed " + f.recipient}; !slices.Equal(log, want) {
		t.Errorf("activity log = %q, want %q", log, want)
	}
}

// Every value of hold_files, at the send and while the files wait.
func TestPostgresHoldFilesPolicy(t *testing.T) {
	f := newStoredFixture(t)
	f.b.missing = true
	teamBox, theirs := "teambox_"+f.sender, "theirs_"+f.sender
	for _, id := range []string{teamBox, theirs} {
		f.machine(id, f.recipient, true)
		f.signIn(id, f.recipient)
		f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,generation,active) VALUES($1,'machine',$2,$3,1,true)`, f.team, id, f.recipient)
		teamstest.SetMachineAccess(t, f.db, f.team, id, "", "files")
	}
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, teamBox, f.team)
	f.signIn(f.source, f.sender)
	holders := func() []string {
		t.Helper()
		list, err := f.s.Holders(f.ctx, f.sender, f.source, f.destination)
		if err != nil {
			t.Fatal(err)
		}
		if list.NotAllowed != (len(list.Holders) == 0) {
			t.Errorf("not_allowed = %v with %d holders", list.NotAllowed, len(list.Holders))
		}
		ids := []string{}
		for _, h := range list.Holders {
			ids = append(ids, h.MachineID)
		}
		slices.Sort(ids)
		return ids
	}
	for _, c := range []struct {
		value string
		want  []string
	}{{"", []string{f.source, teamBox}}, {"off", nil}, {"own", []string{f.source}}, {"team", []string{f.source, teamBox}}, {"any", []string{f.source, teamBox, theirs}}} {
		if c.value != "" {
			f.holdFiles(c.value)
		}
		slices.Sort(c.want)
		if got := holders(); !slices.Equal(got, c.want) {
			t.Errorf("hold_files %q offers %v, want %v", c.value, got, c.want)
		}
		for _, id := range []string{f.source, teamBox, theirs} {
			in := f.input()
			in.HolderMachineID = id
			var want error
			if !slices.Contains(c.want, id) {
				want = ErrHoldRefused
			}
			if r, err := f.s.Create(f.ctx, in); !errors.Is(err, want) || want == nil && r.HeldMachineID != id {
				t.Errorf("hold_files %q, on %s: %q, %v, want %v", c.value, id, r.HeldMachineID, err, want)
			}
		}
	}
	r := f.held(theirs)
	if got := f.state(theirs, r.RequestID); got != HeldWaits {
		t.Errorf("allowed, it does %q, want waits", got)
	}
	// A machine that no longer is the team's holds nothing for it, whatever the policy.
	f.exec(`UPDATE paperboat.team_resource_bindings SET active=false WHERE team_id=$1 AND resource_id=$2`, f.team, theirs)
	if got := f.state(theirs, r.RequestID); got != HeldEnded {
		t.Errorf("taken out of the team, it does %q, want ended", got)
	}
	f.exec(`UPDATE paperboat.team_resource_bindings SET active=true WHERE team_id=$1 AND resource_id=$2`, f.team, theirs)
	r = f.held(theirs)
	f.holdFiles("team")
	if got := f.state(theirs, r.RequestID); got != HeldEnded {
		t.Errorf("no longer allowed, it does %q, want ended", got)
	}
	if got, err := f.s.Get(f.ctx, f.sender, r.RequestID); err != nil || got.Status != "revoked" {
		t.Errorf("the sender sees %q, %v, want revoked", got.Status, err)
	}
}

// What a machine cannot take is refused before the sender encrypts anything.
func TestPostgresTooLargeToHold(t *testing.T) {
	f := newStoredFixture(t)
	f.b.missing = true
	in := f.input()
	in.TotalBytes = f.s.transfer.AutomaticMaxBatchBytes // sealed, it is over the limit
	var large *HeldTooLargeError
	if _, err := f.s.Create(f.ctx, in); !errors.As(err, &large) || large.MaxBytes != in.TotalBytes {
		t.Errorf("create = %v, want HeldTooLargeError", err)
	}
}

// What ends a waiting send: the sender cancels, somebody leaves the team, the file right or the holder goes, time runs
// out. The holder then deletes its copy, and nothing is handed over.
func TestPostgresHeldSendEnds(t *testing.T) {
	for name, end := range map[string]struct {
		status string
		do     func(f *storedFixture, r Request)
	}{
		"canceled": {"revoked", func(f *storedFixture, r Request) {
			if _, err := f.s.CancelStored(f.ctx, f.recipient, r.RequestID); !errors.Is(err, ErrNotFound) {
				f.t.Errorf("the recipient canceled the send: %v", err)
			}
			for range 2 { // the second after a lost answer
				if got, err := f.s.CancelStored(f.ctx, f.sender, r.RequestID); err != nil || got.Status != "revoked" {
					f.t.Errorf("cancel = %q, %v", got.Status, err)
				}
			}
		}},
		"declined": {"declined", func(f *storedFixture, r Request) {
			if _, err := f.s.Decide(f.ctx, f.recipient, r.RequestID, "declined", r.DecisionGeneration); err != nil {
				f.t.Error(err)
			}
		}},
		"sender left the team": {"revoked", func(f *storedFixture, r Request) {
			f.exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, f.team, f.sender)
		}},
		"no file right any more": {"revoked", func(f *storedFixture, r Request) {
			teamstest.SetMachineAccess(f.t, f.db, f.team, f.destination, f.sender)
		}},
		"computer removed": {"revoked", func(f *storedFixture, r Request) {
			f.exec(`UPDATE paperboat.user_machines SET revoked_at=now(),state='revoked' WHERE id=$1`, f.destination)
		}},
		"holder removed": {"revoked", func(f *storedFixture, r Request) {
			f.exec(`UPDATE paperboat.user_machines SET revoked_at=now(),state='revoked' WHERE id=$1`, f.source)
		}},
		"expired": {"expired", func(f *storedFixture, r Request) { f.now = r.ExpiresAt.Add(time.Second) }},
	} {
		t.Run(name, func(t *testing.T) {
			f := newStoredFixture(t)
			f.b.missing = true
			f.signIn(f.source, f.sender)
			r := f.held("")
			if r.HeldMachineID != f.source || r.Status != "pending" {
				t.Fatalf("held = %+v", r)
			}
			end.do(f, r)
			f.online(f.destination, name != "computer removed")
			if got := f.state(f.source, r.RequestID); got != HeldEnded {
				t.Errorf("the holder does %q, want ended", got)
			}
			if _, err := f.s.PushHeld(f.ctx, f.source, "signin_"+f.source, r.RequestID); !errors.Is(err, ErrNotFound) {
				t.Errorf("push = %v, want ErrNotFound", err)
			}
			for range 200 { // other tests' requests share the sweep
				if err := f.s.PruneStored(f.ctx); err != nil && !errors.Is(err, ErrOffline) {
					t.Fatal(err)
				}
				var status string
				if err := f.db.SQL().QueryRowContext(f.ctx, `SELECT status FROM paperboat.team_inbox_requests WHERE request_id=$1`, r.RequestID).Scan(&status); err != nil {
					t.Fatal(err)
				}
				if status == end.status {
					return
				}
			}
			t.Errorf("the send did not become %q", end.status)
		})
	}
}

// A phone still sends only to a computer that is on, and a machine that takes no files itself keeps none.
func TestPostgresOnlyMachinesThatTakeFilesHold(t *testing.T) {
	f := newStoredFixture(t)
	f.s.SetBuckets(nil)
	f.exec(`UPDATE paperboat.user_machines SET observed_capabilities='{}' WHERE id=$1`, f.source)
	if _, err := f.s.Create(f.ctx, f.input()); !errors.Is(err, ErrOffline) {
		t.Errorf("held on a machine that takes no files: %v", err)
	}
	f.exec(`UPDATE paperboat.user_machines SET observed_capabilities=configured_capabilities WHERE id=$1`, f.source)
	in := f.input()
	in.HolderMachineID = f.alternate // not signed in, and not shared with the sender
	if _, err := f.s.Create(f.ctx, in); !errors.Is(err, ErrHolder) {
		t.Errorf("held on a machine the sender cannot use: %v", err)
	}
}
