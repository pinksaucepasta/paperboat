package operator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// customerTest runs f in a transaction that is never kept, without triggers and foreign keys: the fixtures are rows of many
// tables, and the big ones a hundred thousand of them.
func customerTest(t *testing.T, f func(ctx context.Context, tx *db.Tx, s *Service, exec func(string, ...any), read func(auth.Role, string, string, string, int) any)) {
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
	t.Cleanup(func() { go store.Close() }) // it waits for the transaction a failed fixture left open
	if err := db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	s, rollback := NewService(store), errors.New("the fixtures are not kept")
	err = store.InTx(t.Context(), func(ctx context.Context, tx *db.Tx) error {
		exec := func(q string, args ...any) {
			t.Helper()
			if _, err := tx.Exec(ctx, q, args...); err != nil {
				t.Fatalf("%v\n%.300s", err, q)
			}
		}
		exec(`SET LOCAL session_replication_role = replica`)
		f(ctx, tx, s, exec, func(role auth.Role, kind, target, after string, limit int) any {
			t.Helper()
			v, err := s.readTx(ctx, tx, role, kind, target, after, limit)
			if err != nil {
				t.Fatalf("%s %q: %v", kind, target, err)
			}
			return v
		})
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
}

// One customer with a plan, a team, a machine, a tunnel, sign-ins, an error and an abuse report: every page of the panel
// finds them by name, and a search by anything staff may have in hand.
func TestCustomerRecordsAndSearchOnPostgres(t *testing.T) {
	customerTest(t, func(ctx context.Context, tx *db.Tx, s *Service, exec func(string, ...any), read func(auth.Role, string, string, string, int) any) {
		x := fmt.Sprint(time.Now().UnixNano())
		ann, bob, team, box, tunnel, host := "usr_ann_"+x, "usr_bob_"+x, "team_"+x, "host_ann_"+x, "tun_"+x, "shop-"+x+".example.test"
		reference := "support_00000000-0000-4000-8000-" + x[len(x)-12:]
		exec(`INSERT INTO users(id,workos_subject,primary_email,display_name,status,created_at) VALUES($1,$1,$1||'@example.test','Ann','active',now()-interval '9 days'),($2,$2,$2||'@example.test','','active',now()-interval '8 days')`, ann, bob)
		exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,'deleted:'||$1,'deleted')`, "usr_gone_"+x)
		exec(`INSERT INTO billing_workspaces(id,user_id,state,product_code,period_start,period_end,provider_customer_id,quantity) VALUES('personal:'||$1::text,$1,'active','pro-monthly',now()-interval '1 day',now()+interval '1 day','cus_'||$2::text,1)`, ann, x)
		exec(`INSERT INTO teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'Shop '||$3::text)`, team, ann, x)
		exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active,joined_at) VALUES($1,$2,1,'admin',true,now()-interval '2 days'),($1,$3,1,'member',true,now())`, team, ann, bob)
		exec(`INSERT INTO user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,alias,online,last_seen_at,reporter_version,deleted_at) VALUES
 ($1,$2,$1,'linux','amd64','/w','online','occupied','box',true,'9999-12-31','2098.1.1.1',NULL),($1||'b',$2,$1||'b','darwin','arm64','/w','offline','occupied','mac',false,now()-interval '3 days','2098.1.1.1',NULL),
 ($1||'c',$2,$1||'c','linux','amd64','/w','revoked','released','old',false,now(),'2098.1.1.1',now())`, box, ann)
		exec(`UPDATE user_machines SET revoked_at=now() WHERE id=$1||'c'`, box)
		// A machine Ann enrolled for the team is the team's: it is on the team's page, not on hers.
		exec(`INSERT INTO user_machines(id,user_id,owner_team_id,environment_id,platform,architecture,workspace_root,state,seat_state,alias,last_seen_at,reporter_version) VALUES($1||'t',$2,$3,$1||'t','linux','amd64','/w','offline','occupied','shared',now()-interval '4 days','2098.1.1.1')`, box, ann, team)
		exec(`INSERT INTO tunnels(id,account_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,'shop',$3,'https://'||$4::text,$5,$2)`, tunnel, ann, testutil.EndpointID(x), host, box)
		exec(`INSERT INTO endpoints(id,kind,account_id,agent_machine_id,access_mode,lifetime,tunnel_id) VALUES($1,'tunnel',$2,$3,'public','persistent',$1)`, tunnel, ann, box)
		exec(`INSERT INTO endpoint_routes(id,endpoint_id,hostname,protocol) VALUES($1||'r',$1,$2,'http')`, tunnel, host)
		exec(`INSERT INTO publication_blocks(hostname,blocked,reason,account_id) VALUES($1,true,'phishing',$2)`, host, ann)
		exec(`INSERT INTO abuse_reports(id,hostname,url,reason) VALUES('abuse_'||gen_random_uuid(),$1,'https://'||$1,'phishing')`, host)
		exec(`INSERT INTO sessions(id,user_id,session_hash,csrf_hash,expires_at,updated_at) VALUES('ses_'||$2::text,$1,'h'||$2::text,'c',now()+interval '1 day',now()-interval '1 hour')`, ann, x)
		exec(`INSERT INTO cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at,last_used_at) VALUES('cli_'||$2::text,$1,'pb','Work laptop','cli','linux','{}','active',now()-interval '2 days',now(),now()-interval '1 day')`, ann, x)
		exec(`INSERT INTO cli_refresh_tokens(token_hash,cli_client_session_id,state,expires_at,created_at) VALUES('r'||$1::text,'cli_'||$1::text,'active',now()+interval '1 day',now())`, x)
		exec(`INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,client_ip) VALUES('aud_'||$2::text,$1,'user','user.signed_in','user',$1,'203.0.113.77')`, ann, x)
		exec(`INSERT INTO support_report_groups(owner_id,fingerprint,component,operation,stage,code,cause,error_type,http_status,outcome,source_file,source_function,source_line,severity,errno,first_seen,last_seen,occurrences,expires_at)
 VALUES($1,'f','paperboat-server','tunnel_create','save','no_region','','',503,'failed','','',0,'error',0,now(),now(),2,now()+interval '1 day')`, ann)
		exec(`INSERT INTO support_report_occurrences(id,owner_id,support_reference,fingerprint,request_id,correlation_id,release,created_at,expires_at,sentry_event_id,reporting)
 SELECT 'occ_'||$2::text||g,$1,$3,'f','','','r1',now()-g*interval '1 minute',now()+interval '1 day','','disabled' FROM generate_series(1,2) g`, ann, x, reference)

		accounts := read("support", "accounts", "q="+x, "", 1).(AccountPage)
		if accounts.Count() != 2 || len(accounts.Items) != 1 || accounts.Items[0].ID != bob || accounts.Items[0].Plan != "" || accounts.NextCursor == "" {
			t.Fatalf("newest account first, the deleted one hidden: %+v", accounts)
		}
		rest := read("support", "accounts", "q="+x, accounts.NextCursor, 1).(AccountPage)
		if len(rest.Items) != 1 || rest.NextCursor != "" {
			t.Fatalf("second page: %+v", rest)
		}
		if a := rest.Items[0]; a.ID != ann || a.Plan != "pro-monthly" || a.Machines != 2 || time.Since(a.LastSeenAt) < 59*time.Minute || time.Since(a.LastSeenAt) > 61*time.Minute {
			t.Fatalf("the account's line: %+v", a)
		}
		if got := read("support", "accounts", "state=deleted&q="+x, "", 5).(AccountPage); got.Count() != 1 || got.Items[0].Status != "deleted" {
			t.Fatalf("deleted accounts: %+v", got)
		}
		if got := read("support", "accounts", "plan=pro&q="+x, "", 5).(AccountPage); got.Count() != 1 || got.Items[0].ID != ann {
			t.Fatalf("paying accounts: %+v", got)
		}
		record := read("support", "account", ann, "", 1).(AccountRecord)
		if record.Billing == nil || record.Billing.ProviderCustomerID != "cus_"+x || len(record.Teams) != 1 || record.Teams[0].Role != "owner" || record.OpenAbuseReports != 1 {
			t.Fatalf("the account's page: %+v", record)
		}
		if got := read("support", "account", bob, "", 1).(AccountRecord); got.Billing != nil || got.OpenAbuseReports != 0 || got.Teams[0].Role != "member" {
			t.Fatalf("a free account's page: %+v", got)
		}
		sessions := read("admin", "account_sessions", ann, "", 5).(SessionPage)
		if len(sessions.Items) != 2 || sessions.Items[0].Kind != "browser" || sessions.Items[1].Kind != "cli" || sessions.Items[1].Name != "Work laptop" {
			t.Fatalf("sign-ins: %+v", sessions)
		}
		teams := read("support", "teams", "q=Shop "+x, "", 5).(TeamPage)
		if teams.Count() != 1 || teams.Items[0].Owner.ID != ann || teams.Items[0].Members != 2 {
			t.Fatalf("teams: %+v", teams)
		}
		if got := read("support", "team", team, "", 1).(TeamRecord); got.Name != "Shop "+x || got.Owner.Name != "Ann" {
			t.Fatalf("the team's page: %+v", got)
		}
		machines := read("support", "machines", "account="+ann, "", 5).(MachinePage)
		if machines.Count() != 2 || machines.Items[0].Alias != "box" || !machines.Items[0].Ready || time.Since(*machines.Items[0].LastSeenAt) > time.Hour || machines.Items[1].Ready || machines.Items[0].Owner.Email == "" {
			t.Fatalf("machines, online first, the removed one hidden: %+v", machines)
		}
		if got := read("support", "machines", "team="+team, "", 5).(MachinePage); got.Count() != 1 || got.Items[0].Alias != "shared" {
			t.Fatalf("the team's machines: %+v", got)
		}
		for state, want := range map[string]string{"online": "box", "offline": "mac", "removed": "old"} {
			if got := read("support", "machines", "account="+ann+"&state="+state, "", 5).(MachinePage); got.Count() != 1 || got.Items[0].Alias != want {
				t.Fatalf("%s machines: %+v", state, got)
			}
		}
		exec(`UPDATE client_update_policy SET minimum_version='2098.2.1.1',enforce_at=NULL WHERE component='pb'`)
		if got := read("support", "machine", box, "", 1).(MachineRecord); !got.TooOld || got.Version != "2098.1.1.1" {
			t.Fatalf("a machine below the oldest allowed version: %+v", got)
		}
		for _, filter := range []string{"account=" + ann, "machine=" + box} {
			if got := read("operations", "tunnels", filter, "", 5).(TunnelPage); got.Count() != 1 || got.Items[0].Address != host || !got.Items[0].Blocked || got.Items[0].MachineName != "box" {
				t.Fatalf("tunnels by %s: %+v", filter, got)
			}
		}
		errorsShown := read("support", "support_references", "account="+ann, "", 5).(SupportReferencePage)
		if errorsShown.Count() != 1 || errorsShown.Items[0].Reference != reference || errorsShown.Items[0].Reports != 2 || errorsShown.Items[0].Code != "no_region" {
			t.Fatalf("errors the account was shown: %+v", errorsShown)
		}
		// The same request failed for nobody known, Ann saw another error five minutes earlier, and one an hour earlier.
		exec(`INSERT INTO support_report_groups(owner_id,fingerprint,component,operation,stage,code,cause,error_type,http_status,outcome,source_file,source_function,source_line,severity,errno,first_seen,last_seen,occurrences,expires_at)
 SELECT '','f'||$1::text,component,operation,stage,code,cause,error_type,http_status,outcome,source_file,source_function,source_line,severity,errno,first_seen,last_seen,1,expires_at FROM support_report_groups WHERE owner_id=$2`, x, ann)
		requestID := "request_" + x
		exec(`UPDATE support_report_occurrences SET request_id=$1 WHERE id='occ_'||$2::text||'1'`, requestID, x)
		other := func(n string) string { return "support_00000000-0000-4000-9" + n + "-" + x[len(x)-12:] }
		for _, o := range []struct {
			n, owner, group, request string
			minutes                  int
		}{{"001", "", "f" + x, requestID, 90}, {"002", ann, "f", "", 6}, {"003", ann, "f", "", 60}} {
			exec(`INSERT INTO support_report_occurrences(id,owner_id,support_reference,fingerprint,request_id,correlation_id,release,created_at,expires_at,sentry_event_id,reporting)
 VALUES('occ_'||$1::text,$2,$3,$4,$5,'','r1',now()-$6*interval '1 minute',now()+interval '1 day','','disabled')`, x+o.n, o.owner, other(o.n), o.group, o.request, o.minutes)
		}
		shown := func(filter string) string {
			t.Helper()
			var got []string
			for _, r := range read("support", "support_references", filter, "", 50).(SupportReferencePage).Items {
				got = append(got, r.Reference+" "+r.Owner.Name)
			}
			return strings.Join(got, ",")
		}
		for filter, want := range map[string]string{
			"q=" + reference: reference + " Ann", "q=" + requestID: reference + " Ann," + other("001") + " ", "q=request_nobody": "",
			"related=" + reference: other("002") + " Ann," + other("003") + " Ann," + other("001") + " ", "account=" + ann: reference + " Ann",
		} {
			if got := shown(filter); got != want {
				t.Fatalf("errors by %s: %s, want %s", filter, got, want)
			}
		}
		exec(`UPDATE support_report_groups SET outcome='rejected' WHERE owner_id=$1`, ann)
		exec(`UPDATE support_report_groups SET outcome='failed' WHERE owner_id='' AND fingerprint='f'||$1::text`, x)
		if got := shown("failures=1"); got != other("001")+" " {
			t.Fatalf("failures without refusals: %s, want %s", got, other("001")+" ")
		}
		if got := shown(""); got != reference+" Ann" {
			t.Fatalf("everyone's errors grouped: %s, want %s", got, reference+" Ann")
		}

		find := func(role auth.Role, q string) string {
			t.Helper()
			var got []string
			for _, f := range read(role, "search", "q="+q, "", 5).(SearchResult).Results {
				got = append(got, f.Kind+":"+f.ID+strings.Repeat(" on "+f.MachineID, min(1, len(f.MachineID))))
			}
			return strings.Join(got, " ")
		}
		for q, want := range map[string]string{
			ann + "@example.test": "user:" + ann, "cus_" + x: "user:" + ann, team: "team:" + team, box: "machine:" + box,
			host: "tunnel:" + tunnel + " on " + box, "https://" + host + "/cart": "tunnel:" + tunnel + " on " + box, reference: "support_reference:" + reference, "203.0.113.77": "user:" + ann,
			requestID: "support_reference:" + reference + " support_reference:" + other("001"),
		} {
			if got := find("admin", q); got != want {
				t.Errorf("search %q found %q, want %q", q, got, want)
			}
		}
		if got := find("operations", ann+"@example.test") + find("support", host) + find("support", "203.0.113.77"); got != "" {
			t.Errorf("a role found what it may not open: %q", got)
		}
		if got := find("admin", "a"); got != "" {
			t.Errorf("one letter searched: %q", got)
		}
	})
}

