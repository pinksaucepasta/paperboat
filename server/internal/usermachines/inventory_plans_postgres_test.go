package usermachines

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// The machine list's two queries keep one plan for every account (db.InReadOnlySnapshotKeepingPlans). It has to serve the
// extremes as well as a plan made for the values: one machine, a team of 2,000, and an account in 100 teams, beside 4,000 other
// accounts' machines and 6,000 other teams. Neither may read a whole table.
func TestMachineListKeptPlansServeTheExtremesOnPostgres(t *testing.T) {
	_ = testStore(t) // migrated
	// One connection, so the statements the service prepared can be explained on it.
	store, err := db.Open(config.Database{Driver: "postgres", DSN: os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"), MaxConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	s := fmt.Sprint(time.Now().UnixNano())
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%.200s", err, query)
		}
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		for _, q := range []string{
			`DELETE FROM paperboat.workspace_policies WHERE team_id LIKE 'kp-%-'||$1`,
			`DELETE FROM paperboat.team_resource_bindings WHERE team_id LIKE 'kp-%-'||$1`,
			`DELETE FROM paperboat.billing_workspaces WHERE team_id LIKE 'kp-%-'||$1`,
			`DELETE FROM paperboat.user_machines WHERE id LIKE 'kp\_%\_'||$1`,
			`DELETE FROM paperboat.team_members WHERE team_id LIKE 'kp-%-'||$1`,
			`DELETE FROM paperboat.teams WHERE team_id LIKE 'kp-%-'||$1`,
			`DELETE FROM paperboat.users WHERE id LIKE 'kp\_%\_'||$1`,
		} {
			_, _ = store.SQL().ExecContext(ctx, q, s)
		}
	})
	solo, owner, joiner := "kp_solo_"+s, "kp_owner_"+s, "kp_joiner_"+s
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT x,x,x||'@example.test','active' FROM unnest($1::text[]) x`, []string{solo, owner, joiner})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT x,x,x||'@example.test','active' FROM (SELECT 'kp_other'||g||'_'||$1 x FROM generate_series(1,2000) g) o`, s)
	machines := func(prefix, account, team string, n int) {
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,owner_team_id,configured_capabilities,observed_capabilities)
 SELECT x,u,x,'m-'||g,'linux','amd64','/w','online','occupied',true,nullif($3::text,''),ARRAY['terminal_host'],ARRAY['terminal_host']
 FROM (SELECT g,$1::text||g||'_'||$5::text x,replace($2::text,'#',(g%2000+1)::text) u FROM generate_series(1,$4::int) g) m`, prefix, account, team, n, s)
	}
	machines("kp_solo", solo, "", 1)
	machines("kp_other", "kp_other#_"+s, "", 4000)
	big := "kp-big-" + s
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) SELECT x,$2,1 FROM (SELECT $1::text x UNION ALL SELECT 'kp-t'||g||'-'||$3::text FROM generate_series(1,100) g) t`, big, owner, s)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end)
 SELECT 'bw_'||team_id,team_id,'active','team',5,now()-interval '1 hour',now()+interval '1 hour' FROM paperboat.teams WHERE team_id LIKE 'kp-%-'||$1`, s)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) SELECT team_id,a,1,CASE WHEN a=owner_account THEN 'admin' ELSE 'member' END,true
 FROM paperboat.teams CROSS JOIN unnest($2::text[]) a WHERE team_id LIKE 'kp-%-'||$1 AND (a=owner_account OR team_id<>$3)`, s, []string{owner, joiner}, big)
	machines("kp_big", owner, big, 2000)
	for g := range 100 {
		machines(fmt.Sprintf("kp_t%d_", g+1), owner, fmt.Sprintf("kp-t%d-%s", g+1, s), 3)
	}
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation)
 SELECT owner_team_id,'machine',id,user_id,true,1 FROM paperboat.user_machines WHERE owner_team_id LIKE 'kp-%-'||$1`, s)
	// The rest of the database: a table of a few hundred rows is rightly read whole.
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) SELECT 'kp-o'||g||'-'||$1::text,'kp_other'||(g%2000+1)||'_'||$1::text,1 FROM generate_series(1,6000) g`, s)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) SELECT 'kp-o'||g||'-'||$1::text,'kp_other'||((g+7*n)%2000+1)||'_'||$1::text,1,'member',true
 FROM generate_series(1,6000) g CROSS JOIN generate_series(1,5) n`, s)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation)
 SELECT 'kp-o'||g||'-'||$1::text,CASE WHEN n<=5 THEN 'machine' ELSE 'terminal_session' END,'kp_gone'||g||'_'||n||'_'||$1::text,'kp_other'||(g%2000+1)||'_'||$1::text,true,1 FROM generate_series(1,6000) g CROSS JOIN generate_series(1,10) n`, s)
	exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest) SELECT team_id,1,'{}','sha256:test' FROM paperboat.teams WHERE team_id LIKE 'kp-%-'||$1`, s)
	exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,0,false,'all','','all_machines','','terminal',int4range(1,65536) FROM paperboat.workspace_policies WHERE team_id LIKE 'kp-%-'||$1`, s)
	for _, table := range []string{"users", "user_machines", "teams", "team_members", "team_resource_bindings", "workspace_policies", "workspace_policy_rules"} {
		exec(`ANALYZE paperboat.` + table)
	}

	service := New(store, nil, Policy{}, nil)
	team := func(id string) context.Context {
		return workspace.WithContext(ctx, workspace.Scope{ID: id, TeamID: id})
	}
	for _, list := range []struct {
		name, account string
		ctx           context.Context
		want          int
	}{
		{"one machine", solo, ctx, 1},
		{"a team of 2,000", owner, team(big), 2000},
		{"everything the owner of 2,300 sees", owner, ctx, 2300},
		{"a member of 100 teams", joiner, ctx, 300},
		{"one of the member's 100 teams", joiner, team("kp-t1-" + s), 3},
	} {
		opts := InventoryOptions{Limit: 100}
		items, total, _, err := service.ListInventory(list.ctx, list.account, opts)
		if err != nil || total != list.want {
			t.Fatalf("%s: %d machines, want %d: %v", list.name, total, list.want, err)
		}
		ids := []string{}
		for _, item := range items {
			ids = append(ids, item.ID)
		}
		_, _, filter := inventoryFilter(list.ctx, list.account, opts)
		page := append(slices.Clone(filter), time.Now(), nil, nil, opts.Limit+1, 0)
		for _, statement := range []struct {
			name, like string
			args       []any
		}{
			{"page", `WITH rules AS (%SELECT x.id,x.total,%`, page},
			{"access", `SELECT m.id,%CASE WHEN NOT $3::boolean THEN (m.owner_team_id%`, []any{list.account, ids, filter[1], filter[2]}},
		} {
			kept, pages, keptScans := explainPrepared(t, store, "force_generic_plan", statement.like, statement.args)
			fresh, _, freshScans := explainPrepared(t, store, "force_custom_plan", statement.like, statement.args)
			t.Logf("%-36s %-7s kept %6.1f ms   fresh %6.1f ms (%.1f of it planning)   %7d pages", list.name, statement.name, kept[1], fresh[0]+fresh[1], fresh[0], pages)
			// Reading 100 machines takes up to 39,000 pages, whatever else the database holds. An access function whose lookup fits no
			// index reads far more: one that walked every team's shares took 1.4 s here.
			if pages > 60_000 {
				t.Errorf("%s, %s: read %d pages, want what the account's own machines need", list.name, statement.name, pages)
			}
			if len(keptScans) != 0 {
				t.Errorf("%s, %s: the kept plan reads whole tables: %v (a fresh one: %v)", list.name, statement.name, keptScans, freshScans)
			}
			if kept[1] > 3*(fresh[0]+fresh[1])+20 {
				t.Errorf("%s, %s: the kept plan took %.1f ms, one made for the values %.1f ms", list.name, statement.name, kept[1], fresh[0]+fresh[1])
			}
		}
	}
}

