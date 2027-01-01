package teaminbox

import (
	"encoding/base64"
	"errors"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

// teamOwned makes destination, which recipient enrolled, the team's: another person owns the team, and only sender has files.
func (f *storedFixture) teamOwned() {
	f.t.Helper()
	keeper := "keeper_" + f.sender
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, keeper)
	f.exec(`UPDATE paperboat.billing_workspaces SET quantity=5 WHERE team_id=$1`, f.team)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, f.team, keeper)
	f.exec(`UPDATE paperboat.teams SET owner_account=$2 WHERE team_id=$1`, f.team, keeper)
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, f.destination, f.team)
}

func (f *storedFixture) leaves(account string) {
	f.t.Helper()
	f.exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, f.team, account)
}

// live is a send that carries no sealed list, as one to an own machine does.
func (f *storedFixture) live(sender, source string) (Request, error) {
	in := f.input()
	in.SenderAccount, in.SourceMachineID, in.SealedManifest = sender, source, nil
	return f.s.Create(f.ctx, in)
}

func TestPostgresSendToATeamsMachineAsksNobody(t *testing.T) {
	f := newStoredFixture(t)
	f.teamOwned()
	f.online(f.destination, true)
	stranger, away := "stranger_"+f.sender, "away_"+f.sender
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, stranger)
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, "other-"+f.team, stranger)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, "other-"+f.team, stranger)
	f.machine(away, stranger, true)
	check := func(when string) {
		t.Helper()
		if mode, err := f.s.SendMode(f.ctx, f.sender, f.source, f.destination, ""); err != nil || !mode.Own {
			t.Errorf("%s, send mode = %+v, %v; want no approval", when, mode, err)
		}
		if r, err := f.live(f.sender, f.source); err != nil || r.Status != "not_required" || r.RecipientAccount != f.sender {
			t.Errorf("%s, send = %+v, %v; want not_required", when, r, err)
		}
		if _, err := f.live(f.recipient, f.alternate); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s, the enroller without the files grant: %v, want forbidden", when, err)
		}
		if _, err := f.live(stranger, away); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s, somebody of another team: %v, want forbidden", when, err)
		}
	}
	check("enroller in the team")
	f.leaves(f.recipient)
	check("enroller left")
	teamstest.SetMachineAccess(t, f.db, f.team, f.destination, f.sender)
	if _, err := f.live(f.sender, f.source); !errors.Is(err, ErrForbidden) {
		t.Errorf("grant taken: %v, want forbidden", err)
	}
}

// Files for a team's offline machine wait in the team's storage, for that machine only.
func TestPostgresStoredForATeamsMachine(t *testing.T) {
	f := newStoredFixture(t)
	f.teamOwned()
	f.leaves(f.recipient)
	mode, err := f.s.SendMode(f.ctx, f.sender, f.source, f.destination, "")
	if err != nil || mode.Own || !mode.Stored || mode.HostKeys[f.destination] == nil {
		t.Fatalf("send mode = %+v, %v", mode, err)
	}
	r, err := f.create()
	if err != nil || !r.Stored || r.Status != "approved" || r.TeamID != f.team || r.RecipientAccount != f.sender {
		t.Fatalf("create = %+v, %v", r, err)
	}
	recipients, err := f.s.StoredRecipients(f.ctx, f.sender, r.RequestID)
	if err != nil || len(recipients) != 1 || recipients[0].MachineID != f.destination {
		t.Fatalf("machines to seal for = %+v, %v; want the team's machine only", recipients, err)
	}
	metadata := f.metadata()
	if err := f.s.PutStored(f.ctx, f.sender, r.RequestID, metadata); !errors.Is(err, ErrInvalid) {
		t.Errorf("sealed for the enroller's own machine too: %v, want invalid", err)
	}
	delete(metadata.SealedKeys, f.alternate)
	if err := f.s.PutStored(f.ctx, f.sender, r.RequestID, metadata); err != nil {
		t.Fatal(err)
	}
	upload := func() error {
		_, err := f.s.StoredUploadURLs(f.ctx, f.sender, r.RequestID, wire.Range{Count: 1})
		return err
	}
	if err := upload(); err != nil {
		t.Fatal(err)
	}
	before := f.woken(f.destination)
	if err := f.s.StoredUploaded(f.ctx, f.sender, r.RequestID); err != nil {
		t.Fatal(err)
	}
	if f.woken(f.destination) == before {
		t.Error("the team's machine was not told about the files")
	}
	if err := f.s.PruneStored(f.ctx); err != nil {
		t.Fatal(err)
	}
	deliverable := func(machine string) int {
		t.Helper()
		page, err := f.s.StoredDeliverable(f.ctx, machine)
		if err != nil {
			t.Fatal(err)
		}
		return len(page.Transfers)
	}
	if got := deliverable(f.destination); got != 1 {
		t.Errorf("the team's machine is offered %d transfers, want 1", got)
	}
	if got := deliverable(f.alternate); got != 0 {
		t.Errorf("the enroller's own machine is offered %d transfers", got)
	}
	// Without the grant nothing more is put into the team's storage and nothing arrives.
	teamstest.SetMachineAccess(t, f.db, f.team, f.destination, f.sender)
	if err := upload(); !errors.Is(err, ErrNotFound) {
		t.Errorf("upload without the grant: %v, want not found", err)
	}
	if got := deliverable(f.destination); got != 0 {
		t.Errorf("offered %d transfers without the grant", got)
	}
	teamstest.SetMachineAccess(t, f.db, f.team, f.destination, f.sender, "files")
	f.exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, f.team, f.sender)
	if err := upload(); !errors.Is(err, ErrNotFound) {
		t.Errorf("upload by somebody who left: %v, want not found", err)
	}
	f.exec(`UPDATE paperboat.team_members SET active=true WHERE team_id=$1 AND account_id=$2`, f.team, f.sender)
	teamstest.SetMachineAccess(t, f.db, f.team, f.destination, f.sender, "files")
	if _, err := f.s.StoredDownloadURLs(f.ctx, f.destination, r.RequestID, wire.Range{Count: 1}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.StoredReceived(f.ctx, f.destination, r.RequestID, r.ManifestDigest); err != nil {
		t.Fatal(err)
	}
}