// With 100,000 users and machines a list reads whole only the table it lists, to count it: what each row says about its plan,
// machines and sign-ins is looked up for the rows of the page.
func TestCustomerListsWithAHundredThousandCustomersOnPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("seeds 100,000 customers")
	}
	customerTest(t, func(ctx context.Context, tx *db.Tx, s *Service, exec func(string, ...any), read func(auth.Role, string, string, string, int) any) {
		const n = 100_000
		exec(`INSERT INTO users(id,workos_subject,primary_email,display_name,status,created_at) SELECT 'usr_big_'||g,'usr_big_'||g,'person'||g||'@example.test','Person '||g,'active',now()-g*interval '1 minute' FROM generate_series(1,$1::int) g`, n)
		exec(`INSERT INTO user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,alias,last_seen_at,reporter_version)
 SELECT 'host_big_'||g,'usr_big_'||(g%20000+1),'host_big_'||g,'linux','amd64','/w','offline','occupied','machine-'||g,now()-g*interval '1 minute','2098.1.1.1' FROM generate_series(1,$1::int) g`, n)
		exec(`INSERT INTO sessions(id,user_id,session_hash,csrf_hash,expires_at) SELECT 'ses_big_'||g,'usr_big_'||g,'big'||g,'c',now()+interval '1 day' FROM generate_series(1,$1::int) g`, n)
		exec(`INSERT INTO cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) SELECT 'cli_big_'||g,'usr_big_'||g,'pb','pb','cli','linux','{}','active',now(),now() FROM generate_series(1,$1::int) g`, n)
		exec(`INSERT INTO billing_workspaces(id,user_id,state,product_code,period_start,period_end,quantity) SELECT 'personal:usr_big_'||g,'usr_big_'||g,'active','pro-monthly',now()-interval '1 day',now()+interval '1 day',1 FROM generate_series(1,$1::int,10) g`, n)
		exec(`INSERT INTO teams(team_id,owner_account,generation,display_name,created_at) SELECT 'team_big_'||g,'usr_big_'||g,1,'Team '||g,now()-g*interval '1 minute' FROM generate_series(1,$1::int,5) g`, n)
		exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) SELECT 'team_big_'||(g-(g-1)%5),'usr_big_'||g,1,'member',true FROM generate_series(1,$1::int) g`, n)
		for _, table := range []string{"users", "user_machines", "sessions", "cli_client_sessions", "billing_workspaces", "teams", "team_members"} {
			exec(`ANALYZE ` + table)
		}
		scanned := func() map[string]int64 {
			rows, err := tx.Query(ctx, `SELECT relname::text,coalesce(seq_tup_read,0) FROM pg_stat_xact_all_tables WHERE schemaname='paperboat'`)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			out := map[string]int64{}
			for rows.Next() {
				var name string
				var read int64
				if err := rows.Scan(&name, &read); err != nil {
					t.Fatal(err)
				}
				out[name] = read
			}
			return out
		}
		for _, c := range []struct {
			role         auth.Role
			kind, target string
			whole        string // the tables it may read whole
		}{
			{"support", "accounts", "", "users"},
			{"support", "accounts", "q=person99999", "users"},
			{"support", "accounts", "plan=pro", "users billing_workspaces"},
			{"support", "teams", "", "teams users"},
			{"support", "teams", "q=Team 99996", "teams users"},
			{"support", "machines", "", "user_machines"},
			{"support", "machines", "account=usr_big_1", ""},
			{"support", "machines", "q=machine-99999", "user_machines users teams"},
			{"support", "account", "usr_big_1", ""},
			{"support", "team", "team_big_1", ""},
			{"admin", "account_sessions", "usr_big_1", ""},
			{"admin", "search", "q=person99999@example.test", "users teams user_machines"},
		} {
			before, start := scanned(), time.Now()
			read(c.role, c.kind, c.target, "", 50)
			took := time.Since(start)
			t.Logf("%-17s %-32s %6.1f ms", c.kind, c.target, float64(took.Microseconds())/1000)
			if took > 2*time.Second {
				t.Errorf("%s %q took %s", c.kind, c.target, took)
			}
			for table, rows := range scanned() {
				if rows -= before[table]; rows > 5000 && !strings.Contains(" "+c.whole+" ", " "+table+" ") {
					t.Errorf("%s %q read %d rows of %s one after the other", c.kind, c.target, rows, table)
				}
			}
		}
		page := read("support", "accounts", "", "", 100).(AccountPage)
		if !page.TotalCapped && int64(page.Count()) < int64(n) || page.NextCursor == "" {
			t.Fatalf("total=%d next=%q", page.Count(), page.NextCursor)
		}
	})
}

func TestSupportErrorGroupsOnPostgres(t *testing.T) {
	customerTest(t, func(ctx context.Context, tx *db.Tx, s *Service, exec func(string, ...any), read func(auth.Role, string, string, string, int) any) {
		x := fmt.Sprint(time.Now().UnixNano())
		tail := x[len(x)-12:]
		ann, bob, cal := "usr_g_ann_"+x, "usr_g_bob_"+x, "usr_g_cal_"+x
		ref := func(n string) string { return "support_00000000-0000-4000-8" + n + "-" + tail }
		exec(`INSERT INTO users(id,workos_subject,primary_email,display_name,status) VALUES($1,$1,$1||'@example.test','Ann','active'),($2,$2,$2||'@example.test','Bob','active'),($3,$3,$3||'@example.test','Cal','active')`, ann, bob, cal)
		now := time.Now().UTC().Truncate(time.Microsecond)
		addGroup := func(owner, fp, comp, op, code, outcome, severity string, first, last, expires time.Time, occurrences int64) {
			exec(`INSERT INTO support_report_groups(owner_id,fingerprint,component,operation,stage,code,cause,error_type,http_status,outcome,source_file,source_function,source_line,severity,errno,first_seen,last_seen,occurrences,expires_at)
 VALUES($1,$2,$3,$4,'save',$5,'','',503,$6,'','',0,$7,0,$8,$9,$10,$11)`, owner, fp, comp, op, code, outcome, severity, first, last, occurrences, expires)
		}
		addOcc := func(id, owner, r, fp, rel string, at, expires time.Time) {
			exec(`INSERT INTO support_report_occurrences(id,owner_id,support_reference,fingerprint,request_id,correlation_id,release,created_at,expires_at,sentry_event_id,reporting)
 VALUES($1,$2,$3,$4,'','',$5,$6,$7,'','disabled')`, id, owner, r, fp, rel, at, expires)
		}
		live := now.Add(24 * time.Hour)
		expired := now.Add(-time.Second)

		// Two signed-in people and nobody signed in hit the same error (one group is older than 7 days with expired rows).
		// Bob's occurrence is rejected and newest; Ann's is failed and second newest.
		addGroup(bob, "fb"+x, "paperboat-server", "http_edge", "control_unavailable", "rejected", "warning", now.Add(-1*time.Minute), now.Add(-1*time.Minute), live, 3)
		addOcc("occ_b1_"+x, bob, ref("001"), "fb"+x, "r-bob", now.Add(-1*time.Minute), live)
		addGroup(ann, "fa"+x, "paperboat-server", "http_edge", "control_unavailable", "failed", "error", now.Add(-8*24*time.Hour), now.Add(-2*time.Minute), live, 10)
		addOcc("occ_a_old1_"+x, ann, ref("002"), "fa"+x, "r-old", now.Add(-8*24*time.Hour), expired)
		addOcc("occ_a_old2_"+x, ann, ref("003"), "fa"+x, "r-old", now.Add(-9*24*time.Hour), expired)
		addOcc("occ_a1_"+x, ann, ref("004"), "fa"+x, "r-ann", now.Add(-2*time.Minute), live)
		addOcc("occ_a2_"+x, ann, ref("005"), "fa"+x, "r-ann", now.Add(-30*time.Minute), live)
		addGroup("", "fu"+x, "paperboat-server", "http_edge", "control_unavailable", "failed", "error", now.Add(-3*time.Minute), now.Add(-3*time.Minute), live, 4)
		addOcc("occ_u1_"+x, "", ref("006"), "fu"+x, "r-anon", now.Add(-3*time.Minute), live)

		// A second program with the same operation and code must be its own row, tied on last_seen with an unauth row.
		tie := now.Add(-10 * time.Minute)
		addGroup(ann, "fc"+x, "paperboat-cli", "http_edge", "control_unavailable", "failed", "error", tie, tie, live, 2)
		addOcc("occ_c1_"+x, ann, ref("007"), "fc"+x, "r-cli", tie, live)
		addGroup("", "fd"+x, "paperboat-server", "http_tunnels", "region_unavailable", "failed", "error", tie, tie, live, 1)
		addOcc("occ_d1_"+x, "", ref("008"), "fd"+x, "r-srv", tie, live)
		// One signed-in person plus nobody signed in names that one person.
		addGroup("", "fe0_"+x, "paperboat-server", "http_files", "storage_unavailable", "failed", "error", now.Add(-20*time.Minute), now.Add(-20*time.Minute), live, 1)
		addOcc("occ_e0_"+x, "", ref("009"), "fe0_"+x, "r-f0", now.Add(-20*time.Minute), live)
		addGroup(ann, "fe1_"+x, "paperboat-server", "http_files", "storage_unavailable", "failed", "error", now.Add(-21*time.Minute), now.Add(-21*time.Minute), live, 1)
		addOcc("occ_e1_"+x, ann, ref("010"), "fe1_"+x, "r-f1", now.Add(-21*time.Minute), live)
		// An observed partial failure stays in failures=1; an expected retryable 503 is rejected and left out.
		observed := supportreport.ObserveFromContext(ctx, "paperboat-server", "http_files", "service_error", "github_connection_unavailable", syscall.ETIMEDOUT)
		addGroup(ann, "fo"+x, observed.Component, observed.Operation, observed.Code, observed.Outcome, observed.Severity, now.Add(-30*time.Minute), now.Add(-30*time.Minute), live, 1)
		addOcc("occ_o1_"+x, ann, ref("012"), "fo"+x, "r-obs", now.Add(-30*time.Minute), live)
		retryable := supportreport.ProjectFault(ctx, "paperboat-server", "http_tunnels", "http_handler", "carrier_unavailable", supportreport.WithExpectedRetryableStatus(503, syscall.ETIMEDOUT))
		addGroup(ann, "fr"+x, retryable.Component, retryable.Operation, retryable.Code, retryable.Outcome, retryable.Severity, now.Add(-40*time.Minute), now.Add(-40*time.Minute), live, 1)
		addOcc("occ_r1_"+x, ann, ref("013"), "fr"+x, "r-ret", now.Add(-40*time.Minute), live)
		// Live groups without occurrences (left behind by support_reports_per_account) must not count or break paging.
		addGroup(cal, "fo_same_"+x, "paperboat-server", "http_edge", "control_unavailable", "failed", "error", now.Add(-30*time.Second), now.Add(-30*time.Second), live, 99)
		addGroup(ann, "fo_mid_"+x, "paperboat-server", "http_auth", "orphaned_code", "failed", "error", now.Add(-5*time.Minute), now.Add(-5*time.Minute), live, 5)
		// A fully expired error is neither shown nor counted.
		addGroup(ann, "fx"+x, "paperboat-server", "http_auth", "expired_code", "failed", "error", now.Add(-8*24*time.Hour), now.Add(-8*24*time.Hour), expired, 9)
		addOcc("occ_x1_"+x, ann, ref("011"), "fx"+x, "r-exp", now.Add(-8*24*time.Hour), expired)

		// All errors grouped: 6 rows; page through them with limit 2 (orphan sits in the middle) and limit 1 (ties).
		var all []SupportReference
		after := ""
		for _, limit := range []int{2, 1} {
			var paged []SupportReference
			after = ""
			for range 8 {
				p := read("support", "support_references", "", after, limit).(SupportReferencePage)
				if p.Count() != 6 {
					t.Fatalf("limit=%d total=%d want 6", limit, p.Count())
				}
				paged = append(paged, p.Items...)
				after = p.NextCursor
				if after == "" {
					break
				}
			}
			if after != "" || len(paged) != 6 {
				t.Fatalf("limit=%d paged %d rows, remaining cursor %q: %+v", limit, len(paged), after, paged)
			}
			if limit == 1 {
				all = paged
			}
		}
		if g := all[0]; g.Component != "paperboat-server" || g.Code != "control_unavailable" || g.Reference != ref("001") || g.Release != "r-bob" || g.People != 2 || g.Owner.ID != "" || g.Reports != 9 {
			t.Fatalf("row 0 (2 people + unauth, 3+2+4=9, expired excluded): %+v", g)
		}
		if g := all[1]; g.Component != "paperboat-server" || g.Code != "region_unavailable" || g.People != 0 || g.Owner.ID != "" || g.Reports != 1 {
			t.Fatalf("row 1 (tie server > cli, unauth only): %+v", g)
		}
		if g := all[2]; g.Component != "paperboat-cli" || g.Code != "control_unavailable" || g.People != 1 || g.Owner.ID != ann || g.Reports != 2 {
			t.Fatalf("row 2 (separate program): %+v", g)
		}
		if g := all[3]; g.Component != "paperboat-server" || g.Code != "storage_unavailable" || g.People != 1 || g.Owner.ID != ann || g.Reports != 2 {
			t.Fatalf("row 3 (one person + unauth names that person): %+v", g)
		}
		if g := all[4]; g.Code != "github_connection_unavailable" || g.Reference != ref("012") {
			t.Fatalf("row 4 (observed partial failure): %+v", g)
		}
		if g := all[5]; g.Code != "carrier_unavailable" || g.Reference != ref("013") {
			t.Fatalf("row 5 (expected retryable 503): %+v", g)
		}

		// failures=1 excludes Bob's rejected group and the expected retryable 503, but keeps the observed partial failure.
		failures := read("support", "support_references", "failures=1", "", 10).(SupportReferencePage)
		if failures.Count() != 5 || failures.Items[0].Reference != ref("004") || failures.Items[0].Release != "r-ann" || failures.Items[0].People != 1 || failures.Items[0].Owner.ID != ann || failures.Items[0].Reports != 6 {
			t.Fatalf("failures=1 row 0 (ann 2 + unauth 4 = 6): %+v", failures.Items)
		}
		if failures.Items[4].Code != "github_connection_unavailable" {
			t.Fatalf("failures=1 must keep observed partial failure and omit expected retryable 503: %+v", failures.Items)
		}

		// related lists the other live occurrences of the same error (across people and past 10 minutes), paged.
		var rel []string
		after = ""
		for range 5 {
			p := read("support", "support_references", "related="+ref("001"), after, 2).(SupportReferencePage)
			if p.Count() != 3 {
				t.Fatalf("related total=%d want 3: %+v", p.Count(), p.Items)
			}
			for _, item := range p.Items {
				rel = append(rel, item.Reference)
			}
			after = p.NextCursor
			if after == "" {
				break
			}
		}
		if got, want := strings.Join(rel, ","), strings.Join([]string{ref("004"), ref("006"), ref("005")}, ","); got != want {
			t.Fatalf("related=%s want %s", got, want)
		}

		// Single-account is grouped the same way, counting only that account's live occurrences.
		owned := read("support", "support_references", "account="+ann, "", 2).(SupportReferencePage)
		if owned.Count() != 5 || len(owned.Items) != 2 || owned.NextCursor == "" {
			t.Fatalf("account first page = %d items (total %d, next %q): %+v", len(owned.Items), owned.Count(), owned.NextCursor, owned.Items)
		}
		if g := owned.Items[0]; g.Component != "paperboat-server" || g.Code != "control_unavailable" || g.Reference != ref("004") || g.Release != "r-ann" || g.People != 1 || g.Owner.ID != ann || g.Reports != 2 {
			t.Fatalf("account row 0 (ann only, expired excluded): %+v", g)
		}
		if g := owned.Items[1]; g.Component != "paperboat-cli" || g.Code != "control_unavailable" || g.People != 1 || g.Owner.ID != ann || g.Reports != 2 {
			t.Fatalf("account row 1: %+v", g)
		}
		ownedFailures := read("support", "support_references", "account="+ann+"&failures=1", "", 10).(SupportReferencePage)
		if ownedFailures.Count() != 4 || ownedFailures.Items[2].Reports != 1 || ownedFailures.Items[3].Code != "github_connection_unavailable" {
			t.Fatalf("account failures=1 = total %d: %+v", ownedFailures.Count(), ownedFailures.Items)
		}
		var ownedPaged []SupportReference
		after = ""
		for range 6 {
			p := read("support", "support_references", "account="+ann, after, 2).(SupportReferencePage)
			ownedPaged = append(ownedPaged, p.Items...)
			after = p.NextCursor
			if after == "" {
				break
			}
		}
		if after != "" || len(ownedPaged) != 5 {
			t.Fatalf("account paged %d rows (cursor %q): %+v", len(ownedPaged), after, ownedPaged)
		}
	})
}

func TestSupportErrorGroupsAtScaleOnPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("seeds 100,000 live support groups")
	}
	customerTest(t, func(ctx context.Context, tx *db.Tx, s *Service, exec func(string, ...any), read func(auth.Role, string, string, string, int) any) {
		const groups, occPerGroup = 100_000, 1
		exec(`INSERT INTO users(id,workos_subject,primary_email,display_name,status) SELECT 'usr_se_'||g,'usr_se_'||g,'se'||g||'@example.test','Person '||g,'active' FROM generate_series(1,500) g`)
		exec(`INSERT INTO support_report_groups(owner_id,fingerprint,component,operation,stage,code,cause,error_type,http_status,outcome,source_file,source_function,source_line,severity,errno,first_seen,last_seen,occurrences,expires_at)
 SELECT 'usr_se_'||(g%500+1),'fp_'||g,
  (ARRAY['paperboat-server','paperboat-cli'])[1+g%2],
  'http_edge',
  'http_handler',
  'code_'||(g%20),
  '','internal',503,
  CASE WHEN g%5=0 THEN 'rejected' ELSE 'failed' END,
  '','',0,'error',0,
  CASE WHEN g%20=0 THEN now()-interval '8 days' ELSE now()-interval '1 hour' END,
  now()-(g%2000)*interval '1 second',
  $2,now()+interval '7 days'
 FROM generate_series(1,$1::int) g`, groups, occPerGroup)
		exec(`INSERT INTO support_report_occurrences(id,owner_id,support_reference,fingerprint,request_id,correlation_id,release,created_at,expires_at,sentry_event_id,reporting)
 SELECT 'occ_se_'||g||'_'||k,'usr_se_'||(g%500+1),
  'support_'||lpad(to_hex(g),8,'0')||'-0000-4000-8000-'||lpad(to_hex(k),12,'0'),
  'fp_'||g,'','','2098.1.1.1',
  now()-(g%2000)*interval '1 second'-k*interval '1 millisecond',
  now()+interval '7 days','','disabled'
 FROM generate_series(1,$1::int) g, generate_series(1,$2::int) k`, groups, occPerGroup)
		exec(`ANALYZE support_report_groups`)
		exec(`ANALYZE support_report_occurrences`)
		scanned := func() map[string]int64 {
			rows, err := tx.Query(ctx, `SELECT relname::text,coalesce(seq_tup_read,0) FROM pg_stat_xact_all_tables WHERE schemaname='paperboat'`)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			out := map[string]int64{}
			for rows.Next() {
				var name string
				var n int64
				if err := rows.Scan(&name, &n); err != nil {
					t.Fatal(err)
				}
				out[name] = n
			}
			return out
		}
		var planLine strings.Builder
		rows, err := tx.Query(ctx, `EXPLAIN (FORMAT TEXT) SELECT o.support_reference FROM support_report_groups g JOIN LATERAL (SELECT o.support_reference FROM support_report_occurrences o WHERE o.owner_id=g.owner_id AND o.fingerprint=g.fingerprint AND o.expires_at>now() ORDER BY o.created_at DESC,o.id DESC LIMIT 1) o ON true WHERE g.component='paperboat-server' AND g.operation='http_edge' AND g.code='code_2' AND g.expires_at>now() ORDER BY g.last_seen DESC LIMIT 1`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			planLine.WriteString(line + "\n")
		}
		rows.Close()
		t.Logf("newest lookup plan:\n%s", planLine.String())
		if !strings.Contains(planLine.String(), "support_report_groups_error") || !strings.Contains(planLine.String(), "support_report_occurrences_group") {
			t.Errorf("expected both group and occurrence indexes in plan:\n%s", planLine.String())
		}
		ref := "support_00000002-0000-4000-8000-000000000001"
		for _, target := range []string{"", "failures=1", "related=" + ref} {
			before, start := scanned(), time.Now()
			p := read("support", "support_references", target, "", 50).(SupportReferencePage)
			took := time.Since(start)
			t.Logf("support_references %-48q total=%d items=%d %6.1f ms", target, p.Count(), len(p.Items), float64(took.Microseconds())/1000)
			if took > 2*time.Second {
				t.Errorf("support_references %q took %s", target, took)
			}
			for table, count := range scanned() {
				if readRows := count - before[table]; readRows > 5000 && table == "support_report_occurrences" {
					t.Errorf("support_references %q sequentially read %d rows of %s", target, readRows, table)
				}
			}
		}
	})
}
