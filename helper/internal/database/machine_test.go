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

// The two halves of deploy/test_selfhost_restore.sh, each in its own container: TestMachineBacksUp on the old machine, TestMachineRestores
// on an empty one with another Linux. They share a folder that holds what a person has: the place of the backups and the recovery key.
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

func testBackups(t *testing.T) Backups {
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

// contents is every row of the database, without the counters a restore raises on purpose (issuer_epoch in backup.sh)
// and the unlogged tables, which PostgreSQL leaves out of every backup (the server fills them again: db.ReserveProofNonce).
func contents(t *testing.T, ctx context.Context) string {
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

	b := testBackups(t)
	if err := TestPlace(ctx, b, machine); err != nil {
		t.Fatal(err)
	}
	for range 2 { // apply runs after every change: the second time does nothing
		if err := SetBackups(ctx, os.Stderr, b, machine, testRelease); err != nil {
			t.Fatal(err)
		}
	}
	insert("after-the-backup") // only in the changes sent since
	expected := contents(t, ctx)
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
	b := testBackups(t)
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
	if got, want := contents(t, ctx), string(must[[]byte](t)(os.ReadFile(testShared+"/expected.sql"))); got != want {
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
