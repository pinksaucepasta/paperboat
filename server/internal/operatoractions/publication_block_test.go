package operatoractions

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
)

// Edge abuse plan 3.6.3: an operator takes one hostname down and restores it with revision checks;
// the row stays as evidence, a legal block is recorded as legal, and the owner gets one mail per block.
func TestPublicationBlockTakesDownRestoresAndMailsTheOwner(t *testing.T) {
	store := testDB(t)
	ctx := context.Background()
	x := fmt.Sprint(time.Now().UnixNano())
	actor, owner, host := "operator_"+uuid.NewString(), "opa_owner_"+x, "phish-"+x+".example.test"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.operator_accounts(id,email,password_hash,status,role) VALUES($1,$1||'@test.invalid','unused test login','active','operations')`, actor)
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status,role,email_verified) VALUES($1,$1,$1||'@test.invalid','active','user',true)`, owner)
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.publication_blocks WHERE hostname=$1`, host)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.transactional_mail_outbox WHERE mail_id LIKE $1`, "publication-blocked:"+host+":%")
	})
	s := NewService(store)
	s.ConfigureMail(config.TransactionalMail{SupportEmail: "contact@mail.example.test"})
	t.Cleanup(mailtest.On(t, store))
	if _, err := s.Execute(ctx, actor, "unblock-missing-"+x, "publication_unblock", host, "abuse_case", Input{Revision: 1}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unblocking a name never blocked: %v", err)
	}
	if _, err := s.Execute(ctx, actor, "block-bad-host-"+x, "publication_block", "bad host\r\nBcc: x", "abuse_case", Input{Revision: 1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("malformed host: %v", err)
	}
	if _, err := s.Execute(ctx, actor, "block-stale-"+x, "publication_block", host, "abuse_case", Input{Revision: 2}); !errors.Is(err, ErrConflict) {
		t.Fatalf("first block with revision 2: %v", err)
	}
	// An open abuse report about this host that the block names is marked actioned by the block, in the block's own
	// event; a report about another host is left open even if named.
	report := "abuse_00000000-0000-4000-8000-" + fmt.Sprintf("%012d", time.Now().UnixNano()%1e12)
	other := "abuse_00000000-0000-4000-9000-" + fmt.Sprintf("%012d", time.Now().UnixNano()%1e12)
	exec(`INSERT INTO paperboat.abuse_reports(id,hostname,url,reason) VALUES($1,$2,'https://'||$2,'phishing'),($3,'other-'||$2,'https://other-'||$2,'spam')`, report, host, other)
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.abuse_reports WHERE id IN ($1,$2)`, report, other)
	})
	blocked, err := s.Execute(ctx, actor, "block-"+x, "publication_block", strings.ToUpper(host), "Fake bank login", Input{Revision: 1, Legal: true, ReportID: report, Note: "seen by two of us"})
	if err != nil || blocked.ResourceID != host || blocked.State != "blocked" || blocked.Version != 1 {
		t.Fatalf("block=%#v err=%v", blocked, err)
	}
	var legal, isBlocked bool
	if err = store.SQL().QueryRowContext(ctx, `SELECT blocked,legal FROM paperboat.publication_blocks WHERE hostname=$1`, host).Scan(&isBlocked, &legal); err != nil || !isBlocked || !legal {
		t.Fatalf("row blocked=%v legal=%v err=%v", isBlocked, legal, err)
	}
	var status, by string
	if err = store.SQL().QueryRowContext(ctx, `SELECT status,coalesce(triaged_by,'') FROM paperboat.abuse_reports WHERE id=$1`, report).Scan(&status, &by); err != nil || status != "actioned" || by != actor {
		t.Fatalf("the report the block referenced: status=%q by=%q err=%v", status, by, err)
	}
	var reason, note, target string
	if err = store.SQL().QueryRowContext(ctx, `SELECT reason,note,targets->0->>'id' FROM paperboat.audit_events WHERE event_type='hostname.blocked' AND resource_id=$1 AND activity_target_name=$1 AND actor_user_id=$2`, host, actor).Scan(&reason, &note, &target); err != nil ||
		reason != "Fake bank login" || note != "seen by two of us" || target != report {
		t.Fatalf("the block's event: reason %q, note %q, target %q, err=%v", reason, note, target, err)
	}
	// Repeating the block (same revision, already blocked) with the other report as reference changes nothing.
	if _, err = s.Execute(ctx, actor, "block-other-"+x, "publication_block", host, "Fake bank login", Input{Revision: 1, Legal: true, ReportID: other}); err != nil {
		t.Fatalf("repeated block: %v", err)
	}
	if err = store.SQL().QueryRowContext(ctx, `SELECT status FROM paperboat.abuse_reports WHERE id=$1`, other).Scan(&status); err != nil || status != "open" {
		t.Fatalf("a report about another host was touched: %q %v", status, err)
	}
	restored, err := s.Execute(ctx, actor, "unblock-"+x, "publication_unblock", host, "abuse_case", Input{Revision: 1})
	if err != nil || restored.State != "active" || restored.Version != 2 {
		t.Fatalf("unblock=%#v err=%v", restored, err)
	}
	// The owner is found from the serving route at block time; set it here, then block again.
	exec(`UPDATE paperboat.publication_blocks SET account_id=$2 WHERE hostname=$1`, host, owner)
	again, err := s.Execute(ctx, actor, "block-again-"+x, "publication_block", host, "abuse_case_2", Input{Revision: 2})
	if err != nil || again.State != "blocked" || again.Version != 3 {
		t.Fatalf("re-block=%#v err=%v", again, err)
	}
	var mails int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE mail_id=$1 AND payload->'to'->>0=$2 AND payload->>'html' LIKE '%write to contact@mail.example.test%'`, "publication-blocked:"+host+":3:"+owner, owner+"@test.invalid").Scan(&mails); err != nil || mails != 1 {
		t.Fatalf("owner mails=%d err=%v", mails, err)
	}
	if err = store.SQL().QueryRowContext(ctx, `SELECT legal FROM paperboat.publication_blocks WHERE hostname=$1`, host).Scan(&legal); err != nil || legal {
		t.Fatalf("a non-legal re-block kept legal=%v err=%v", legal, err)
	}
}

