package operator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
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
		if accounts.Total != 2 || len(accounts.Accounts) != 1 || accounts.Accounts[0].ID != bob || accounts.Accounts[0].Plan != "" || accounts.NextAfter == "" {
			t.Fatalf("newest account first, the deleted one hidden: %+v", accounts)
		}
		rest := read("support", "accounts", "q="+x, accounts.NextAfter, 1).(AccountPage)
		if len(rest.Accounts) != 1 || rest.NextAfter != "" {
			t.Fatalf("second page: %+v", rest)
		}
		if a := rest.Accounts[0]; a.ID != ann || a.Plan != "pro-monthly" || a.Machines != 2 || time.Since(a.LastSeenAt) < 59*time.Minute || time.Since(a.LastSeenAt) > 61*time.Minute {
			t.Fatalf("the account's line: %+v", a)
		}
		if got := read("support", "accounts", "state=deleted&q="+x, "", 5).(AccountPage); got.Total != 1 || got.Accounts[0].Status != "deleted" {
			t.Fatalf("deleted accounts: %+v", got)
		}
		if got := read("support", "accounts", "plan=pro&q="+x, "", 5).(AccountPage); got.Total != 1 || got.Accounts[0].ID != ann {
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
		if len(sessions.Sessions) != 2 || sessions.Sessions[0].Kind != "browser" || sessions.Sessions[1].Kind != "cli" || sessions.Sessions[1].Name != "Work laptop" {
			t.Fatalf("sign-ins: %+v", sessions)
		}
		teams := read("support", "teams", "q=Shop "+x, "", 5).(TeamPage)
		if teams.Total != 1 || teams.Teams[0].Owner.ID != ann || teams.Teams[0].Members != 2 {
			t.Fatalf("teams: %+v", teams)
		}
		if got := read("support", "team", team, "", 1).(TeamRecord); got.Name != "Shop "+x || got.Owner.Name != "Ann" {
			t.Fatalf("the team's page: %+v", got)
		}
		machines := read("support", "machines", "account="+ann, "", 5).(MachinePage)
		if machines.Total != 2 || machines.Machines[0].Alias != "box" || !machines.Machines[0].Ready || time.Since(*machines.Machines[0].LastSeenAt) > time.Hour || machines.Machines[1].Ready || machines.Machines[0].Owner.Email == "" {
			t.Fatalf("machines, online first, the removed one hidden: %+v", machines)
		}
		for state, want := range map[string]string{"online": "box", "offline": "mac", "removed": "old"} {
			if got := read("support", "machines", "account="+ann+"&state="+state, "", 5).(MachinePage); got.Total != 1 || got.Machines[0].Alias != want {
				t.Fatalf("%s machines: %+v", state, got)
			}
		}
		exec(`UPDATE client_update_policy SET minimum_version='2098.2.1.1',enforce_at=NULL WHERE component='pb'`)
		if got := read("support", "machine", box, "", 1).(MachineRecord); !got.TooOld || got.Version != "2098.1.1.1" {
			t.Fatalf("a machine below the oldest allowed version: %+v", got)
		}
		for _, filter := range []string{"account=" + ann, "machine=" + box} {
			if got := read("operations", "tunnels", filter, "", 5).(TunnelPage); got.Total != 1 || got.Tunnels[0].Address != host || !got.Tunnels[0].Blocked || got.Tunnels[0].MachineName != "box" {
				t.Fatalf("tunnels by %s: %+v", filter, got)
			}
		}
		errorsShown := read("support", "support_references", "account="+ann, "", 5).(SupportReferencePage)
		if errorsShown.Total != 1 || errorsShown.References[0].Reference != reference || errorsShown.References[0].Reports != 2 || errorsShown.References[0].Code != "no_region" {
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
			for _, r := range read("support", "support_references", filter, "", 50).(SupportReferencePage).References {
				got = append(got, r.Reference+" "+r.Owner.Name)
			}
			return strings.Join(got, ",")
		}
		for filter, want := range map[string]string{
			"q=" + reference: reference + " Ann", "q=" + requestID: reference + " Ann," + other("001") + " ", "q=request_nobody": "",
			"related=" + reference: other("002") + " Ann," + other("001") + " ", "account=" + ann: reference + " Ann," + other("002") + " Ann," + other("003") + " Ann",
		} {
			if got := shown(filter); got != want {
				t.Fatalf("errors by %s: %s, want %s", filter, got, want)
			}
		}
		exec(`UPDATE support_report_groups SET outcome='rejected' WHERE owner_id=$1`, ann)
		exec(`UPDATE support_report_groups SET outcome='failed' WHERE owner_id='' AND fingerprint='f'||$1::text`, x)
		if got := shown("failures=1"); strings.Contains(got, reference) || !strings.Contains(got, other("001")) {
			t.Fatalf("failures without refusals: %s", got)
		}
		if got := shown(""); !strings.Contains(got, reference+" Ann") || !strings.Contains(got, other("001")) {
			t.Fatalf("everyone's errors: %s", got)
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
		if !page.TotalCapped && page.Total < n || page.NextAfter == "" {
			t.Fatalf("total=%d next=%q", page.Total, page.NextAfter)
		}
	})
}
