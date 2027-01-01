package updates

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	installed "github.com/pinksaucepasta/paperboat/server/internal/installation"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

const (
	v1, v2   = "2026.12.01.1", "2026.12.02.1"
	operator = "operator_updates"
)

// world is an installation: the server and its database on "main", the console on "web", two nodes in eu and one in us.
type world struct {
	t       *testing.T
	s       *Service
	now     time.Time
	keys    map[string]ed25519.PrivateKey
	version map[string]string // what each machine's pbh runs
	room    installation.Room
	hold    time.Duration
}

func newWorld(t *testing.T) *world {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, now: time.Now(), keys: map[string]ed25519.PrivateKey{}, version: map[string]string{}, hold: time.Minute}
	w.s = &Service{Store: store, Audit: audit.NewWriter(store), Version: v1, Now: func() time.Time { return w.now },
		Machines: &installed.Machines{Store: store, Now: time.Now}, Answers: func(context.Context, string) error { return nil }}
	clean := func() {
		w.exec(`DELETE FROM paperboat.installation_updates`)
		w.exec(`DELETE FROM paperboat.installation_machines`)
		w.exec(`DELETE FROM paperboat.installation_settings WHERE name=$1`, settingName)
		w.exec(`DELETE FROM paperboat.selfhost_update_requests WHERE node_id LIKE 'upd-%'`)
		w.exec(`DELETE FROM paperboat.selfhost_installations WHERE id LIKE 'upd-%'`)
		w.exec(`DELETE FROM paperboat.node_capacity WHERE node_id LIKE 'upd-%'`)
		w.exec(`DELETE FROM paperboat.control_tunnel_nodes WHERE id LIKE 'upd-%'`)
	}
	clean()
	t.Cleanup(clean)
	w.exec(`INSERT INTO paperboat.operator_accounts(id,email,password_hash,status,role) VALUES($1,$1||'@example.test','x','active','admin') ON CONFLICT DO NOTHING`, operator)
	w.machine("main", `{"backup":{"last_good_at":"2026-12-01T00:00:00Z"}}`, "server", "database")
	w.machine("web", `{}`, "console")
	for _, node := range []string{"upd-eu-1", "upd-eu-2", "upd-us-1"} {
		region := strings.Split(node, "-")[1]
		w.exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,public_ingress_ipv4,public_ingress_verified_at)
 VALUES($1,'default','1.0','epoch','ready',true,now()+interval '1 hour',$2,$1,ARRAY['edge'],ARRAY['http2'],0,now(),now()+interval '1 hour','192.0.2.1',now())`, node, region)
		w.exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
 VALUES($1,$1,decode(repeat(md5($1),2),'hex'),decode(repeat(md5($1||'r'),2),'hex'),'\x00',$1,'tunnel','global','global',$1,true)`, node)
		w.runs(node, v1)
	}
	if _, err := w.s.SetSettings(t.Context(), operator, Settings{Hour: 3, RegionOrder: []string{"us", "eu"}}); err != nil {
		t.Fatal(err)
	}
	w.ask("main", nil)
	w.ask("web", nil)
	return w
}

func (w *world) exec(query string, args ...any) {
	w.t.Helper()
	if _, err := w.s.Store.Pool().Exec(context.Background(), query, args...); err != nil {
		w.t.Fatalf("%v: %s", err, query)
	}
}

func (w *world) machine(name, report string, parts ...string) {
	w.t.Helper()
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		w.t.Fatal(err)
	}
	w.keys[name], w.version[name] = key, v1
	w.exec(`INSERT INTO paperboat.installation_machines(machine_id,name,parts,public_key,version,report) VALUES($1,$2,$3,$4,$5,$6)`, installation.IDOf(public), name, parts, []byte(public), v1, report)
}

// runs says which version the containers of a node report.
func (w *world) runs(node, version string) {
	w.t.Helper()
	w.exec(`INSERT INTO paperboat.node_capacity(node_id,role,process_epoch,version,reported_at) VALUES($1,'edge','epoch',$2,now()) ON CONFLICT (node_id) DO UPDATE SET version=excluded.version`, node, version)
}

// ask is what the pbh of a machine sends, and the task it gets.
func (w *world) ask(name string, said *installation.TaskReport) *installation.UpdateTask {
	w.t.Helper()
	in := installation.UpdateReport{Version: w.version[name], Task: said}
	if name == "main" {
		in.Server = &installation.UpdateServer{Channel: "stable", Available: v2, HoldSeconds: int(w.hold / time.Second), TrafficSteps: 4, Room: w.room}
	}
	body, _ := json.Marshal(in)
	key := w.keys[name]
	r := httptest.NewRequest(http.MethodPost, installation.UpdatePath, bytes.NewReader(body))
	installation.Sign(r, installation.IDOf(key.Public().(ed25519.PublicKey)), key, body)
	out, err := w.s.Ask(w.t.Context(), r, body)
	if err != nil {
		w.t.Fatalf("%s asks: %v", name, err)
	}
	return out.Task
}