func TestPublicationHostPatternRefusesAnythingButADNSName(t *testing.T) {
	for _, bad := range []string{"", "a b.example.test", "a.example.test\r\nBcc: x@example.test", "-a.example.test", "a..example.test", "a_b.example.test", "a.example.test/x"} {
		if publicationHostPattern.MatchString(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	if !publicationHostPattern.MatchString("phish-1.sub.example.test") {
		t.Error("a normal host refused")
	}
}

func TestPublicationBlockMailsActiveTeamCreatorAndAdminsOnce(t *testing.T) {
	store := testDB(t)
	ctx := context.Background()
	x := fmt.Sprint(time.Now().UnixNano())
	actor := "operator_" + uuid.NewString()
	team, host := "block-team-"+x, "block-team-"+x+".example.test"
	creator, owner, admin, billing, member, suspended, removed := "block_creator_"+x, "block_owner_"+x, "block_admin_"+x, "block_billing_"+x, "block_member_"+x, "block_suspended_"+x, "block_removed_"+x
	endpoint, machine, tunnel := "end_"+x, "machine_"+x, "tunnel_"+x
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.operator_accounts(id,email,password_hash,status,role) VALUES($1,$1||'@test.invalid','x','active','operations')`, actor)
	for _, account := range []string{creator, owner, admin, billing, member, suspended, removed} {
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
	}{{creator, "member", true}, {owner, "member", true}, {admin, "admin", true}, {billing, "billing", true}, {member, "member", true}, {suspended, "admin", true}, {removed, "admin", false}} {
		exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,$3,$4)`, team, membership.account, membership.role, membership.active)
	}
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root) VALUES($1,$2,$3,'linux','amd64','/workspace')`, machine, creator, "env_"+x)
	exec(`INSERT INTO paperboat.tunnels(id,account_id,owner_team_id,name,access_mode,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,$3,'blocked','public',$4,$5,$6,$2)`, tunnel, creator, team, testutil.EndpointID(tunnel), "https://"+testutil.EndpointLabel(testutil.EndpointID(tunnel))+".example.test", machine)
	exec(`INSERT INTO paperboat.endpoints(id,kind,account_id,owner_team_id,agent_machine_id,access_mode,lifetime,tunnel_id) VALUES($1,'tunnel',$2,$3,$4,'public','persistent',$5)`, endpoint, creator, team, machine, tunnel)
	exec(`INSERT INTO paperboat.endpoint_routes(id,endpoint_id,hostname,protocol) VALUES('route_'||$1,$2,$3,'http')`, x, endpoint, host)
	t.Cleanup(func() {
		bg := context.Background()
		for _, query := range []struct {
			q    string
			args []any
		}{
			{`DELETE FROM paperboat.transactional_mail_outbox WHERE mail_id LIKE $1`, []any{"publication-blocked:" + host + ":%"}},
			{`DELETE FROM paperboat.operator_actions WHERE actor_user_id=$1 AND idempotency_key LIKE $2`, []any{actor, "block-team%" + x}},
			{`DELETE FROM paperboat.publication_blocks WHERE hostname=$1`, []any{host}},
			{`DELETE FROM paperboat.endpoint_routes WHERE endpoint_id=$1`, []any{endpoint}},
			{`DELETE FROM paperboat.endpoints WHERE id=$1`, []any{endpoint}},
			{`DELETE FROM paperboat.tunnels WHERE id=$1`, []any{tunnel}},
			{`DELETE FROM paperboat.user_machines WHERE id=$1`, []any{machine}},
			{`DELETE FROM paperboat.team_members WHERE team_id=$1`, []any{team}},
			{`DELETE FROM paperboat.teams WHERE team_id=$1`, []any{team}},
			{`DELETE FROM paperboat.users WHERE id=ANY($1::text[])`, []any{[]string{creator, owner, admin, billing, member, suspended, removed}}},
			{`DELETE FROM paperboat.operator_accounts WHERE id=$1`, []any{actor}},
		} {
			if _, err := store.SQL().ExecContext(bg, query.q, query.args...); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	s := NewService(store)
	s.ConfigureMail(config.TransactionalMail{SupportEmail: "contact@mail.example.test"})
	t.Cleanup(mailtest.On(t, store))
	for _, key := range []string{"block-team-first-" + x, "block-team-retry-" + x} {
		if _, err := s.Execute(ctx, actor, key, "publication_block", host, "phishing", Input{Revision: 1}); err != nil {
			t.Fatal(err)
		}
	}
	for account, want := range map[string]int{creator: 1, owner: 1, admin: 1, billing: 0, member: 0, suspended: 0, removed: 0} {
		var got int
		mailID := "publication-blocked:" + host + ":1:" + account
		if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE mail_id=$1`, mailID).Scan(&got); err != nil || got != want {
			t.Errorf("publication mail to %s = %d, want %d: %v", account, got, want, err)
		}
	}
	for _, account := range []string{creator, admin} {
		var body string
		mailID := "publication-blocked:" + host + ":1:" + account
		if err := store.SQL().QueryRowContext(ctx, `SELECT payload->>'html' FROM paperboat.transactional_mail_outbox WHERE mail_id=$1`, mailID).Scan(&body); err != nil || !strings.Contains(body, "you created this address or you are an owner or admin") {
			t.Errorf("team-address mail why for %s = %q, %v", account, body, err)
		}
	}
}

