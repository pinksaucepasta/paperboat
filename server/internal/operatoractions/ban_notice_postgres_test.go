package operatoractions

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
)

// A ban mails the person once, with the reference and the appeal route; a replay of the receipt and a ban by a
// person without a verified address queue nothing more.
func TestBanMailsTheBannedPersonOnce(t *testing.T) {
	store := testDB(t)
	ctx := context.Background()
	s := NewService(store)
	s.ConfigureMail(config.TransactionalMail{SupportEmail: "contact@mail.example.test"})
	t.Cleanup(mailtest.On(t, store))
	x := fmt.Sprint(time.Now().UnixNano())
	admin, user, unverified := "operator_"+uuid.NewString(), "ban_mail_"+x, "ban_nomail_"+x
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.operator_accounts(id,email,password_hash,status,role) VALUES($1,$1||'@test.invalid','x','active','admin')`, admin)
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,status,role) VALUES($1,'wo_'||$1,$1||'@example.test',true,'active','user'),($2,'wo_'||$2,$2||'@example.test',false,'active','user')`, user, unverified)
	t.Cleanup(func() {
		bg := context.Background()
		store.SQL().ExecContext(bg, `DELETE FROM paperboat.transactional_mail_outbox WHERE mail_id LIKE 'account-banned:%' AND payload->>'html' LIKE '%'||$1||'%'`, x)
		store.SQL().ExecContext(bg, `DELETE FROM paperboat.bans WHERE subject_id IN ($1,$2)`, user, unverified)
		store.SQL().ExecContext(bg, `DELETE FROM paperboat.account_deletion_jobs WHERE user_id IN ($1,$2)`, user, unverified)
	})
	version := func(id string) int64 {
		var v int64
		if err := store.SQL().QueryRowContext(ctx, `SELECT version FROM paperboat.users WHERE id=$1`, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	reason := "abuse-" + x
	ban := func(id string) {
		t.Helper()
		revision := version(id)
		for range 2 { // the second call replays the same receipt
			if _, err := s.Execute(ctx, admin, "ban-key-"+id, "account_ban", id, reason, Input{Revision: revision}); err != nil {
				t.Fatal(err)
			}
		}
	}
	ban(user)
	ban(unverified)
	rows, err := store.SQL().QueryContext(ctx, `SELECT payload->>'subject',payload->'to'->>0,payload->>'html' FROM paperboat.transactional_mail_outbox WHERE mail_id LIKE 'account-banned:%' AND payload->>'html' LIKE '%'||$1||'%'`, x)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var subject, to, body string
		if err := rows.Scan(&subject, &to, &body); err != nil {
			t.Fatal(err)
		}
		n++
		if to != user+"@example.test" || !strings.Contains(body, reason) || !strings.Contains(body, "Reference for an appeal: ban_") || !strings.Contains(body, "contact@mail.example.test") || !strings.Contains(body, "A person reviews every appeal") {
			t.Fatalf("ban mail to=%s subject=%q body=%s", to, subject, body)
		}
	}
	if n != 1 {
		t.Fatalf("ban mails = %d, want 1 (one verified address, replay is silent)", n)
	}
}

func TestTeamBanMailsOnlyActiveOwnersAndAdminsOnce(t *testing.T) {
	store := testDB(t)
	ctx := context.Background()
	s := NewService(store)
	s.ConfigureMail(config.TransactionalMail{SupportEmail: "contact@mail.example.test"})
	t.Cleanup(mailtest.On(t, store))
	x := fmt.Sprint(time.Now().UnixNano())
	operator := "operator_" + uuid.NewString()
	team := "ban-team-mail-" + x
	owner, admin, billing, member, suspended, removed := "ban_owner_"+x, "ban_admin_"+x, "ban_billing_"+x, "ban_member_"+x, "ban_suspended_"+x, "ban_removed_"+x
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.operator_accounts(id,email,password_hash,status,role) VALUES($1,$1||'@test.invalid','x','active','admin')`, operator)
	for _, account := range []string{owner, admin, billing, member, suspended, removed} {
		status := "active"
		if account == suspended {
			status = "suspended"
		}
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,status,role) VALUES($1,'wo_'||$1,$1||'@example.test',true,$2,'user')`, account, status)
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	for _, membership := range []struct {
		account string
		role    string
		active  bool
	}{{owner, "member", true}, {admin, "admin", true}, {billing, "billing", true}, {member, "member", true}, {suspended, "admin", true}, {removed, "admin", false}} {
		exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,$3,$4)`, team, membership.account, membership.role, membership.active)
	}
	t.Cleanup(func() {
		bg := context.Background()
		for _, query := range []string{
			`DELETE FROM paperboat.transactional_mail_outbox WHERE mail_id LIKE 'team-banned:%' AND payload->>'html' LIKE '%'||$1||'%'`,
			`DELETE FROM paperboat.bans WHERE subject_kind='team' AND subject_id=$1`,
			`DELETE FROM paperboat.account_deletion_jobs WHERE user_id IN ($1,$2,$3,$4,$5,$6)`,
			`DELETE FROM paperboat.team_members WHERE team_id=$1`,
			`DELETE FROM paperboat.teams WHERE team_id=$1`,
		} {
			if query == `DELETE FROM paperboat.account_deletion_jobs WHERE user_id IN ($1,$2,$3,$4,$5,$6)` {
				_, _ = store.SQL().ExecContext(bg, query, owner, admin, billing, member, suspended, removed)
			} else {
				_, _ = store.SQL().ExecContext(bg, query, team)
			}
		}
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id IN ($1,$2,$3,$4,$5,$6)`, owner, admin, billing, member, suspended, removed)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.operator_accounts WHERE id=$1`, operator)
	})

	for range 2 {
		if _, err := s.Execute(ctx, operator, "team-ban-mail-"+x, "team_ban", team, "test reason "+x, Input{Revision: 1}); err != nil {
			t.Fatal(err)
		}
	}
	for account, want := range map[string]int{owner: 1, admin: 1, billing: 0, member: 0, suspended: 0, removed: 0} {
		var got int
		if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE mail_id LIKE 'team-banned:%' AND payload->'to'->>0=$1 AND payload->>'html' LIKE '%'||$2||'%'`, account+"@example.test", x).Scan(&got); err != nil || got != want {
			t.Errorf("team-ban mail to %s = %d, want %d: %v", account, got, want, err)
		}
	}
}
