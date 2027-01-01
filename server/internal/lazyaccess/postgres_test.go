package lazyaccess

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/nativeprivateaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

func TestPolicyPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() }) // the first cleanup runs last: later cleanups still use store
	if os.Getenv("PAPERBOAT_TEST_SCHEMA_READY") != "1" {
		if err = db.Migrate(ctx, store); err != nil {
			t.Fatal(err)
		}
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner := "usr_lazy_" + suffix
	machine := "mach_lazy_" + suffix
	environment := "env_lazy_" + suffix
	now := time.Now().UTC().Truncate(time.Microsecond)
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.lazy_access_policies WHERE account_id=$1`, owner)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.user_machines WHERE id=$1`, machine)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, owner)
	})
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@test.invalid','active')`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,installation_generation) VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',4)`, machine, owner, environment); err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(store, "tunnel.example.test")
	if err != nil {
		t.Fatal(err)
	}
	svc.now = func() time.Time { return now }
	in := UpsertRequest{MachineID: machine, Target: Target{Scheme: "http", Address: "127.0.0.1:3210"}, AccessMode: "private", ExpiresAt: now.Add(time.Hour)}
	p, err := svc.Upsert(ctx, owner, in)
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	// A policy change wakes the host (config topic) instead of waiting for its heartbeat.
	topic := func() (n int) {
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(max(generation),0) FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='config'`, machine).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	afterCreate := topic()
	if afterCreate < 1 {
		t.Fatal("creating a lazy policy did not wake the host")
	}
	if !regexp.MustCompile(`^[a-z]+-[a-z]+-[a-z]+-[0-9]{4}[.]tunnel[.]example[.]test$`).MatchString(p.Hostname) || p.InstallationGeneration != 4 || p.Generation != 1 {
		t.Fatalf("policy=%#v", p)
	}
	if got, err := svc.Get(ctx, owner, p.ID); err != nil || got.Hostname != p.Hostname {
		t.Fatalf("get=%#v err=%v", got, err)
	}
	svc.now = func() time.Time { return now.Add(2 * time.Hour) }
	if got, err := svc.Get(ctx, owner, p.ID); err != nil || got.Hostname != p.Hostname {
		t.Fatalf("expired reservation is not inspectable: %v", err)
	}
	if listed, err := svc.List(ctx, owner); err != nil || len(listed) != 1 || listed[0].ID != p.ID {
		t.Fatalf("an expired policy must stay listed so its ID is recoverable: %#v %v", listed, err)
	}
	svc.now = func() time.Time { return now }
	in.ID = p.ID
	in.ExpectedGeneration = 1
	in.AccessMode = "team"
	in.Target.Scheme = "https"
	updated, err := svc.Upsert(ctx, owner, in)
	if err != nil || updated.Generation != 2 || updated.Target.Scheme != "https" {
		t.Fatalf("update=%#v err=%v", updated, err)
	}
	if _, err = svc.Upsert(ctx, owner, in); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale update err=%v", err)
	}
	if _, err = store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET installation_generation=5 WHERE id=$1`, machine); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Get(ctx, owner, p.ID); !errors.Is(err, ErrDenied) {
		t.Fatalf("old installation remained approved: %v", err)
	}
	in.ExpectedGeneration = 2
	reapproved, err := svc.Upsert(ctx, owner, in)
	if err != nil || reapproved.Generation != 3 || reapproved.InstallationGeneration != 5 || reapproved.Hostname != p.Hostname {
		t.Fatalf("reapproval=%#v err=%v", reapproved, err)
	}
	if topic() <= afterCreate {
		t.Fatal("updating a lazy policy did not wake the host")
	}
	beforeDelete := topic()
	if err = svc.Delete(ctx, owner, p.ID, 3); err != nil {
		t.Fatal(err)
	}
	if topic() <= beforeDelete {
		t.Fatal("deleting a lazy policy did not wake the host")
	}
	if _, err = svc.Get(ctx, owner, p.ID); !errors.Is(err, ErrDenied) {
		t.Fatalf("tombstone get err=%v", err)
	}
	var retained int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.lazy_access_policies WHERE id=$1 AND deleted_at IS NOT NULL`, p.ID).Scan(&retained); err != nil || retained != 1 {
		t.Fatalf("tombstone=%d err=%v", retained, err)
	}
	type policyRow struct {
		event   string
		port    string
		changes []audit.Change
	}
	rows, err := store.SQL().QueryContext(ctx, `SELECT event_type,actor_type,coalesce(actor_user_id,''),result,resource_type,coalesce(metadata->>'port',''),coalesce(changes::text,'[]')
 FROM paperboat.audit_events WHERE resource_id=$1 AND event_type IN ('machine.browser_access_changed','machine.browser_access_removed') ORDER BY cursor_sequence`, machine)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []policyRow
	for rows.Next() {
		var r policyRow
		var actorType, actorID, result, resourceType, rawChanges string
		if err = rows.Scan(&r.event, &actorType, &actorID, &result, &resourceType, &r.port, &rawChanges); err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal([]byte(rawChanges), &r.changes); err != nil {
			t.Fatal(err)
		}
		if actorType != "user" || actorID != owner || result != "success" || resourceType != "user_machine" {
			t.Fatalf("%s row = actor_type=%q actor_user_id=%q result=%q resource_type=%q", r.event, actorType, actorID, result, resourceType)
		}
		got = append(got, r)
	}
	want := []policyRow{
		{event: "machine.browser_access_changed", port: "http://127.0.0.1:3210", changes: []audit.Change{
			{Field: "port", Before: "", After: "http://127.0.0.1:3210"},
			{Field: "access", Before: "", After: "private"},
		}},
		{event: "machine.browser_access_changed", port: "https://127.0.0.1:3210", changes: []audit.Change{
			{Field: "port", Before: "http://127.0.0.1:3210", After: "https://127.0.0.1:3210"},
			{Field: "access", Before: "private", After: "team"},
		}},
		{event: "machine.browser_access_changed", port: "https://127.0.0.1:3210"},
		{event: "machine.browser_access_removed", port: "https://127.0.0.1:3210", changes: []audit.Change{
			{Field: "port", Before: "https://127.0.0.1:3210", After: ""},
			{Field: "access", Before: "team", After: ""},
		}},
	}
	if rows.Err() != nil || fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Fatalf("browser access events:\ngot  %+v\nwant %+v (%v)", got, want, rows.Err())
	}
}

