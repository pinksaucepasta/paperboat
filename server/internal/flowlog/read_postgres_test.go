package flowlog

import (
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

type readFixture struct {
	t                                                  *testing.T
	store                                              *db.DB
	suffix                                             string
	owner, admin, auditor, member, billing, outsider   string
	pro, team, teamMachine, ownerMachine, otherMachine string
}

// newReadFixture makes a team (owner + one account per role), a paid personal account and three machines: one in the
// team, one personal to owner, one personal to outsider.
func newReadFixture(t *testing.T) *readFixture {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err = db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	s := fmt.Sprint(time.Now().UnixNano())
	f := &readFixture{t: t, store: store, suffix: s, owner: "fl_owner_" + s, admin: "fl_admin_" + s, auditor: "fl_auditor_" + s, member: "fl_member_" + s,
		billing: "fl_billing_" + s, outsider: "fl_outsider_" + s, pro: "fl_pro_" + s, team: "fl-team-" + s,
		teamMachine: "fl_tm_" + s, ownerMachine: "fl_om_" + s, otherMachine: "fl_xm_" + s}
	for _, u := range []string{f.owner, f.admin, f.auditor, f.member, f.billing, f.outsider, f.pro} {
		f.exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, u)
	}
	f.exec(`INSERT INTO billing_workspaces(id,user_id,state,quantity,period_start,period_end) VALUES('personal:'||$1,$1,'active',1,now()-interval '1 day',now()+interval '29 days')`, f.pro)
	f.exec(`INSERT INTO teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'Flow team')`, f.team, f.owner)
	f.exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'admin',true),($1,$4,1,'auditor',true),($1,$5,1,'member',true),($1,$6,1,'billing',true)`,
		f.team, f.owner, f.admin, f.auditor, f.member, f.billing)
	machine := `INSERT INTO user_machines(id,user_id,owner_team_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,$1,'linux','amd64','/workspace','online','occupied',true,1)`
	f.exec(machine, f.teamMachine, f.owner, f.team)
	f.exec(machine, f.ownerMachine, f.owner, nil)
	f.exec(machine, f.otherMachine, f.outsider, nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, q := range []string{`DELETE FROM flow_events WHERE flow_key LIKE '%'||$1`, `DELETE FROM flow_ingest_hours WHERE machine_id LIKE '%'||$1`} {
			if _, err := store.SQL().ExecContext(ctx, q, s); err != nil {
				t.Error(err)
			}
		}
	})
	return f
}

func (f *readFixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.store.SQL().ExecContext(f.t.Context(), q, args...); err != nil {
		f.t.Fatal(err)
	}
}

// flow is one row to seed; started and seen are ages before now.
type flow struct {
	key, ws, machine, src, consumer, target, outcome string
	started, seen                                    time.Duration
	ended                                            bool
}

func (f *readFixture) add(rows ...flow) {
	f.t.Helper()
	for _, r := range rows {
		reason, final := any(nil), r.ended || r.outcome == "denied"
		if r.outcome == "denied" {
			reason = "policy"
		}
		consumer := r.consumer
		if consumer == "" {
			consumer = "ssh"
		}
		f.exec(`INSERT INTO flow_events(flow_key,workspace_id,dst_machine_id,dst_machine_name,src_account_id,src_email,consumer,target,path_mode,started_at,last_seen,ended_at,close_reason,
 outcome,reason,bytes_up,bytes_down,final_sequence,finalized_at)
 VALUES($1,$2,$3,$3,nullif($4,''),nullif($4,'')||'@example.test',$5,nullif($6,''),'relay',now()-make_interval(secs=>$7),now()-make_interval(secs=>$8),CASE WHEN $9 THEN now()-make_interval(secs=>$8) END,CASE WHEN $9 THEN 'closed' END,
 $10,$11,5,7,CASE WHEN $12 THEN nextval('flow_events_final_sequence') END,CASE WHEN $12 THEN now() END)`,
			r.key+"_"+f.suffix, r.ws, r.machine, r.src, consumer, r.target, r.started.Seconds(), r.seen.Seconds(), r.ended, r.outcome, reason, final)
	}
}

func (f *readFixture) reader(edit ...func(*config.Business)) *Reader {
	cfg := config.Default().Business
	cfg.FlowRetentionFree = 7 * 24 * time.Hour // the default is off (user decision); most tests need a Free window
	for _, e := range edit {
		e(&cfg)
	}
	return NewReader(f.store, cfg)
}

func (f *readFixture) teamScope() workspace.Scope { return workspace.Scope{ID: f.team, TeamID: f.team} }

func keys(p Page) []string {
	var out []string
	for _, fl := range p.Flows {
		out = append(out, fl.Destination.MachineID+"/"+fl.Protocol+"/"+fl.Outcome)
	}
	return out
}

// Readers of everything are the activity log's: personal owner, team owner/admin/auditor. A non-member is refused the
// team; what a member and a billing admin read is TestPostgresFlowsOwnOnly's.
func TestPostgresFlowsReadAuthorization(t *testing.T) {
	f := newReadFixture(t)
	f.add(flow{key: "team", ws: "team:" + f.team, machine: f.teamMachine, src: f.member, outcome: "allowed", started: time.Hour, seen: time.Minute},
		flow{key: "own", ws: "personal:" + f.owner, machine: f.ownerMachine, src: f.owner, outcome: "allowed", started: time.Hour, seen: time.Minute})
	r := f.reader()
	ctx := t.Context()
	for _, u := range []string{f.owner, f.admin, f.auditor} {
		p, err := r.List(ctx, u, f.teamScope(), Query{})
		if err != nil || len(p.Flows) != 1 || p.Flows[0].Destination.MachineID != f.teamMachine || p.Flows[0].Source.Email != f.member+"@example.test" {
			t.Fatalf("%s: team flows = %v, %v", u, keys(p), err)
		}
	}
	if _, err := r.List(ctx, f.outsider, f.teamScope(), Query{}); !errors.Is(err, workspace.ErrForbidden) {
		t.Fatalf("an outsider read the team's flows: %v", err)
	}
	if p, err := r.List(ctx, f.owner, workspace.Scope{ID: "personal"}, Query{}); err != nil || len(p.Flows) != 1 || p.Flows[0].Destination.MachineID != f.ownerMachine {
		t.Fatalf("personal owner flows = %v, %v", keys(p), err)
	}
	if p, err := r.List(ctx, f.outsider, workspace.Scope{ID: "personal"}, Query{}); err != nil || len(p.Flows) != 0 {
		t.Fatalf("another account's personal flows leaked: %v, %v", keys(p), err)
	}
}

// A member and a billing admin read the flows they made and those to machines they own, since each is theirs: in the
// list, its filters, the dropped count and the export. A filter on anything else answers as if it did not exist.
func TestPostgresFlowsOwnOnly(t *testing.T) {
	f := newReadFixture(t)
	for _, u := range []string{f.member, f.billing} {
		mine := "fl_mine_" + u
		f.exec(`INSERT INTO user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation,owned_since) VALUES($1,$2,$1,'linux','amd64','/workspace','online','occupied',true,1,now()-interval '3 hours')`, mine, u)
		f.exec(`DELETE FROM flow_events WHERE workspace_id=$1`, "team:"+f.team)
		f.exec(`DELETE FROM flow_ingest_hours WHERE workspace_id=$1`, "team:"+f.team)
		ws := "team:" + f.team
		f.add(flow{key: u + "did", ws: ws, machine: f.teamMachine, src: u, consumer: "exec", outcome: "allowed", started: time.Hour, seen: time.Minute},
			flow{key: u + "mine", ws: ws, machine: mine, src: f.admin, consumer: "ssh", outcome: "allowed", started: 2 * time.Hour, seen: time.Minute},
			flow{key: u + "teams", ws: ws, machine: mine, src: f.admin, consumer: "ssh", outcome: "allowed", started: 4 * time.Hour, seen: time.Minute},
			flow{key: u + "other", ws: ws, machine: f.teamMachine, src: f.admin, outcome: "allowed", started: time.Hour, seen: time.Minute},
			flow{key: u + "nobody", ws: ws, machine: f.teamMachine, outcome: "denied", started: time.Hour, seen: time.Hour})
		f.exec(`INSERT INTO flow_ingest_hours(machine_id,workspace_id,hour,rows,dropped) VALUES($1,$3,date_trunc('hour',now()),1,3),($2,$3,date_trunc('hour',now()),1,50),($1,$3,date_trunc('hour',now())-interval '5 hours',1,700)`, mine, f.teamMachine, ws)
		r, ctx := f.reader(), t.Context()
		did, onMine := f.teamMachine+"/exec/allowed", mine+"/ssh/allowed"
		for name, c := range map[string]struct {
			q       Query
			want    []string
			dropped int64
		}{
			"all":             {Query{}, []string{did, onMine}, 3},
			"themselves":      {Query{SrcAccountID: u}, []string{did}, 3},
			"another person":  {Query{SrcAccountID: f.owner}, nil, 3},
			"their machine":   {Query{MachineID: mine}, []string{onMine}, 3},
			"a team machine":  {Query{MachineID: f.teamMachine}, []string{did}, 0},
			"foreign machine": {Query{MachineID: f.otherMachine}, nil, 0},
			"denied":          {Query{Outcome: "denied"}, nil, 3},
		} {
			if p, err := r.List(ctx, u, f.teamScope(), c.q); err != nil || !slices.Equal(keys(p), c.want) || p.Dropped != c.dropped {
				t.Errorf("%s, %s: %v, %d dropped, %v; want %v, %d", u, name, keys(p), p.Dropped, err, c.want, c.dropped)
			}
		}
		var out strings.Builder
		if err := r.Export(ctx, u, f.teamScope(), Query{}, "csv", &out); err != nil || strings.Count(out.String(), "\n") != 3 {
			t.Errorf("%s export: %v\n%s", u, err, out.String())
		}
		if p, err := r.List(ctx, f.auditor, f.teamScope(), Query{}); err != nil || len(p.Flows) != 5 || p.Dropped != 753 {
			t.Errorf("the auditor reads %d flows, %d dropped, %v; want 5 and 753", len(p.Flows), p.Dropped, err)
		}
		// Moved into the team, the machine is the team's.
		f.exec(`UPDATE user_machines SET owner_team_id=$2 WHERE id=$1`, mine, f.team)
		if p, err := r.List(ctx, u, f.teamScope(), Query{}); err != nil || !slices.Equal(keys(p), []string{did}) || p.Dropped != 0 {
			t.Errorf("%s still reads the team's machine: %v, %d dropped, %v", u, keys(p), p.Dropped, err)
		}
	}
}

// Each plan sees its own flow window (Pro 30, Team 90 days by default, Free 7 here); Free is off by default and a plan with 0 has no flow logs.
func TestPostgresFlowsRetentionPerPlan(t *testing.T) {
	f := newReadFixture(t)
	day := 24 * time.Hour
	for _, c := range []struct{ ws, machine string }{{"personal:" + f.outsider, f.otherMachine}, {"personal:" + f.pro, f.otherMachine}, {"team:" + f.team, f.teamMachine}} {
		for _, age := range []time.Duration{3 * day, 20 * day, 60 * day, 120 * day} {
			// Long-lived flows: started long ago, still seen recently, so the cutoff is on last_seen, not started_at.
			f.add(flow{key: fmt.Sprintf("ret_%s_%d", c.ws, age/day), ws: c.ws, machine: c.machine, outcome: "allowed", started: age + day, seen: age})
		}
	}
	f.add(flow{key: "ret_longlived", ws: "team:" + f.team, machine: f.teamMachine, outcome: "allowed", started: 200 * day, seen: time.Minute})
	r := f.reader()
	ctx := t.Context()
	for _, c := range []struct {
		account string
		scope   workspace.Scope
		days    int
		want    int
	}{
		{f.outsider, workspace.Scope{ID: "personal"}, 7, 1},
		{f.pro, workspace.Scope{ID: "personal"}, 30, 2},
		{f.owner, f.teamScope(), 90, 4},
	} {
		p, err := r.List(ctx, c.account, c.scope, Query{})
		if err != nil || p.RetentionDays != c.days || len(p.Flows) != c.want {
			t.Fatalf("%s: retention_days=%d flows=%d err=%v, want %d and %d", c.account, p.RetentionDays, len(p.Flows), err, c.days, c.want)
		}
	}
	off := NewReader(f.store, config.Default().Business) // the shipped default: Free keeps no flow logs
	if _, err := off.List(ctx, f.outsider, workspace.Scope{ID: "personal"}, Query{}); !errors.Is(err, ErrPlanRequired) {
		t.Fatalf("free with flow retention 0 = %v, want ErrPlanRequired", err)
	}
	if p, err := off.List(ctx, f.pro, workspace.Scope{ID: "personal"}, Query{}); err != nil || len(p.Flows) != 2 {
		t.Fatalf("pro with free off = %d, %v", len(p.Flows), err)
	}
}

// Every filter narrows; a cursor walks rows with equal started_at exactly once; dropped sums the window's counters.
func TestPostgresFlowsFiltersCursorAndDropped(t *testing.T) {
	f := newReadFixture(t)
	ws := "team:" + f.team
	other := "fl_tm2_" + f.suffix
	f.exec(`INSERT INTO user_machines(id,user_id,owner_team_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,$1,'linux','amd64','/workspace','online','occupied',true,1)`, other, f.owner, f.team)
	f.add(flow{key: "a", ws: ws, machine: f.teamMachine, src: f.member, consumer: "ssh", outcome: "allowed", started: 2 * time.Hour, seen: time.Hour, ended: true},
		flow{key: "b", ws: ws, machine: f.teamMachine, src: f.admin, consumer: "terminal", outcome: "denied", started: 3 * time.Hour, seen: 3 * time.Hour},
		flow{key: "c", ws: ws, machine: other, src: f.member, consumer: "exec", outcome: "allowed", started: 5 * time.Hour, seen: time.Minute})
	r := f.reader()
	ctx := t.Context()
	scope := f.teamScope()
	for name, c := range map[string]struct {
		q    Query
		want int
	}{
		"machine":  {Query{MachineID: other}, 1},
		"source":   {Query{SrcAccountID: f.member}, 2},
		"consumer": {Query{Consumer: "terminal"}, 1},
		"outcome":  {Query{Outcome: "denied"}, 1},
		"since":    {Query{Since: time.Now().Add(-4 * time.Hour)}, 2},
		"until":    {Query{Until: time.Now().Add(-4 * time.Hour)}, 1},
		"all":      {Query{}, 3},
	} {
		if p, err := r.List(ctx, f.owner, scope, c.q); err != nil || len(p.Flows) != c.want {
			t.Errorf("%s: %v, %v; want %d", name, keys(p), err, c.want)
		}
	}
	for _, q := range []Query{{Consumer: "health_probe"}, {Outcome: "maybe"}, {Limit: 201}, {Cursor: "not-a-cursor"}, {Since: time.Now(), Until: time.Now().Add(-time.Hour)}} {
		if _, err := r.List(ctx, f.owner, scope, q); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v accepted: %v", q, err)
		}
	}
	p, _ := r.List(ctx, f.owner, scope, Query{})
	if fl := p.Flows[0]; fl.Protocol != "ssh" || fl.Open || fl.EndedAt == nil || fl.DurationMS != time.Hour.Milliseconds() || fl.Path.Mode != "relay" || fl.BytesUp != 5 || fl.BytesDown != 7 || fl.Count != 1 {
		t.Fatalf("row = %+v", fl)
	}
	if fl := p.Flows[2]; !fl.Open || fl.EndedAt != nil {
		t.Fatalf("open row = %+v", fl)
	}
	if fl := p.Flows[1]; fl.Open || fl.Reason != "policy" {
		t.Fatalf("denied row = %+v", fl)
	}
	// Seven flows started at the same instant: pages of 3 return each once, newest-first order kept.
	f.exec(`INSERT INTO flow_events(flow_key,workspace_id,dst_machine_id,consumer,path_mode,started_at,last_seen,outcome)
 SELECT 'eq'||g||'_'||$1,$2,$3,'private_tcp','direct',date_trunc('second',now())-interval '10 minutes',now(),'allowed' FROM generate_series(1,7) g`, f.suffix, ws, f.teamMachine)
	seen := map[string]bool{}
	cursor := ""
	for page := 0; ; page++ {
		p, err := r.List(ctx, f.owner, scope, Query{Consumer: "private_tcp", Limit: 3, Cursor: cursor})
		if err != nil || page > 3 {
			t.Fatalf("page %d: %v", page, err)
		}
		for _, fl := range p.Flows {
			if seen[fl.ID] {
				t.Fatalf("flow %s repeated", fl.ID)
			}
			seen[fl.ID] = true
		}
		if cursor = p.NextCursor; cursor == "" {
			break
		}
	}
	if len(seen) != 7 {
		t.Fatalf("cursor walk saw %d of 7 flows", len(seen))
	}
	// Dropped: the window's counters of the workspace only, also those of another account's machine shared into it.
	f.exec(`INSERT INTO flow_ingest_hours(machine_id,workspace_id,hour,rows,dropped) VALUES($1,$4,date_trunc('hour',now()),10,4),($1,$4,date_trunc('hour',now())-interval '2 hours',10,6),
 ($2,$4,date_trunc('hour',now()),1,3),($1,$4,date_trunc('hour',now())-interval '200 days',1,100),($3,'personal:'||$5,date_trunc('hour',now()),1,1000),($3,$4,date_trunc('hour',now()),1,20)`,
		f.teamMachine, other, f.otherMachine, ws, f.outsider)
	for _, c := range []struct {
		q    Query
		want int64
	}{{Query{}, 33}, {Query{MachineID: other}, 3}, {Query{MachineID: f.otherMachine}, 20}, {Query{Since: time.Now().Add(-time.Hour)}, 27}} {
		if p, err := r.List(ctx, f.owner, scope, c.q); err != nil || p.Dropped != c.want {
			t.Errorf("dropped %+v = %d, %v; want %d", c.q, p.Dropped, err, c.want)
		}
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("client went away") }

func (f *readFixture) exportEvents(account string) int {
	f.t.Helper()
	var n int
	if err := f.store.SQL().QueryRowContext(f.t.Context(), `SELECT count(*) FROM audit_events WHERE event_type='flow_log.exported' AND actor_user_id=$1 AND resource_id=$2 AND metadata->>'format'='csv'`, account, f.team).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// Export is Team only, capped by AuditExportMaxRows, quotes formula cells and is audited.
func TestPostgresFlowsExport(t *testing.T) {
	f := newReadFixture(t)
	ws := "team:" + f.team
	f.add(flow{key: "x1", ws: ws, machine: f.teamMachine, src: f.member, consumer: "private_tcp", target: "=HYPERLINK(1)", outcome: "allowed", started: time.Hour, seen: time.Minute},
		flow{key: "x2", ws: ws, machine: f.teamMachine, src: f.member, target: " =cmd|' /C calc'!A0", outcome: "allowed", started: 2 * time.Hour, seen: 2 * time.Hour},
		flow{key: "x3", ws: ws, machine: f.teamMachine, src: f.member, outcome: "allowed", started: 3 * time.Hour, seen: 3 * time.Hour, ended: true})
	ctx := t.Context()
	r := f.reader()
	var out strings.Builder
	if err := r.Export(ctx, f.owner, workspace.Scope{ID: "personal"}, Query{}, "csv", &out); !errors.Is(err, ErrExportNeedsTeam) || out.Len() != 0 {
		t.Fatalf("personal export = %v (%d bytes)", err, out.Len())
	}
	// The plan check comes before the Team-only refusal: Free with flow logs off gets 409 plan_required, not 400.
	if err := NewReader(f.store, config.Default().Business).Export(ctx, f.owner, workspace.Scope{ID: "personal"}, Query{}, "csv", &out); !errors.Is(err, ErrPlanRequired) || out.Len() != 0 {
		t.Fatalf("personal export with flow logs off = %v (%d bytes)", err, out.Len())
	}
	if err := r.Export(ctx, f.outsider, f.teamScope(), Query{}, "csv", &out); !errors.Is(err, workspace.ErrForbidden) || out.Len() != 0 {
		t.Fatalf("outsider export = %v", err)
	}
	if n := f.exportEvents(f.outsider); n != 0 {
		t.Fatalf("a refused export wrote %d flow_log.exported events", n)
	}
	if err := r.Export(ctx, f.auditor, f.teamScope(), Query{}, "csv", &out); err != nil {
		t.Fatal(err)
	}
	records, err := csv.NewReader(strings.NewReader(out.String())).ReadAll()
	if err != nil || len(records) != 4 || strings.Join(records[0], ",") != strings.Join(CSVHeader, ",") {
		t.Fatalf("csv = %q, %v", out.String(), err)
	}
	if got := records[1][12]; got != "'=HYPERLINK(1)" {
		t.Fatalf("formula cell = %q", got)
	}
	if got := records[2][12]; got != "' =cmd|' /C calc'!A0" {
		t.Fatalf("formula cell after a leading space = %q", got)
	}
	if n := f.exportEvents(f.auditor); n != 1 {
		t.Fatalf("flow_log.exported events = %d, want 1", n)
	}
	// The event is written before the first byte: a download that fails on its first write is still recorded.
	if err := r.Export(ctx, f.admin, f.teamScope(), Query{}, "csv", failingWriter{}); err == nil {
		t.Fatal("export to a failing writer succeeded")
	}
	if n := f.exportEvents(f.admin); n != 1 {
		t.Fatalf("an export cut short wrote %d flow_log.exported events, want 1", n)
	}
	capped := f.reader(func(b *config.Business) { b.AuditExportMaxRows = 2 })
	out.Reset()
	if err := capped.Export(ctx, f.owner, f.teamScope(), Query{}, "jsonl", &out); err != nil {
		t.Fatal(err)
	}
	rows := make([]Flow, strings.Count(out.String(), "\n"))
	lines := json.NewDecoder(strings.NewReader(out.String()))
	for i := range rows {
		err = errors.Join(err, lines.Decode(&rows[i]))
	}
	if err != nil || len(rows) != 2 || rows[0].Destination.Target != "=HYPERLINK(1)" || rows[1].Outcome != "allowed" {
		t.Fatalf("json export = %s, %v", out.String(), err)
	}
}

// Consumers is the Go side of migration 556's CHECK on flow_events.consumer: the two sets never drift.
func TestPostgresFlowsConsumersMatchCheck(t *testing.T) {
	f := openFixture(t)
	var definition string
	if err := f.store.SQL().QueryRowContext(context.Background(), `SELECT pg_get_constraintdef(oid) FROM pg_constraint