func TestPublicationBlockWithOwnAccountsIgnoresReportID(t *testing.T) {
	store := testDB(t)
	ctx := context.Background()
	x := fmt.Sprint(time.Now().UnixNano())
	actor, host := "operator_"+uuid.NewString(), "own-block-"+x+".example.test"
	report := "abuse_00000000-0000-4000-8000-" + fmt.Sprintf("%012d", time.Now().UnixNano()%1e12)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.operator_accounts(id,email,password_hash,status,role) VALUES($1,$1||'@test.invalid','unused test login','active','operations')`, actor)
	exec(`INSERT INTO paperboat.abuse_reports(id,hostname,url,reason) VALUES($1,$2,'https://'||$2,'phishing')`, report, host)
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.abuse_reports WHERE id=$1`, report)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.publication_blocks WHERE hostname=$1`, host)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.operator_actions WHERE actor_user_id=$1`, actor)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.operator_accounts WHERE id=$1`, actor)
	})
	s := NewService(store)
	s.UseOwnAccounts(nil)
	if _, err := s.Execute(ctx, actor, "own-block-"+x, "publication_block", host, "Manual block", Input{Revision: 1, ReportID: report}); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := store.SQL().QueryRowContext(ctx, `SELECT status FROM paperboat.abuse_reports WHERE id=$1`, report).Scan(&status); err != nil || status != "open" {
		t.Fatalf("report status=%q err=%v, want open", status, err)
	}
	var targets string
	if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(targets::text,'') FROM paperboat.audit_events WHERE event_type='hostname.blocked' AND resource_id=$1 AND actor_user_id=$2`, host, actor).Scan(&targets); err != nil || strings.Contains(targets, report) {
		t.Fatalf("audit targets=%q err=%v, must not reference %s", targets, err, report)
	}
}