// Without the team's storage they wait on the sending machine; one that keeps no files says what is missing.
func TestPostgresHeldForATeamsMachine(t *testing.T) {
	f := newStoredFixture(t)
	f.teamOwned()
	f.leaves(f.recipient)
	f.b.missing = true
	session := f.signIn(f.source, f.sender)
	r := f.held("")
	if r.Status != "approved" || r.HeldMachineID != f.source || r.TeamID != f.team {
		t.Fatalf("held = %+v", r)
	}
	f.online(f.destination, true)
	if leg, err := f.s.PushHeld(f.ctx, f.source, session, r.RequestID); err != nil || leg.MachineID != f.destination {
		t.Errorf("hand-over = %+v, %v", leg, err)
	}
	f.online(f.destination, false)
	f.exec(`UPDATE paperboat.user_machines SET observed_capabilities='{}' WHERE id=$1`, f.source)
	if _, err := f.live(f.sender, f.source); !errors.Is(err, ErrNoStorage) {
		t.Errorf("nothing can keep them: %v, want no storage", err)
	}
}

// Files a teammate sent to a person go to that person's own machines, never to a team's machine they once enrolled.
func TestPostgresTeammatesFilesDoNotLandOnATeamsMachine(t *testing.T) {
	f := newStoredFixture(t)
	r := f.uploaded()
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, f.alternate, f.team)
	if _, err := f.s.Decide(f.ctx, f.recipient, r.RequestID, "approved", r.DecisionGeneration, f.alternate); !errors.Is(err, ErrForbidden) {
		t.Errorf("accepted onto a team's machine: %v, want forbidden", err)
	}
	second, err := f.create()
	if err != nil {
		t.Fatal(err)
	}
	recipients, err := f.s.StoredRecipients(f.ctx, f.sender, second.RequestID)
	if err != nil || slices.ContainsFunc(recipients, func(m wire.Recipient) bool { return m.MachineID == f.alternate }) {
		t.Errorf("machines to seal for = %+v, %v", recipients, err)
	}
	if _, err := f.s.Decide(f.ctx, f.recipient, r.RequestID, "approved", r.DecisionGeneration, f.destination); err != nil {
		t.Errorf("accepted onto their own machine: %v", err)
	}
}

// A member sends from a team's machine somebody else enrolled: accepting it does not end it, once they left it does.
func TestPostgresSendFromATeamsMachine(t *testing.T) {
	f := newStoredFixture(t)
	enroller, source := "enroller_"+f.sender, "team_source_"+f.sender
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, enroller)
	f.exec(`UPDATE paperboat.billing_workspaces SET quantity=5 WHERE team_id=$1`, f.team)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, f.team, enroller)
	f.machine(source, enroller, true)
	f.exec(`UPDATE paperboat.user_machines SET public_identity_key=NULL WHERE id=$1`, f.source)
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=$2,public_identity_key=$3 WHERE id=$1`, source, f.team, base64.RawURLEncoding.EncodeToString(f.writer))
	f.source = source
	accept := func(r Request) error {
		_, err := f.s.Decide(f.ctx, f.recipient, r.RequestID, "approved", r.DecisionGeneration, "")
		return err
	}
	if err := accept(f.uploaded()); err != nil {
		t.Errorf("accepted: %v", err)
	}
	f.leaves(enroller)
	if err := accept(f.uploaded()); err != nil {
		t.Errorf("accepted after the enroller left: %v", err)
	}
	late := f.uploaded()
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, source)
	if err := accept(late); !errors.Is(err, ErrRevoked) {
		t.Errorf("sent from what is now somebody else's own machine: %v, want revoked", err)
	}
}
