package teaminbox

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/teambucket"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

// Sending files into a team's bucket, and seeing the other side of a send, is for whoever is in the team now and signed
// in through its SSO. A sign-in that runs out ends nothing: the send goes on after it.
func TestPostgresStoredSendIsForTheTeamsMembersOfNow(t *testing.T) {
	f := newStoredFixture(t)
	key := hybridkemtest.Public(3)
	f.s.sharingKeys = func(context.Context, *db.Tx, []string) (map[string][]byte, error) {
		return map[string][]byte{f.sender: key}, nil
	}
	r, err := f.create()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutStored(f.ctx, f.sender, r.RequestID, f.metadata()); err != nil {
		t.Fatal(err)
	}
	second, err := f.create()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.PutStored(f.ctx, f.sender, second.RequestID, f.metadata()); err != nil {
		t.Fatal(err)
	}
	const sees, sends = "sees the other side", "sends into the bucket" // sending also needs the team to be paid for
	calls := []struct {
		name, kind string
		call       func() error
	}{
		{"recipients", sees, func() error { _, err := f.s.StoredRecipients(f.ctx, f.sender, r.RequestID); return err }},
		{"viewers", sees, func() error { _, err := f.s.StoredViewers(f.ctx, f.sender, r.RequestID); return err }},
		{"names for the console", sees, func() error {
			_, err := f.s.PutManifestGrants(f.ctx, f.sender, r.RequestID, []ManifestGrantInput{{AccountID: f.sender, SharingPublicKey: key, Sealed: []byte("sealed")}})
			return err
		}},
		{"metadata", sends, func() error { return f.s.PutStored(f.ctx, f.sender, r.RequestID, f.metadata()) }},
		{"upload addresses", sends, func() error {
			_, err := f.s.StoredUploadURLs(f.ctx, f.sender, r.RequestID, wire.Range{Count: 1})
			return err
		}},
		{"uploaded", sees, func() error { return f.s.StoredUploaded(f.ctx, f.sender, r.RequestID) }},
	}
	want := func(when string, toSee, toSend error) {
		t.Helper()
		for _, c := range calls {
			want := toSee
			if c.kind == sends {
				want = toSend
			}
			if err := c.call(); !errors.Is(err, want) {
				t.Errorf("%s, %s: %v, want %v", when, c.name, err, want)
			}
		}
	}
	member := func(change string) {
		f.exec(`UPDATE paperboat.team_members SET `+change+` WHERE team_id=$1 AND account_id=$2`, f.team, f.sender)
	}
	member(`active=false`)
	want("no member any more", ErrNotFound, ErrNotFound)
	member(`active=true`)
	f.exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=owner_account WHERE team_id=$1`, f.team)
	want("team suspended", ErrNotFound, ErrNotFound)
	f.exec(`UPDATE paperboat.teams SET suspended=false,suspended_at=NULL,suspended_by=NULL WHERE team_id=$1`, f.team)
	f.exec(`UPDATE paperboat.billing_workspaces SET period_start=now()-interval '80 days',period_end=now()-interval '60 days' WHERE team_id=$1`, f.team)
	want("team not paid for", nil, ErrNotFound)
	f.exec(`UPDATE paperboat.billing_workspaces SET period_start=now()-interval '1 day',period_end=now()+interval '30 days' WHERE team_id=$1`, f.team)

	f.exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=3600 WHERE team_id=$1`, f.team)
	want("SSO sign-in due", teams.ErrSSORequired, teams.ErrSSORequired)
	if err := f.s.PruneStored(f.ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := f.s.Get(f.ctx, f.recipient, r.RequestID); err != nil || got.Status != "pending" {
		t.Fatalf("a due sign-in ended the send: %q, %v", got.Status, err)
	}
	if got, err := f.s.Decide(f.ctx, f.recipient, r.RequestID, "approved", r.DecisionGeneration, f.destination); err != nil || got.Status != "approved" {
		t.Fatalf("accepted while the sender's sign-in is due: %q, %v", got.Status, err)
	}
	f.exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=owner_account WHERE team_id=$1`, f.team)
	if _, err := f.s.Decide(f.ctx, f.recipient, second.RequestID, "approved", second.DecisionGeneration, f.destination); !errors.Is(err, ErrRevoked) {
		t.Errorf("accepted in a suspended team while the sender's sign-in is due: %v", err)
	}
	f.exec(`UPDATE paperboat.teams SET suspended=false,suspended_at=NULL,suspended_by=NULL WHERE team_id=$1`, f.team)
	f.exec(`UPDATE paperboat.teams SET owner_account=$2 WHERE team_id=$1`, f.team, f.sender)
	if _, err := f.s.StoredRecipients(f.ctx, f.recipient, r.RequestID); err != teams.ErrSSORequired {
		t.Errorf("SSO sign-in due, the recipient: %v", err)
	}
	f.exec(`UPDATE paperboat.teams SET owner_account=$2 WHERE team_id=$1`, f.team, f.recipient)
	member(`sso_verified_at=now()`)
	want("after the SSO sign-in", nil, nil)
	if page, err := f.s.StoredDeliverable(f.ctx, f.destination); err != nil || len(page.Transfers) != 1 {
		t.Fatalf("delivered after the sign-in: %d, %v", len(page.Transfers), err)
	}
}

// A live send that was accepted is not ended either when its sender's sign-in runs out before it starts.
func TestPostgresLiveSendWaitsForTheSendersSSOSignIn(t *testing.T) {
	f := newStoredFixture(t)
	f.s.SetBuckets(nil)
	f.exec(`UPDATE paperboat.user_machines SET state='online',online=true WHERE id=$1`, f.destination)
	in := f.input()
	in.ExpiresAt = f.now.Add(10 * time.Minute)
	r, err := f.s.Create(f.ctx, in)
	if err != nil || r.Stored {
		t.Fatalf("live send: %+v, %v", r, err)
	}
	if r, err = f.s.Decide(f.ctx, f.recipient, r.RequestID, "approved", r.DecisionGeneration); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=3600 WHERE team_id=$1`, f.team)
	if _, err := f.s.Consume(f.ctx, f.sender, r.RequestID, r.ManifestDigest); err != teams.ErrSSORequired {
		t.Fatalf("SSO sign-in due: %v", err)
	}
	f.exec(`UPDATE paperboat.team_members SET sso_verified_at=now() WHERE team_id=$1 AND account_id=$2`, f.team, f.sender)
	if _, err := f.s.Consume(f.ctx, f.sender, r.RequestID, r.ManifestDigest); err != nil {
		t.Fatalf("after the SSO sign-in: %v", err)
	}
}