WHERE conrelid='paperboat.flow_events'::regclass AND contype='c' AND pg_get_constraintdef(oid) LIKE '%consumer%'`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	var check []string
	for _, m := range regexp.MustCompile(`'([^']*)'::text`).FindAllStringSubmatch(definition, -1) {
		check = append(check, m[1])
	}
	want := slices.Sorted(slices.Values(Consumers))
	if slices.Sort(check); !slices.Equal(check, want) {
		t.Fatalf("flow_events consumer CHECK %v, Go Consumers %v (constraint %s)", check, want, definition)
	}
}

// Nobody reads a node ID: a flow carries what the node is called, else its region's name, else nothing.
func TestPostgresFlowPathNamesTheNode(t *testing.T) {
	f := newReadFixture(t)
	region, named, plain := "fl-r-"+f.suffix, "fl-named-"+f.suffix, "fl-plain-"+f.suffix
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, q := range []struct {
			sql string
			arg []any
		}{
			{`DELETE FROM selfhost_installations WHERE node_id=$1`, []any{named}},
			{`DELETE FROM control_tunnel_nodes WHERE id IN ($1,$2)`, []any{named, plain}},
			{`DELETE FROM operator_regions WHERE id=$1`, []any{region}},
		} {
			if _, err := f.store.SQL().ExecContext(ctx, q.sql, q.arg...); err != nil {
				t.Error(err)
			}
		}
	})
	f.exec(`INSERT INTO operator_regions(id,display_name,enabled) VALUES($1,'Mumbai',true)`, region)
	for _, node := range []string{named, plain} {
		f.exec(`INSERT INTO control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at)
VALUES($1,'p','v1','epoch_1',$2,'fd-1',ARRAY['relay'],ARRAY['http2'],0,now(),now()+interval '1 hour')`, node, region)
	}
	key := sha256.Sum256([]byte(named))
	f.exec(`INSERT INTO selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
VALUES($1,$2,$3,$3,'fixture','Mumbai 1','relay','global','global',$1,true)`, "fl-inst-"+f.suffix, named, key[:])
	want := map[string]string{named: "Mumbai 1", plain: "Mumbai", "fl-gone-" + f.suffix: ""}
	for node := range want {
		f.add(flow{key: node, ws: "personal:" + f.owner, machine: f.ownerMachine, src: f.owner, target: node, outcome: "allowed", started: time.Hour, seen: time.Minute})
		f.exec(`UPDATE flow_events SET node_id=$1 WHERE workspace_id=$2 AND target=$1`, node, "personal:"+f.owner)
	}
	page, err := f.reader().List(t.Context(), f.owner, workspace.Scope{ID: "personal"}, Query{})
	if err != nil || len(page.Flows) != len(want) {
		t.Fatalf("flows: %v, %v", keys(page), err)
	}
	for _, got := range page.Flows {
		if got.Path.NodeName != want[got.Path.NodeID] {
			t.Fatalf("node %s is called %q, want %q", got.Path.NodeID, got.Path.NodeName, want[got.Path.NodeID])
		}
	}
}
