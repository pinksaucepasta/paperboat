package operator

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

func TestParseFilterRefusesUnknownKeysAndControlCharacters(t *testing.T) {
	if _, err := parseFilter("q=a&evil=1", "q"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown key err=%v", err)
	}
	if _, err := parseFilter("q=a%0Ab", "q"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("control character err=%v", err)
	}
	if _, err := parseFilter("q="+strings.Repeat("x", 129), "q"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("long value err=%v", err)
	}
	if f, err := parseFilter("q=+a+", "q"); err != nil || f["q"] != "a" {
		t.Fatalf("trim f=%v err=%v", f, err)
	}
	if got := contains(`50%_\`); got != `%50\%\_\\%` {
		t.Fatalf("contains escaped wrongly: %q", got)
	}
}

func TestAdminListsSearchTotalsAndAuditSearch(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() }) // registered first, so it runs after the cleanups that use the store
	ctx := context.Background()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	suffix := strings.ReplaceAll(time.Now().UTC().Format("150405.000000000"), ".", "")
	actorID, activeID, bannedID := "usr_adm_op_"+suffix, "usr_adm_a_"+suffix, "usr_adm_b_"+suffix
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO operator_accounts(id,email,password_hash,status,role) VALUES($1,$2,'unused test login','active','admin')`, actorID, actorID+"@example.test")
	exec(`INSERT INTO users(id,workos_subject,primary_email,display_name,status,role) VALUES($1,$1,$2,'Adm Active','active','user'),($3,$3,$4,'Adm Banned','suspended','user')`, activeID, activeID+"@example.test", bannedID, bannedID+"@example.test")
	exec(`INSERT INTO user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,alias) VALUES($1,$2,$1,'linux','amd64','/workspace','offline','released','adm-box'),($3,$2,$3,'darwin','arm64','/workspace','offline','released','adm-mac')`, "host-adm-l-"+suffix, activeID, "host-adm-m-"+suffix)
	exec(`INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id) VALUES($1,$2,'admin','tunnel.paused','adm_resource',$3),($4,$2,'admin','tunnel.resumed','adm_resource',$3)`, "aud_adm_1_"+suffix, actorID, suffix, "aud_adm_2_"+suffix)
	t.Cleanup(func() {
		bg := context.Background()
		store.Pool().Exec(bg, `DELETE FROM user_machines WHERE user_id=$1`, activeID)
		store.Pool().Exec(bg, `DELETE FROM users WHERE id IN($1,$2)`, activeID, bannedID)
		store.Pool().Exec(bg, `DELETE FROM operator_accounts WHERE id=$1`, actorID)
	})
	service := NewService(store)
	actor := auth.User{ID: actorID, Role: auth.Role("admin")}
	filter := func(kv ...string) string {
		v := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		return v.Encode()
	}

	// The overview takes no target: an empty one is valid (it was refused by the generic target check).
	before, err := service.StatusCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO transactional_mail_outbox(mail_id,payload,state) VALUES($1,'{}','failed')`, "mail_adm_"+suffix)
	t.Cleanup(func() {
		store.Pool().Exec(context.Background(), `DELETE FROM transactional_mail_outbox WHERE mail_id=$1`, "mail_adm_"+suffix)
	})
	exec(`INSERT INTO dns_records(id,zone,name,type,value,owner_id,generation,kept_at) VALUES($1,'example.test',$1||'.example.test','TXT','v','acme_challenge',1,now())`, "dns-adm-"+suffix)
	t.Cleanup(func() {
		store.Pool().Exec(context.Background(), `DELETE FROM dns_records WHERE id=$1`, "dns-adm-"+suffix)
	})
	// Region adm-ports has 70% of its numbers taken, with one released today (still held) and one long ago; a self-hoster's pool is not ours to watch.
	t.Cleanup(func() {
		store.Pool().Exec(context.Background(), `DELETE FROM tunnel_public_ports WHERE tunnel_id='tun_adm_ports'`)
	})
	exec(`INSERT INTO tunnel_public_ports(port,pool,tunnel_id,owner,released_at)
SELECT 10000+n,p,'tun_adm_ports','account:adm',CASE n WHEN 34999 THEN now() WHEN 35000 THEN now()-interval '2 days' END FROM generate_series(0,35000) n, unnest(ARRAY['adm-ports','account:adm-ports']) p`)
	after, err := service.StatusCounts(ctx)
	if _, own := after["ports:account:adm-ports"]; err != nil || own || after["ports:adm-ports"] != 70 || after["unsent_mail"] != before["unsent_mail"]+1 || after["dns_records_kept"] != before["dns_records_kept"]+1 {
		t.Fatalf("stuck work before=%v after=%v err=%v", before, after, err)
	}
	v, err := service.Read(ctx, actor, "accounts", filter("q", "usr_adm_"+"%"+suffix[:3]), "", 10)
	if err != nil || v.(AccountPage).Total != 0 {
		t.Fatalf("percent in q must be literal: %+v err=%v", v, err)
	}
	v, err = service.Read(ctx, actor, "accounts", filter("q", "_adm_"+"a_"+suffix), "", 10)
	if err != nil || v.(AccountPage).Total != 1 || v.(AccountPage).Accounts[0].ID != activeID {
		t.Fatalf("search by id: %+v err=%v", v, err)
	}
	if v, err = service.Read(ctx, actor, "accounts", filter("q", "usr_adm_", "state", "password_only"), "", 10); err != nil || v.(AccountPage).Total != 0 {
		t.Fatalf("nobody here has a password: %+v err=%v", v, err)
	}
	v, err = service.Read(ctx, actor, "accounts", filter("q", "usr_adm_", "state", "banned"), "", 10)
	if err != nil || len(v.(AccountPage).Accounts) < 1 {
		t.Fatalf("status filter: %+v err=%v", v, err)
	}
	for _, a := range v.(AccountPage).Accounts {
		if a.Status != "suspended" {
			t.Fatalf("status filter leaked %+v", a)
		}
	}
	if _, err := service.Read(ctx, actor, "accounts", filter("state", "weird"), "", 10); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad status err=%v", err)
	}

	// real total with a one-row page: total stays the full match count and a next cursor exists.
	v, err = service.Read(ctx, actor, "machines", filter("q", activeID), "", 1)
	m := v.(MachinePage)
	if err != nil || m.Total != 2 || len(m.Machines) != 1 || m.NextAfter == "" {
		t.Fatalf("machines page: %+v err=%v", m, err)
	}
	if v, err = service.Read(ctx, actor, "machines", filter("account", activeID), "", 10); err != nil || v.(MachinePage).Total != 2 {
		t.Fatalf("exact owner filter: %+v err=%v", v, err)
	}
	if v, err = service.Read(ctx, actor, "machines", filter("account", activeID[:len(activeID)-1]), "", 10); err != nil || v.(MachinePage).Total != 0 {
		t.Fatalf("an account filter is exact, not a prefix: %+v err=%v", v, err)
	}
	v, err = service.Read(ctx, actor, "machines", filter("q", activeID, "platform", "darwin"), "", 10)
	if err != nil || v.(MachinePage).Total != 1 || v.(MachinePage).Machines[0].Alias != "adm-mac" || v.(MachinePage).Machines[0].Owner.ID != activeID {
		t.Fatalf("machines platform filter: %+v err=%v", v, err)
	}
	machine, err := service.Read(ctx, actor, "machine", "host-adm-l-"+suffix, "", 1)
	if err != nil || machine.(MachineRecord).Alias != "adm-box" || machine.(MachineRecord).Ready || machine.(MachineRecord).LastSeenAt != nil {
		t.Fatalf("machine detail: %+v err=%v", machine, err)
	}
	if _, err := service.Read(ctx, actor, "machine", "host-adm-missing-"+suffix, "", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing machine err=%v", err)
	}

	// The audit log: what this operator did, newest first, the cursor continues, and what it refuses.
	audited := func(target, after string) AuditPage {
		t.Helper()
		v, err := service.Read(ctx, actor, "audit", target, after, 1)
		if err != nil {
			t.Fatal(err)
		}
		return v.(AuditPage)
	}
	page := audited(filter("by", "staff", "about", suffix), "")
	if len(page.Events) != 1 || page.Events[0].Action != "tunnel.resumed" || page.Events[0].Actor.ID != actorID || page.NextAfter == "" {
		t.Fatalf("audit page 1: %+v", page)
	}
	if next := audited(filter("by", "staff", "about", suffix), page.NextAfter); len(next.Events) != 1 || next.Events[0].Action != "tunnel.paused" || next.NextAfter != "" {
		t.Fatalf("audit page 2: %+v", next)
	}
	for _, target := range []string{filter("actor", actorID, "action", "tunnel.paused"), filter("actor", actorID+"@example.test", "action", "tunnel.paused,member"), filter("about", actorID, "action", "tunnel.paused", "result", "success"),
		filter("about", actorID+"@example.test", "action", "tunnel.paused")} {
		if got := audited(target, ""); len(got.Events) != 1 || got.Events[0].Action != "tunnel.paused" {
			t.Fatalf("%s: %+v", target, got)
		}
	}
	// A word of the sentence the log shows finds the event too.
	if got := audited(filter("actor", actorID, "about", audit.Describe("tunnel.paused").Phrase), ""); len(got.Events) != 1 || got.Events[0].Action != "tunnel.paused" {
		t.Fatalf("a search by what happened: %+v", got)
	}
	if got := audited(filter("actor", actorID, "since", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)), ""); len(got.Events) != 0 {
		t.Fatalf("since filter: %+v", got)
	}
	for _, bad := range [][2]string{{filter("since", "yesterday"), ""}, {filter("by", "me"), ""}, {filter("action", "nothing.like_it"), ""}, {"", "not-a-number"}} {
		if _, err := service.Read(ctx, actor, "audit", bad[0], bad[1], 5); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%v: %v, want ErrInvalid", bad, err)
		}
	}

	// An operator's live sessions are paged by id; revoked and expired ones are not counted.
	t.Cleanup(func() {
		store.Pool().Exec(context.Background(), `DELETE FROM operator_sessions WHERE operator_id=$1`, actorID)
	})
	for i, state := range []string{"live", "live", "live", "revoked", "expired"} {
		exec(`INSERT INTO operator_sessions(token_hash,operator_id,csrf_hash,created_at,expires_at,revoked_at) VALUES(decode(repeat($1,32),'hex'),$2,decode(repeat('00',32),'hex'),now()+$4*interval '1 second',CASE WHEN $3='expired' THEN now()-interval '1 hour' ELSE now()+interval '1 hour' END,CASE WHEN $3='revoked' THEN now() END)`, fmt.Sprintf("%02x", i+1), actorID, state, i)
	}
	sessions, err := service.Read(ctx, actor, "operator_sessions", actorID, "", 2)
	if err != nil {
		t.Fatal(err)
	}
	got := sessions.(OperatorSessions)
	if got.Total != 3 || len(got.Sessions) != 2 || got.Sessions[0].ID != strings.Repeat("03", 32) || got.NextAfter == "" {
		t.Fatalf("first session page = %+v", got)
	}
	rest, err := service.Read(ctx, actor, "operator_sessions", actorID, got.NextAfter, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := rest.(OperatorSessions); len(got.Sessions) != 1 || got.Sessions[0].ID != strings.Repeat("01", 32) || got.NextAfter != "" {
		t.Fatalf("second session page = %+v", got)
	}

	// A team's members are paged with the team: a total, a page and the cursor to the next one.
	teamID := "team_adm_" + suffix
	exec(`INSERT INTO teams(team_id,owner_account,generation) VALUES($1,$2,1)`, teamID, activeID)
	exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active,joined_at) VALUES($1,$2,1,'admin',true,now()-interval '1 day'),($1,$3,1,'member',true,now())`, teamID, activeID, bannedID)
	t.Cleanup(func() {
		store.Pool().Exec(context.Background(), `DELETE FROM team_members WHERE team_id=$1`, teamID)
		store.Pool().Exec(context.Background(), `DELETE FROM teams WHERE team_id=$1`, teamID)
	})
	first, err := service.Read(ctx, actor, "team_members", teamID, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	members := first.(TeamMemberPage)
	if members.Total != 2 || len(members.Members) != 1 || members.Members[0].ID != bannedID || members.NextAfter == "" {
		t.Fatalf("first member page = %+v", members)
	}
	second, err := service.Read(ctx, actor, "team_members", teamID, members.NextAfter, 1)
	if err != nil {
		t.Fatal(err)
	}
	if members := second.(TeamMemberPage); members.Total != 2 || len(members.Members) != 1 || members.Members[0].Role != "owner" || members.NextAfter != "" {
		t.Fatalf("second member page = %+v", members)
	}
}

func TestMachinesAndAuditSearchRoles(t *testing.T) {
	for _, c := range []struct {
		role auth.Role
		kind string
		want bool
	}{
		{"support", "machines", true}, {"operations", "machines", true}, {"billing", "machine", true},
		{"support", "audit", false}, {"operations", "audit", false}, {"admin", "audit", true},
	} {
		if got := allowed(c.role, c.kind); got != c.want {
			t.Errorf("allowed(%s,%s)=%v want %v", c.role, c.kind, got, c.want)
		}
	}
}
