package workspacedomain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

var testMail = config.TransactionalMail{SMTPHost: "smtp.example.test", From: "mail@example.test", ConsoleOrigin: "https://console.example.test"}

func TestRenewalMessageSaysUntilWhenItWorks(t *testing.T) {
	ends := time.Date(2027, 1, 8, 9, 30, 0, 0, time.UTC)
	link := "https://console.example.test/network/domains?workspace=personal#domains"
	before := renewalMessage(mailtest.Policy, "owner@example.test", "dev.example.com", CertificateFailureMessage("caa_blocked"), link, ends, false, false)
	mailtest.Check(t, "ending", before, link, "Open the domain", "dev.example.com", "8 January 2027, 09:30 UTC", "CAA record")
	after := renewalMessage(mailtest.Policy, "owner@example.test", "dev.example.com", CertificateFailureMessage(""), link, ends, true, true)
	mailtest.Check(t, "ended", after, link, "Open the domain", "It ended on 8 January 2027, 09:30 UTC", "owner or admin of the team")
}

func TestLostVerificationMessageNamesTheRecord(t *testing.T) {
	link := "https://console.example.test/network/domains?workspace=personal#domains"
	m := lostMessage(mailtest.Policy, "owner@example.test", "dev.example.com", "_acme-challenge.dev.example.com", "dev.example.com.0123.challenges.example.test", link, false)
	mailtest.Check(t, "lost", m, link, "_acme-challenge.dev.example.com", "dev.example.com.0123.challenges.example.test", "are not served until it is back")
}

func TestALostVerificationRecordIsMailedOncePerLossOnPostgres(t *testing.T) {
	database := openTestDB(t)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, admin, member := "usr_lost_owner_"+suffix, "usr_lost_admin_"+suffix, "usr_lost_member_"+suffix
	team := "lost-team-" + suffix[len(suffix)-8:]
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, account := range []string{owner, admin, member} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status,email_verified) VALUES($1,$1,$1||'@example.test','active',true)`, account)
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'admin',true),($1,$4,1,'member',true)`, team, owner, admin, member)

	cfg := Config{ChallengeZone: "challenges.example.test", RoutingBase: "targets.example.test", ServedBase: "tunnels.example.test"}
	service := New(database, cfg)
	teamCtx := workspace.WithContext(ctx, workspace.Scope{ID: team, TeamID: team})
	hostname := "lost-" + suffix + ".example.com"
	view, err := service.Add(teamCtx, owner, owner, hostname, PurposeTunnels)
	if err != nil {
		t.Fatal(err)
	}
	// A verified domain left behind would be due for a certificate in the next test's pass.
	t.Cleanup(func() { exec(`UPDATE paperboat.workspace_domains SET ownership_state='failed' WHERE id=$1`, view.ID) })
	record, down := "", false
	worker, err := NewWorker(database, cfg, WorkerConfig{Mail: testMail, Lookup: func(_ context.Context, name string, qtype uint16) ([]string, error) {
		if name != "_acme-challenge."+hostname || qtype != dns.TypeCNAME {
			return nil, nil
		}
		if down {
			return nil, errors.New("resolver does not answer")
		}
		if record == "" {
			return nil, nil
		}
		return []string{record}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	challenge := view.Records[0].Value
	check := func(state string, mails int) {
		t.Helper()
		if _, err := service.Check(teamCtx, owner, view.ID); err != nil {
			t.Fatal(err)
		}
		if err := worker.CheckDNS(ctx, 500); err != nil {
			t.Fatal(err)
		}
		if got, err := service.Get(teamCtx, owner, view.ID); err != nil || got.State != state {
			t.Fatalf("state = %+v %v, want %s", got.State, err, state)
		}
		var count, members int
		if err := database.Pool().QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE mail_id LIKE '%:'||$2) FROM paperboat.transactional_mail_outbox WHERE mail_id LIKE 'domain-unverified:'||$1||':%'`, view.ID, member).Scan(&count, &members); err != nil || count != mails || members != 0 {
			t.Fatalf("mails = %d (member %d) %v, want %d", count, members, err, mails)
		}
	}
	check("pending_dns", 0) // never verified: nothing was lost
	record = challenge
	check("verified", 0)
	record = ""
	check("pending_dns", 2)
	check("pending_dns", 2)
	record = challenge
	check("verified", 2)
	record = "elsewhere.example.net"
	check("pending_dns", 4)
	record = challenge
	check("verified", 4)
	down = true
	check("verified", 4)
}

func TestRenewalFailureIsMailedOncePerCertificateOnPostgres(t *testing.T) {
	database := openTestDB(t)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, admin, member := "usr_mail_owner_"+suffix, "usr_mail_admin_"+suffix, "usr_mail_member_"+suffix
	team := "mail-team-" + suffix[len(suffix)-8:]
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, account := range []string{owner, admin, member} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status,email_verified) VALUES($1,$1,$1||'@example.test','active',true)`, account)
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'admin',true),($1,$4,1,'member',true)`, team, owner, admin, member)
	worker, err := NewWorker(database, Config{ChallengeZone: "challenges.example.test", RoutingBase: "targets.example.test", ServedBase: "tunnels.example.test"}, WorkerConfig{Mail: testMail})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	worker.now = func() time.Time { return now }
	day := 24 * time.Hour
	for _, held := range []struct {
		name string
		team sql.NullString
		told []string
	}{{"personal", sql.NullString{}, []string{owner}}, {"team", sql.NullString{String: team, Valid: true}, []string{owner, admin}}} {
		row := dbsqlc.WorkspaceDomain{ID: "wsd_" + held.name + suffix, AccountID: sql.NullString{String: owner, Valid: true}, OwnerTeamID: held.team, Hostname: held.name + ".example.com"}
		fail := func(ends time.Time, want int) {
			t.Helper()
			row.CertificateExpiresAt = sql.NullTime{Time: ends, Valid: !ends.IsZero()}
			if err := worker.tellRenewalFailed(ctx, row, "issuer_unavailable"); err != nil {
				t.Fatal(err)
			}
			rows, err := database.SQL().QueryContext(ctx, `SELECT mail_id FROM paperboat.transactional_mail_outbox WHERE mail_id LIKE 'domain-certificate-%:'||$1||':%'`, row.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			got := 0
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					t.Fatal(err)
				}
				if strings.HasSuffix(id, member) {
					t.Fatalf("%s: a member was mailed: %s", held.name, id)
				}
				got++
			}
			if got != want*len(held.told) {
				t.Fatalf("%s: %d mails, want %d", held.name, got, want*len(held.told))
			}
		}
		now = time.Now().UTC().Truncate(time.Second)
		ends := now.Add(20 * day)
		fail(time.Time{}, 0) // a first certificate that never came
		fail(ends, 0)
		now = ends.Add(-13 * day)
		fail(ends, 1)
		now = now.Add(time.Hour)
		fail(ends, 1)
		now = ends.Add(time.Hour)
		fail(ends, 2)
		now = now.Add(time.Hour)
		fail(ends, 2)
		renewed := now.Add(90 * day)
		now = renewed.Add(-10 * day)
		fail(renewed, 3)
	}
}
