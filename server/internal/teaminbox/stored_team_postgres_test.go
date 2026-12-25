package teaminbox

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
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
