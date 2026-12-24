package workspacedomain

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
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
	worker, err := NewWorker(database, Config{ChallengeZone: "challenges.example.test", RoutingBase: "tunnels.example.test"}, WorkerConfig{Mail: testMail})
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
		row := dbsqlc.WorkspaceDomain{ID: "wsd_" + held.name + suffix, AccountID: owner, OwnerTeamID: held.team, Hostname: held.name + ".example.com"}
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