// does lets a machine do the task it must have now.
func (w *world) does(name, kind string) {
	w.t.Helper()
	task := w.ask(name, nil)
	if task == nil || task.Kind != kind || task.Version != v2 {
		w.t.Fatalf("%s got %+v, want to %s\n%s", name, task, kind, w)
	}
	if kind == installation.TaskUpdate {
		w.version[name] = v2
		if name == "main" {
			w.s.Version = v2
		}
	}
	w.ask(name, &installation.TaskReport{ID: task.ID, State: installation.TaskSucceeded})
}

func (w *world) tick() {
	w.t.Helper()
	if _, err := w.s.Tick(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
}

// asked are the nodes that were asked to change now, as "node to version".
func (w *world) asked() string {
	w.t.Helper()
	w.tick()
	var out string
	if err := w.s.Store.Pool().QueryRow(w.t.Context(), `SELECT coalesce(string_agg(node_id||' to '||target_version,', ' ORDER BY node_id),'') FROM paperboat.selfhost_update_requests WHERE node_id LIKE 'upd-%' AND state='requested'`).Scan(&out); err != nil {
		w.t.Fatal(err)
	}
	return out
}

// ends is how the pbh of a node reports the end of its update.
func (w *world) ends(node, state, version string) {
	w.t.Helper()
	w.runs(node, version)
	w.exec(`UPDATE paperboat.selfhost_update_requests SET state=$2,detail=CASE WHEN $2='succeeded' THEN '' ELSE 'the edge is not ready' END WHERE node_id=$1`, node, state)
	w.tick()
}

// updates lets node update well and be watched for the hold.
func (w *world) updates(node string) {
	w.t.Helper()
	if got := w.asked(); got != node+" to "+v2 {
		w.t.Fatalf("asked %q, want only %s\n%s", got, node, w)
	}
	w.ends(node, "succeeded", v2)
	w.tick() // asked from outside for the first time: the hold begins
	w.now = w.now.Add(30 * time.Second)
	if got := w.asked(); got != "" {
		w.t.Fatalf("%s was asked while %s was watched", got, node)
	}
	w.now = w.now.Add(31 * time.Second)
	w.ask("main", nil)
	w.ask("web", nil)
}

// String is the run as the Updates page shows it.
func (w *world) String() string {
	run, err := w.s.lastRun(context.Background(), w.s.Store.Pool())
	if err != nil || run == nil {
		return fmt.Sprint("no run ", err)
	}
	out := run.State
	for _, step := range run.Steps {
		out += "; " + step.Name + " " + step.State + " " + step.Version
	}
	return out
}

func (w *world) shows(want string) {
	w.t.Helper()
	if got := w.String(); got != want {
		w.t.Fatalf("the run is\n%s\nwant\n%s", got, want)
	}
}

func (w *world) start(id string) installation.UpdateRun {
	w.t.Helper()
	run, err := w.s.Start(w.t.Context(), Start{RunID: id, Version: v2, By: operator})
	if err != nil {
		w.t.Fatal(err)
	}
	return run
}

func TestAnUpdateGoesPartByPart(t *testing.T) {
	w := newWorld(t)
	run := w.start("upd_test_order_1")
	if again := w.start("upd_test_order_1"); again.RunID != run.RunID || !again.StartedAt.Equal(run.StartedAt) {
		t.Fatalf("the same start twice: %+v and %+v", run, again)
	}
	if _, err := w.s.Start(t.Context(), Start{RunID: "upd_test_order_2", Version: v2, By: operator}); !errors.Is(err, ErrRunning) {
		t.Fatalf("a second update: %v", err)
	}
	if task := w.ask("web", nil); task != nil || w.asked() != "" {
		t.Fatalf("something else starts before the backup: %+v", task)
	}
	w.does("main", installation.TaskBackup)
	w.does("main", installation.TaskUpdate)
	w.updates("upd-us-1") // the first in the chosen order
	w.updates("upd-eu-1")
	w.updates("upd-eu-2")
	w.tick()
	w.does("web", installation.TaskUpdate)
	w.tick()
	w.shows("done; Backup updated " + v1 + "; Server updated " + v2 + "; us updated " + v2 + "; eu updated " + v2 + "; Console updated " + v2)
}

func TestAFailedServerStopsTheUpdate(t *testing.T) {
	w := newWorld(t)
	w.start("upd_test_server_1")
	w.does("main", installation.TaskBackup)
	task := w.ask("main", nil)
	w.ask("main", &installation.TaskReport{ID: task.ID, State: installation.TaskRolledBack, Detail: "not ready"})
	if got := w.asked(); got != "" {
		t.Fatalf("%s was asked after the server failed", got)
	}
	w.shows("failed; Backup updated " + v1 + "; Server failed " + v1 + "; us waiting " + v1 + "; eu waiting " + v1 + "; Console waiting " + v1)
	if _, err := w.s.Continue(t.Context(), operator, "upd_test_server_1"); !errors.Is(err, ErrState) {
		t.Fatalf("the regions go on without a new server: %v", err)
	}
	if _, err := w.s.Retry(t.Context(), operator, "upd_test_server_1"); err != nil {
		t.Fatal(err)
	}
	w.ask("main", &installation.TaskReport{ID: task.ID, State: installation.TaskSucceeded}) // a late word of the first try
	if w.shows("running; Backup updated " + v1 + "; Server running " + v1 + "; us waiting " + v1 + "; eu waiting " + v1 + "; Console waiting " + v1); w.s.Version != v1 {
		t.Fatal("the first try counted")
	}
	w.does("main", installation.TaskUpdate)
	w.updates("upd-us-1")
}

// The server's machine works for the hold of every traffic step, however long that is, and is given up only after that.
func TestTheServersUpdateMayTakeAllItsHolds(t *testing.T) {
	w := newWorld(t)
	w.hold = 23 * time.Hour
	w.ask("main", nil)
	w.start("upd_test_long_1")
	w.does("main", installation.TaskBackup)
	if task := w.ask("main", nil); task == nil || task.Kind != installation.TaskUpdate {
		t.Fatalf("the server's task: %+v", task)
	}
	w.now = w.now.Add(4*w.hold + machineTaskLimit - time.Minute)
	w.tick()
	w.shows("running; Backup updated " + v1 + "; Server running " + v1 + "; us waiting " + v1 + "; eu waiting " + v1 + "; Console waiting " + v1)
	w.now = w.now.Add(2 * time.Minute)
	w.tick()
	w.shows("failed; Backup updated " + v1 + "; Server failed " + v1 + "; us waiting " + v1 + "; eu waiting " + v1 + "; Console waiting " + v1)
}

// The first node of a region must still go back when the last one fails at the end of its watch.
func TestTheWayBackLastsAsLongAsTheRegionsUpdate(t *testing.T) {
	r := run{hold: 24 * time.Hour, steps: []step{{part: "server", machine: "main"}, {part: "region", region: "us", node: "us-1"}}}
	for range 9 {
		r.steps = append(r.steps, step{part: "region", region: "eu", node: "eu"})
	}
	if got := r.wayBack(r.steps[2]); got < 9*2*r.hold || got > 9*2*r.hold+24*time.Hour {
		t.Fatalf("nine nodes watched for a day each: %v", got)
	}
	if got := r.wayBack(r.steps[1]); got != 7*24*time.Hour {
		t.Fatalf("one node: %v, want a week", got)
	}
}

func TestARegionGoesBackAsAWhole(t *testing.T) {
	w := newWorld(t)
	w.start("upd_test_region_1")
	w.does("main", installation.TaskBackup)
	w.does("main", installation.TaskUpdate)
	w.updates("upd-us-1")
	w.updates("upd-eu-1")
	if got := w.asked(); got != "upd-eu-2 to "+v2 {
		t.Fatalf("asked %q", got)
	}
	w.ends("upd-eu-2", "rolled_back", v1)
	if got := w.asked(); got != "upd-eu-1 to "+v1 {
		t.Fatalf("asked %q, want the other node of the region to go back", got)
	}
	w.ends("upd-eu-1", "succeeded", v1)
	if got := w.asked(); got != "" {
		t.Fatalf("asked %q after the region went back", got)
	}
	w.shows("failed; Backup updated " + v1 + "; Server updated " + v2 + "; us updated " + v2 + "; eu failed " + v1 + "; Console waiting " + v1)

	// Continue leaves the region as it is and does the rest.
	if _, err := w.s.Continue(t.Context(), operator, "upd_test_region_1"); err != nil {
		t.Fatal(err)
	}
	w.does("web", installation.TaskUpdate)
	w.tick()
	w.shows("failed; Backup updated " + v1 + "; Server updated " + v2 + "; us updated " + v2 + "; eu failed " + v1 + "; Console updated " + v2)

	// Update for this region: only it, to the server's version.
	if _, err := w.s.UpdateRegion(t.Context(), operator, "eu"); err != nil {
		t.Fatal(err)
	}
	w.updates("upd-eu-1")
	w.updates("upd-eu-2")
	w.tick()
	w.shows("done; Backup updated " + v1 + "; Server updated " + v2 + "; us updated " + v2 + "; eu updated " + v2 + "; Console updated " + v2)
}

func TestNothingToUpdateAsksTheDatabaseNothing(t *testing.T) {
	w := newWorld(t)
	var statements atomic.Int64
	w.s.Store.SetQueryObserver(func(ctx context.Context) (context.Context, func(string)) {
		statements.Add(1)
		return ctx, func(string) {}
	})
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for turn := w.s.Worker(); ctx.Err() == nil; {
			_ = turn(ctx)
		}
	}()
	looks := func(why string) {
		t.Helper()
		for range 200 {
			if statements.Load() > 0 {
				time.Sleep(200 * time.Millisecond)
				statements.Store(0)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal(why + ": it does not look")
	}
	looks("the server starts")
	time.Sleep(6 * time.Second) // longer than the pause while an update runs
	if n := statements.Load(); n != 0 {
		t.Fatalf("with nothing to do it ran %d statements", n)
	}
	w.s.Wake()
	looks("somebody wakes it")
	stop()
	<-ended
	statements.Store(0)
	if err := w.s.Worker()(t.Context()); err != nil || statements.Load() == 0 {
		t.Fatalf("a server that leads again does not look: %v", err)
	}
	if next, err := w.s.Tick(t.Context()); err != nil || next < whileMissing {
		t.Fatalf("the next look is in %s: %v", next, err)
	}
}

func TestAMachineThatWasOffIsUpdatedWhenItReturns(t *testing.T) {
	w := newWorld(t)
	w.now = w.now.Add(silentAfter + time.Minute)
	w.ask("main", nil) // web says nothing
	w.exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at='epoch' WHERE id IN ('upd-us-1','upd-eu-1','upd-eu-2')`)
	w.start("upd_test_off_1")
	w.does("main", installation.TaskBackup)
	w.does("main", installation.TaskUpdate)
	w.tick()
	w.shows("done; Backup updated " + v1 + "; Server updated " + v2 + "; us skipped " + v1 + "; eu skipped " + v1 + "; Console skipped " + v1)
	w.ask("web", nil)
	w.tick()
	w.does("web", installation.TaskUpdate)
	w.tick()
	w.shows("done; Backup updated " + v1 + "; Server updated " + v2 + "; us skipped " + v1 + "; eu skipped " + v1 + "; Console updated " + v2)
}

// A machine that was off while the version failed in its region does not get it when it returns, only when the region is tried again.
func TestAMachineThatReturnsDoesNotGetWhatFailedInItsRegion(t *testing.T) {
	w := newWorld(t)
	w.exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at='epoch' WHERE id='upd-eu-1'`)
	w.start("upd_test_back_1")
	w.does("main", installation.TaskBackup)
	w.does("main", installation.TaskUpdate)
	w.updates("upd-us-1")
	if got := w.asked(); got != "upd-eu-2 to "+v2 {
		t.Fatalf("asked %q", got)
	}
	w.ends("upd-eu-2", "rolled_back", v1)
	w.exec(`UPDATE paperboat.control_tunnel_nodes SET last_heartbeat_at=now()+interval '1 hour' WHERE id='upd-eu-1'`)
	w.tick()
	if got := w.asked(); got != "" {
		t.Fatalf("asked %q, though the version failed in that region\n%s", got, w)
	}
	if _, err := w.s.UpdateRegion(t.Context(), operator, "eu"); err != nil {
		t.Fatal(err)
	}
	w.updates("upd-eu-1")
	w.updates("upd-eu-2")
}

func TestAShortStopIsAskedForFirst(t *testing.T) {
	w := newWorld(t)
	w.room = installation.Room{MemoryNeeded: 2, MemoryFree: 1}
	w.ask("main", nil)
	var short *NeedsShortStop
	if _, err := w.s.Start(t.Context(), Start{Version: v2, By: operator}); !errors.As(err, &short) {
		t.Fatalf("no room for two servers: %v", err)
	}
	if _, err := w.s.Start(t.Context(), Start{RunID: "upd_test_short_1", Version: v2, By: operator, ShortStop: true}); err != nil {
		t.Fatal(err)
	}
	w.does("main", installation.TaskBackup)
	if task := w.ask("main", nil); task == nil || !task.ShortStop {
		t.Fatalf("the server's task: %+v", task)
	}
	w.exec(`DELETE FROM paperboat.installation_updates`)
	w.room = installation.Room{DiskNeeded: 2, DiskFree: 1}
	w.ask("main", nil)
	var not *NotReady
	if _, err := w.s.Start(t.Context(), Start{Version: v2, By: operator, ShortStop: true}); !errors.As(err, &not) {
		t.Fatalf("no disk space: %v", err)
	}
}