// explainPrepared runs the statement the service prepared on the store's one connection and returns its planning and run time
// (the middle one of five), the pages it read (those of the access functions it calls included) and the large tables it scans whole.
func explainPrepared(t *testing.T, store *db.DB, mode, like string, args []any) (ms [2]float64, pages int, scans []string) {
	t.Helper()
	literals := make([]string, len(args))
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	for i, arg := range args {
		switch v := arg.(type) {
		case nil, sql.NullString: // no API token
			literals[i] = "NULL"
		case string:
			literals[i] = quote(v)
		case time.Time:
			literals[i] = quote(v.Format(time.RFC3339Nano))
		case []string:
			literals[i] = "ARRAY['" + strings.Join(v, "','") + "']::text[]"
		default:
			literals[i] = fmt.Sprint(v)
		}
	}
	runs := [][2]float64{}
	err := store.InReadOnlySnapshot(t.Context(), func(ctx context.Context, tx *db.Tx) error {
		runs, scans = runs[:0], nil
		var name string
		if err := tx.QueryRow(ctx, `SELECT name FROM pg_prepared_statements WHERE statement LIKE $1 ORDER BY prepare_time DESC LIMIT 1`, like).Scan(&name); err != nil {
			return fmt.Errorf("the service prepared no statement like %q: %w", like, err)
		}
		if _, err := tx.Exec(ctx, `SET LOCAL plan_cache_mode TO `+mode); err != nil {
			return err
		}
		for range 5 {
			var raw []byte
			if err := tx.QueryRow(ctx, `EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON) EXECUTE "`+name+`"(`+strings.Join(literals, ",")+`)`).Scan(&raw); err != nil {
				return err
			}
			var out []struct {
				Plan      map[string]any
				Planning  float64 `json:"Planning Time"`
				Execution float64 `json:"Execution Time"`
			}
			if err := json.Unmarshal(raw, &out); err != nil {
				return err
			}
			runs = append(runs, [2]float64{out[0].Planning, out[0].Execution})
			scans = wholeTableScans(out[0].Plan)
			hit, _ := out[0].Plan["Shared Hit Blocks"].(float64)
			read, _ := out[0].Plan["Shared Read Blocks"].(float64)
			pages = int(hit + read)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(runs, func(a, b [2]float64) int { return int((a[0] + a[1] - b[0] - b[1]) * 1000) })
	return runs[len(runs)/2], pages, scans
}

func wholeTableScans(node map[string]any) (scans []string) {
	relation, _ := node["Relation Name"].(string)
	large := []string{"users", "user_machines", "team_resource_bindings", "team_members"}
	if loops, _ := node["Actual Loops"].(float64); node["Node Type"] == "Seq Scan" && loops > 0 && slices.Contains(large, relation) {
		scans = append(scans, relation)
	}
	children, _ := node["Plans"].([]any)
	for _, child := range children {
		scans = append(scans, wholeTableScans(child.(map[string]any))...)
	}
	return scans
}