// A team's bucket is connected without choosing what it holds, and a teammate's files wait in it. They go directly when
// the machine is online and nobody has to approve them, and a phone, which cannot send into storage, never leaves
// a request waiting there.
func TestPostgresTeamStorageHoldsFilesOnlyWhenTheyHaveToWait(t *testing.T) {
	f := newStoredFixture(t)
	buckets := teambucket.New(f.db, "test-bucket-custody-key")
	secret, err := secrets.Encrypt("test-bucket-custody-key", "test-secret")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO paperboat.team_buckets(team_id,endpoint,region,bucket,prefix,path_style,access_key_id,secret,checked_at)
 VALUES($1,'https://bucket.example.test','test-region','test-bucket','stored-tests',true,'test-access',$2,now())`, f.team, secret)
	f.s.SetBuckets(buckets)
	phone := "machine_app_" + f.sender
	f.exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at)
 VALUES($1,$2,'client','phone','app','ios',ARRAY['machines:connect'],'active',now(),now())`, "session_"+phone, f.sender)
	f.exec(`INSERT INTO paperboat.phones(id,user_id,installation_hash,session_id,name,os,created_at) VALUES($1,$2,$3,$3,'phone','ios',now())`, phone, f.sender, "session_"+phone)
	send := func(what, source string, online, automatic, stored bool, status string) {
		t.Helper()
		state, mode := "offline", "manual"
		if online {
			state = "online"
		}
		if automatic {
			mode = "automatic"
		}
		f.exec(`UPDATE paperboat.user_machines SET state=$2,online=$3 WHERE id=$1`, f.destination, state, online)
		if err := f.s.SetSenderPolicy(f.ctx, f.recipient, f.sender, mode); err != nil {
			t.Fatal(err)
		}
		in := f.input()
		in.SourceMachineID = source
		if got, err := f.s.SendMode(f.ctx, f.sender, source, f.destination, ""); err != nil || got.Own || got.Stored != stored {
			t.Errorf("%s: send mode %+v, %v, want stored %v", what, got, err, stored)
		}
		if r, err := f.s.Create(f.ctx, in); err != nil || r.Stored != stored || r.Status != status {
			t.Errorf("%s: stored %v, %q, %v, want %v, %q", what, r.Stored, r.Status, err, stored, status)
		}
	}
	send("offline", f.source, false, false, true, "pending")
	send("offline, accepted automatically", f.source, false, true, true, "pending")
	send("online, to be approved", f.source, true, false, true, "pending")
	send("online, accepted automatically", f.source, true, true, false, "approved")
	send("online, from a phone", phone, true, false, false, "pending")
	f.exec(`UPDATE paperboat.user_machines SET state='offline',online=false WHERE id=$1`, f.destination)
	in := f.input()
	in.SourceMachineID = phone
	if _, err := f.s.Create(f.ctx, in); err != ErrOffline {
		t.Errorf("offline, from a phone: %v, want ErrOffline", err)
	}
}