// A team's API token sees and changes the on-demand ports of its person's machines that are in the team, and no other.
func TestTeamTokenPoliciesPostgres(t *testing.T) {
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
	t.Cleanup(func() { store.Close() })
	if err = db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(t.Context(), query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	s := fmt.Sprint(time.Now().UnixNano())
	owner, team, shared, personal := "usr_lazytok_"+s, "lazytok-"+s, "mach_shared_"+s, "mach_personal_"+s
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, owner)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, owner)
	for _, machine := range []string{shared, personal} {
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,installation_generation) VALUES($1,$2,$1,'linux','amd64','/workspace','online','occupied',1)`, machine, owner)
	}
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team, shared, owner)
	service, err := NewService(store, "tunnel.example.test")
	if err != nil {
		t.Fatal(err)
	}
	in := func(machine string) UpsertRequest {
		return UpsertRequest{MachineID: machine, Target: Target{Scheme: "http", Address: "127.0.0.1:3210"}, AccessMode: "private", ExpiresAt: time.Now().Add(time.Hour)}
	}
	token := auth.WithAPIToken(workspace.WithPin(t.Context(), workspace.Scope{ID: team, TeamID: team}), "apitok_"+s)
	if _, err := service.Upsert(token, owner, in(shared)); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Upsert(token, owner, in(personal)); !errors.Is(err, ErrDenied) {
		t.Errorf("a team's token opens a port of a personal machine: %v", err)
	}
	own, err := service.Upsert(t.Context(), owner, in(personal))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Get(token, owner, own.ID); !errors.Is(err, ErrDenied) {
		t.Errorf("get: %v", err)
	}
	if err := service.Delete(token, owner, own.ID, own.Generation); !errors.Is(err, ErrDenied) {
		t.Errorf("delete: %v", err)
	}
	if list, err := service.List(token, owner); err != nil || len(list) != 1 || list[0].MachineID != shared {
		t.Errorf("a team's token lists %v %v", list, err)
	}
	if list, err := service.List(t.Context(), owner); err != nil || len(list) != 2 {
		t.Errorf("the person lists %v %v", list, err)
	}
}

func TestPolicyRegrantPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if os.Getenv("PAPERBOAT_TEST_SCHEMA_READY") != "1" {
		if err = db.Migrate(context.Background(), store); err != nil {
			t.Fatal(err)
		}
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, machine, environment := "regrant-owner-"+suffix, "regrant-machine-"+suffix, "regrant-env-"+suffix
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@test.invalid','active')`, owner)
	exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$1,$1,'regrant','desktop','linux',ARRAY['machines:connect'],'active',now(),now())`, owner)
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, environment, owner)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,personal_auto_enabled) VALUES($1,$2,$3,'regrant','linux','amd64','/workspace','online','occupied',true,1,false)`, machine, owner, environment)
	svc, err := NewService(store, "tunnel.example.test")
	if err != nil {
		t.Fatal(err)
	}
	input := UpsertRequest{MachineID: machine, Target: Target{Scheme: "http", Address: "127.0.0.1:80"}, AccessMode: "private", ExpiresAt: time.Now().Add(time.Hour)}
	first, err := svc.Upsert(ctx, owner, input)
	if err != nil {
		t.Fatal(err)
	}
	services := machineservices.New(store, "local.example.test")
	now := time.Now().UTC().Truncate(time.Microsecond)
	snapshot := wire.Snapshot{Schema: "paperboat.machine-services/v1", InstallationGeneration: 1, BootID: "boot-regrant-" + suffix, StartedAt: now.Add(-time.Minute), Generation: 1, Services: []wire.Port{{Port: 80, AddressFamily: "ipv4"}}}
	if _, err = services.RecordMachineServices(ctx, environment, machine, snapshot, now); err != nil {
		t.Fatal(err)
	}
	resolver, err := nativeprivateaccess.NewSQLResolver(store)
	if err != nil {
		t.Fatal(err)
	}
	request := nativeprivateaccess.Request{AccountID: owner, UserID: owner, CLIClientSessionID: owner, OperationID: "policy-regrant-test", ResourceKind: "machine_service", ResourceID: machine, RouteID: "tcp:80", Protocol: "tcp"}
	oldGrant, err := resolver.ResolveNativePrivate(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = resolver.MachineServiceCurrent(ctx, request, oldGrant.AccessSessionID, oldGrant); err != nil {
		t.Fatalf("initial grant: %v", err)
	}
	if err = svc.Delete(ctx, owner, first.ID, first.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err = resolver.ResolveNativePrivate(ctx, request); !errors.Is(err, nativeprivateaccess.ErrDenied) {
		t.Fatalf("revoked port: %v", err)
	}
	second, err := svc.Upsert(ctx, owner, input)
	if err != nil {
		t.Fatalf("regrant revoked port: %v", err)
	}
	if second.ID == first.ID || second.Hostname != first.Hostname || second.Generation != 1 {
		t.Fatalf("new identity/stable hostname: first=%+v second=%+v", first, second)
	}
	if _, err = svc.Upsert(ctx, owner, input); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate active grant: %v", err)
	}
	if _, err = svc.Get(ctx, owner, first.ID); !errors.Is(err, ErrDenied) {
		t.Fatalf("revoked policy revived: %v", err)
	}
	if _, err = resolver.MachineServiceCurrent(ctx, request, oldGrant.AccessSessionID, oldGrant); !errors.Is(err, nativeprivateaccess.ErrDenied) {
		t.Fatalf("old grant revived: %v", err)
	}
	freshGrant, err := resolver.ResolveNativePrivate(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if freshGrant.AccessSessionID == oldGrant.AccessSessionID {
		t.Fatal("regrant reused revoked access session")
	}
	if _, err = resolver.MachineServiceCurrent(ctx, request, freshGrant.AccessSessionID, freshGrant); err != nil {
		t.Fatalf("fresh grant: %v", err)
	}
	if err = svc.Delete(ctx, owner, second.ID, second.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err = resolver.MachineServiceCurrent(ctx, request, freshGrant.AccessSessionID, freshGrant); !errors.Is(err, nativeprivateaccess.ErrDenied) {
		t.Fatalf("second withdrawal: %v", err)
	}
	third, err := svc.Upsert(ctx, owner, input)
	if err != nil || third.ID == first.ID || third.ID == second.ID || third.Hostname != first.Hostname {
		t.Fatalf("repeated regrant: %+v %v", third, err)
	}
	if err = svc.Delete(ctx, owner, third.ID, third.Generation); err != nil {
		t.Fatal(err)
	}
	var tombstones, reservations int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.lazy_access_policies WHERE machine_id=$1 AND deleted_at IS NOT NULL`, machine).Scan(&tombstones); err != nil || tombstones != 3 {
		t.Fatalf("retained history: %d %v", tombstones, err)
	}
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.managed_hostnames WHERE resource_kind='machine' AND resource_id=$1 AND port=80 AND hostname=$2`, machine, first.Hostname).Scan(&reservations); err != nil || reservations != 1 {
		t.Fatalf("stable owner reservation: %d %v", reservations, err)
	}
}

// Creates racing in one environment, against the machine heartbeat that rewrites the machine row, all succeed up to the
// cap and the cap holds (the environment advisory lock orders the count and the insert; no SERIALIZABLE conflicts).
func TestUpsertConcurrentCreatesKeepCapPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() }) // the first cleanup runs last: later cleanups still use store
	if os.Getenv("PAPERBOAT_TEST_SCHEMA_READY") != "1" {
		if err = db.Migrate(ctx, store); err != nil {
			t.Fatal(err)
		}
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, machine, environment := "usr_lazycap_"+suffix, "mach_lazycap_"+suffix, "env_lazycap_"+suffix
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.lazy_access_policies WHERE account_id=$1`, owner)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.user_machines WHERE id=$1`, machine)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, owner)
	})
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@test.invalid','active')`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,1)`, machine, owner, environment); err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(store, "tunnel.example.test")
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var writers sync.WaitGroup
	for range 4 {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_, _ = store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET online=true WHERE id=$1`, machine)
			}
		}()
	}
	attempts := machineservices.MaxBrowserPolicies() + 8
	errs := make([]error, attempts)
	var wg sync.WaitGroup
	for i := range attempts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			in := UpsertRequest{MachineID: machine, Target: Target{Scheme: "http", Address: fmt.Sprintf("127.0.0.1:%d", 3000+i)}, AccessMode: "private", ExpiresAt: time.Now().Add(time.Hour)}
			_, errs[i] = svc.Upsert(ctx, owner, in)
		}()
	}
	wg.Wait()
	close(stop)
	writers.Wait()
	created := 0
	for i, e := range errs {
		switch {
		case e == nil:
			created++
		case errors.Is(e, ErrCapacity):
		default:
			t.Fatalf("create %d failed: %v", i, e)
		}
	}
	var stored int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.lazy_access_policies WHERE environment_id=$1 AND deleted_at IS NULL`, environment).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if created != machineservices.MaxBrowserPolicies() || stored != machineservices.MaxBrowserPolicies() {
		t.Fatalf("created %d, stored %d, want %d each", created, stored, machineservices.MaxBrowserPolicies())
	}
	// Expired policies take no place and hold no port: at the limit a new one ends them.
	free := UpsertRequest{MachineID: machine, Target: Target{Scheme: "http", Address: "127.0.0.1:2999"}, AccessMode: "private", ExpiresAt: time.Now().Add(time.Hour)}
	if _, err := svc.Upsert(ctx, owner, free); !errors.Is(err, ErrCapacity) {
		t.Fatalf("one over the limit: %v", err)
	}
	expire := func() {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.lazy_access_policies SET created_at=now()-interval '2 hours',updated_at=now()-interval '2 hours',expires_at=now()-interval '1 second' WHERE environment_id=$1 AND deleted_at IS NULL`, environment); err != nil {
			t.Fatal(err)
		}
	}
	expire()
	first, err := svc.Upsert(ctx, owner, free)
	if err != nil {
		t.Fatalf("beside expired policies: %v", err)
	}
	expire()
	second, err := svc.Upsert(ctx, owner, free)
	if err != nil || second.ID == first.ID || second.Hostname != first.Hostname {
		t.Fatalf("the port of an expired policy: %+v %v", second, err)
	}
	if listed, err := svc.List(ctx, owner); err != nil || len(listed) != 1 || listed[0].ID != second.ID {
		t.Fatalf("policies left: %+v %v", listed, err)
	}
}
