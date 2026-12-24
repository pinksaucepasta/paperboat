package database

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// The parts of deploy/test_selfhost_restore.sh, each in its own container: TestMachineBacksUp on the old machine, TestMachineRestores
// on an empty one with another Linux, and TestMachineGoesBack, where one machine returns to an earlier moment of its own. They share a folder that holds what a person has: the place of the backups and the recovery key.
// The server is the real one (/shared/paperboat-server), so the schema and the keys it makes itself are real too.
const (
	testShared   = "/shared"
	testStateDir = "/var/lib/paperboat-selfhost"
	testRelease  = "1.2.3"
)

func machineTest(t *testing.T, step string) context.Context {
	t.Helper()
	if os.Getenv("PAPERBOAT_TEST_MACHINE") != step {
		t.Skip("run by deploy/test_selfhost_restore.sh")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

// testBackups is the place that the test script made; with folder, another folder there.
func testBackups(t *testing.T, folder string) Backups {
	t.Helper()
	return must[Backups](t)(ParseBackups(func(name string) (string, error) {
		switch name {
		case installation.BackupSchedule:
			return "daily", nil
		case installation.BackupAnySecond:
			return "true", nil
		}
		field, ok := strings.CutPrefix(name, installation.BackupToPrefix)
		if !ok {
			return "", nil
		}
		if field == "PATH" && folder != "" {
			return folder, nil
		}
		value, err := os.ReadFile(filepath.Join(testShared, "place", field))
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return strings.TrimSuffix(string(value), "\n"), err
	}))
}

func server(t *testing.T, dsn, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(testShared+"/paperboat-server", args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/root", "PAPERBOAT_ENV=development", "PAPERBOAT_DATABASE_DSN=" + dsn,
		"PAPERBOAT_STATE_DIRECTORY=" + testStateDir + "/server/data"}
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("paperboat-server %s: %v\n%s", args[0], err, strings.ReplaceAll(string(out), dsn, "(dsn)"))
	}
	return string(out)
}

// allRows is every row of the database, without the counters a restore raises on purpose (issuer_epoch.sql)
// and the unlogged tables, which PostgreSQL leaves out of every backup (the server fills them again: db.ReserveProofNonce).
func allRows(t *testing.T, ctx context.Context) string {
	t.Helper()
	port := must[int](t)(clusterPort())
	dump := must[string](t)(run(ctx, command{user: "postgres", env: []string{"PGPORT=" + strconv.Itoa(port)}}, pgBin+"/pg_dump", "--data-only", "--inserts", "--no-unlogged-table-data", "-d", dbName))
	var keep []string
	for _, line := range strings.Split(dump, "\n") {
		if strings.HasPrefix(line, `\`) || strings.HasPrefix(line, "-- Dumped") || strings.Contains(line, "peer_network_virtual_address_seq") {
			continue // pg_dump's own marks and version, and the raised counter
		}
		keep = append(keep, line)
	}
	return strings.Join(keep, "\n")
}

func TestMachineBacksUp(t *testing.T) {
	ctx := machineTest(t, "backup")
	dsn := must[string](t)(Install(ctx, os.Stderr))
	server(t, dsn, "", "migrate")
	port := must[int](t)(clusterPort())
	insert := func(id string) {
		must[string](t)(psql(ctx, port, dbName, `insert into paperboat.users(id, workos_subject, primary_email, status)
 values ('`+id+`', 'sub_`+id+`', '`+id+`@example.test', 'active');`))
	}
	insert("ärger") // sorted by the built-in locale on both machines
	insert("zebra")

	// What lane 1 puts in: the settings file, the secrets, and the keys the server made itself.
	bundle := Bundle{Release: testRelease, Files: map[string][]byte{"/etc/paperboat/paperboat.env": []byte("PAPERBOAT_DOMAIN=boat.example.test\n")}}
	err := filepath.WalkDir(testStateDir+"/server/data", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		bundle.Files[path], err = os.ReadFile(path)
		return err
	})
	if err != nil || len(bundle.Files) < 3 {
		t.Fatalf("the server made %d files, err %v", len(bundle.Files)-1, err)
	}
	key := must[RecoveryKey](t)(NewRecoveryKey())
	machine := must[MachineKeys](t)(key.MachineKeys())
	if err := SaveMachineKeys(machine); err != nil {
		t.Fatal(err)
	}
	locked := must[[]byte](t)(machine.Lock(bundle))
	server(t, dsn, base64.StdEncoding.EncodeToString(locked), "recovery", "save")

	b := testBackups(t, "")
	if err := TestPlace(ctx, b, machine); err != nil {
		t.Fatal(err)
	}
	for range 2 { // apply runs after every change: the second time does nothing
		if err := SetBackups(ctx, os.Stderr, b, machine, testRelease); err != nil {
			t.Fatal(err)
		}
	}
	insert("after-the-backup") // only in the changes sent since
	expected := allRows(t, ctx)
	must[string](t)(run(ctx, command{user: "postgres"}, "pgbackrest", "--stanza=paperboat", "--log-level-console=error", "check"))
	files := must[[]byte](t)(json.Marshal(bundle.Files))
	for name, content := range map[string][]byte{"key": []byte(key.Text()), "expected.sql": []byte(expected), "expected.files": files} {
		if err := os.WriteFile(filepath.Join(testShared, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMachineRestores(t *testing.T) {
	ctx := machineTest(t, "restore")
	key := must[RecoveryKey](t)(ParseRecoveryKey(string(must[[]byte](t)(os.ReadFile(testShared + "/key")))))
	b := testBackups(t, "")
	must[string](t)(Install(ctx, os.Stderr))
	port := must[int](t)(clusterPort())

	stranger := must[RecoveryKey](t)(NewRecoveryKey())
	if _, err := Points(ctx, os.Stderr, b, stranger); !errors.Is(err, ErrWrongKey) {
		t.Errorf("a wrong recovery key: %v", err)
	}
	list := must[[]Point](t)(Points(ctx, os.Stderr, b, key))
	if p := list[0]; len(list) != 1 || p.People != 2 || p.Computers != 0 || p.Release != testRelease {
		t.Errorf("the backups are shown as %+v", list)
	}
	if _, err := Restore(ctx, os.Stderr, b, key, list[0].Time.Add(-time.Hour)); err == nil {
		t.Error("restored to before the first backup")
	}

	must[string](t)(psql(ctx, port, dbName, "create table precious (id int); insert into precious values (1);"))
	if _, err := Restore(ctx, os.Stderr, b, key, time.Time{}); err == nil {
		t.Fatal("restored over a database that holds data")
	}
	if n := must[string](t)(psql(ctx, port, dbName, "select count(*) from precious;")); n != "1" {
		t.Fatalf("the refused restore changed the data: %s", n)
	}
	must[string](t)(psql(ctx, port, dbName, "drop table precious;"))

	// Given up once: the empty database is back, and the backups are as they were.
	r := must[*Restored](t)(Restore(ctx, os.Stderr, b, key, time.Time{}))
	if err := SetBackups(ctx, os.Stderr, Backups{}, MachineKeys{}, testRelease); err == nil {
		t.Error("backups were turned off in an unfinished restore")
	}
	if err := r.Undo(ctx, os.Stderr); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadMachineKeys(); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a restore that was given up left its keys: %v", err)
	}
	if n := must[string](t)(psql(ctx, port, dbName, "select count(*) from pg_namespace where nspname = 'paperboat';")); n != "0" {
		t.Fatal("undo left the restored database")
	}

	r = must[*Restored](t)(Restore(ctx, os.Stderr, b, key, time.Time{}))
	if r.Bundle.Release != testRelease {
		t.Errorf("release %q", r.Bundle.Release)
	}
	if err := r.Bundle.Write("/etc/paperboat", testStateDir); err != nil {
		t.Fatal(err)
	}
	onDisk := map[string][]byte{}
	for path := range r.Bundle.Files {
		onDisk[path] = must[[]byte](t)(os.ReadFile(path))
	}
	if !bytes.Equal(must[[]byte](t)(json.Marshal(onDisk)), must[[]byte](t)(os.ReadFile(testShared+"/expected.files"))) {
		t.Error("the keys and settings differ from the old machine's")
	}
	if got, want := allRows(t, ctx), string(must[[]byte](t)(os.ReadFile(testShared+"/expected.sql"))); got != want {
		_ = os.WriteFile(testShared+"/got.sql", []byte(got), 0o600)
		t.Error("the restored database differs from the old machine's (diff expected.sql got.sql)")
	}
	dsn := must[string](t)(Install(ctx, os.Stderr)) // the database's user gets this machine's password
	server(t, dsn, "", "migrate")                   // the real server opens it, with the restored keys
	if err := r.Accept(ctx, os.Stderr); err != nil {
		t.Fatal(err)
	}
	machine := must[MachineKeys](t)(LoadMachineKeys())
	if err := SetBackups(ctx, os.Stderr, b, machine, testRelease); err != nil {
		t.Fatal(err)
	}
	if list = must[[]Point](t)(Points(ctx, os.Stderr, b, key)); len(list) != 2 {
		t.Errorf("%d backups after the first one of the new machine", len(list))
	}
	if _, err := Restore(ctx, os.Stderr, b, key, time.Time{}); err == nil {
		t.Error("a second restore replaced the restored database")
	}
}

// One machine goes back in time: given up, broken in each way that needs a real PostgreSQL, and accepted. What fails at each single step
// is TestARestoreThatFailsAnywhereReturnsToTheDatabase.
func TestMachineGoesBack(t *testing.T) {
	ctx := machineTest(t, "back")
	dsn := must[string](t)(Install(ctx, os.Stderr))
	server(t, dsn, "", "migrate")
	live := thisMachine{must[int](t)(clusterPort())}
	ask := func(sql string) string {
		t.Helper()
		return must[string](t)(live.query(ctx, dbName, sql))
	}
	insert := func(id string) {
		t.Helper()
		ask(`insert into paperboat.users(id, workos_subject, primary_email, status) values ('` + id + `', 'sub_` + id + `', '` + id + `@example.test', 'active');`)
	}
	expect := func(when, users string) {
		t.Helper()
		if got := ask("select string_agg(id, ',' order by id) from paperboat.users;"); got != users {
			t.Fatalf("%s: the database holds %q, want %q", when, got, users)
		}
	}
	timeline := func() string { ask("checkpoint;"); return ask("select timeline_id from pg_control_checkpoint();") }
	insert("a-first")
	key := must[RecoveryKey](t)(NewRecoveryKey())
	keys := must[MachineKeys](t)(key.MachineKeys())
	if err := SaveMachineKeys(keys); err != nil {
		t.Fatal(err)
	}
	if err := SetBackups(ctx, os.Stderr, testBackups(t, "/home/repo/goes-back"), keys, testRelease); err != nil {
		t.Fatal(err)
	}
	insert("b-kept")
	time.Sleep(time.Second)
	at := must[time.Time](t)(databaseTime(ctx, live)).Truncate(time.Second)
	time.Sleep(time.Second)
	insert("c-late")
	all, early := "a-first,b-kept,c-late", "a-first,b-kept"

	// The restore test: of now, and of a moment.
	must[contents](t)(testRestore(ctx, os.Stderr, time.Time{}))
	if got := must[contents](t)(testRestore(ctx, os.Stderr, at)); got.Users != 2 {
		t.Fatalf("the copy of %s holds %s", at, got)
	}
	if exists("/var/lib/postgresql/restoretest") {
		t.Fatal("the restore test left its copy")
	}

	// Refused: a connected server, and a moment before the first backup. The database runs on.
	started := ask("select pg_postmaster_start_time();")
	busy, hangUp := context.WithCancel(ctx)
	gone := make(chan struct{})
	go func() { defer close(gone); _, _ = live.query(busy, dbName, "select pg_sleep(600);") }()
	for ask("select count(*) from pg_stat_activity where query like 'select pg_sleep%' and pid <> pg_backend_pid();") == "0" {
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := GoBack(ctx, os.Stderr, at); !errors.Is(err, ErrDatabaseInUse) {
		t.Fatalf("with a connected server: %v", err)
	}
	hangUp()
	<-gone
	ask("select pg_terminate_backend(pid) from pg_stat_activity where query like 'select pg_sleep%' and pid <> pg_backend_pid();")
	if _, err := GoBack(ctx, os.Stderr, at.AddDate(-1, 0, 0)); err == nil {
		t.Fatal("went back to before the first backup")
	}
	if ask("select pg_postmaster_start_time();") != started {
		t.Fatal("a refused restore stopped the database")
	}
	ask("select pg_sleep(1);") // the ended connection leaves

	// Given up: the present state is back, and nothing of the other one is at the backup place.
	before := timeline()
	r := must[*Restored](t)(GoBack(ctx, os.Stderr, at))
	expect("back in time", early)
	if ask("show archive_mode;") != "off" {
		t.Fatal("a restore that is not accepted archives")
	}
	if ask("select coalesce(min(config_generation), 1048577) > 1048576 and (select last_value from paperboat.peer_network_virtual_address_seq) > 1048576 from paperboat.peer_network_identities;") != "t" {
		t.Fatal("the counters were not raised")
	}
	if _, err := GoBack(ctx, os.Stderr, time.Time{}); !errors.Is(err, ErrRestoreUnfinished) {
		t.Fatalf("a second restore over an unfinished one: %v", err)
	}
	if err := backup(ctx, os.Stderr, testRelease, "diff"); !errors.Is(err, ErrRestoreUnfinished) {
		t.Fatalf("a backup of an unfinished restore: %v", err)
	}
	undo := func(r *Restored) {
		t.Helper()
		if err := r.Undo(ctx, os.Stderr); err != nil {
			t.Fatal(err)
		}
		expect("after undo", all)
	}
	undo(r)
	if now := timeline(); now != before {
		t.Fatalf("timeline %s after undo, was %s", now, before)
	}
	if err := changesArrive(ctx, os.Stderr); err != nil {
		t.Fatal(err)
	}

	// Stopped while pgBackRest works: it returns by itself. The writer sees the restore's own words and ends its context.
	stopped, stop := context.WithCancel(ctx)
	_, err := GoBack(stopped, writerFunc(func(p []byte) {
		if bytes.Contains(p, []byte("restore command begin")) {
			stop()
		}
	}), at)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("a restore that was stopped: %v", err)
	}
	expect("after a stopped restore", all)

	// An undo that was cut off halfway goes on where it was, and one more has nothing to undo.
	r = must[*Restored](t)(GoBack(ctx, os.Stderr, at))
	if err := errors.Join(live.stop(ctx, true), live.rename(dataDir, dataDir+".given-up")); err != nil {
		t.Fatal(err)
	}
	undo(r)
	if err := r.Undo(ctx, os.Stderr); !errors.Is(err, ErrNoUnfinishedRestore) {
		t.Fatalf("a second undo: %v", err)
	}

	// Two at once: one works, and the other does not disturb it.
	type result struct {
		r   *Restored
		err error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() { r, err := GoBack(ctx, os.Stderr, time.Time{}); results <- result{r, err} }()
	}
	one, two := <-results, <-results
	if one.err != nil {
		one, two = two, one
	}
	if one.err != nil || !errors.Is(two.err, ErrRestoreRunning) && !errors.Is(two.err, ErrRestoreUnfinished) {
		t.Fatalf("two restores at once: %v and %v", one.err, two.err)
	}
	expect("the newest state", all)

	// Accepted: the other one is kept, archiving goes on, and an older backup still leads to what is written now.
	if err := one.r.Accept(ctx, os.Stderr); err != nil {
		t.Fatal(err)
	}
	if kept := must[[]string](t)(filepath.Glob(dataDir + ".replaced-*")); len(kept) != 1 || !complete(kept[0]) {
		t.Fatalf("kept: %v", kept)
	}
	insert("d-new")
	time.Sleep(time.Second)
	later := must[time.Time](t)(databaseTime(ctx, live)).Truncate(time.Second)
	if got := must[contents](t)(testRestore(ctx, os.Stderr, later)); got.Users != 4 {
		t.Fatalf("over the change of timeline the copy holds %s", got)
	}
	if err := verify(ctx, os.Stderr); err != nil {
		t.Fatal(err)
	}
	if err := backup(ctx, os.Stderr, testRelease, autoBackup); err != nil {
		t.Fatal(err)
	}
	if list := must[stanza](t)(repositories(ctx)); list.Backup[len(list.Backup)-1].Type != "diff" {
		t.Fatalf("the automatic backup after a full one is %q", list.Backup[len(list.Backup)-1].Type)
	}
	// To before the accepted restore, from its first backup.
	r = must[*Restored](t)(GoBack(ctx, os.Stderr, at))
	expect("back over the change of timeline", early)
	if err := r.Accept(ctx, os.Stderr); err != nil {
		t.Fatal(err)
	}
	expect("for good", early)
}

type writerFunc func([]byte)

func (f writerFunc) Write(p []byte) (int, error) { f(p); return len(p), nil }
