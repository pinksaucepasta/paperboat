package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/installation"
)

const hour, day = time.Hour, 24 * time.Hour

var testNow = time.Unix(1_800_000_000, 0).UTC()

func ago(d time.Duration) float64 { return float64(testNow.Add(-d).Unix()) }

func copies(full, diff time.Duration) []copyOf {
	return []copyOf{{full: true, stop: testNow.Add(-full)}, {stop: testNow.Add(-diff)}}
}

// good is a healthy sample: archived a minute ago, 1 GiB of WAL on a 40 GiB disk, diff 5 h
// and full 3 days old.
func good(change func(*sample)) sample {
	s := sample{now: testNow, archived: ago(time.Minute), statsReset: 1, walBytes: 1 << 30, diskBytes: 40 << 30, written: true,
		places: []placeSample{{backups: copies(3*day, 5*hour)}}}
	if change != nil {
		change(&s)
	}
	return s
}

var daily = Backups{BackupPlan: installation.BackupPlan{Schedule: "0 1 * * *", AnySecond: true}}

func TestProblems(t *testing.T) {
	old := memory{FailedCount: 2, StatsReset: 1}
	healthy := memory{StatsReset: 1}
	cases := []struct {
		name  string
		s     sample
		old   memory
		b     Backups
		check string
		want  string // "" for no problem at all
	}{
		{"healthy", good(nil), healthy, daily, "", ""},
		{"never archived", good(func(s *sample) { s.archived = 0 }), old, daily, "backup_archiver", "no WAL has been archived yet"},
		{"stale", good(func(s *sample) { s.archived = ago(61 * time.Minute) }), old, daily, "backup_archiver", "last WAL archived 1.0 h ago"},
		{"stale, nothing written", good(func(s *sample) { s.archived, s.written = ago(5*hour), false }), old, daily, "", ""},
		{"stale without any second", good(func(s *sample) { s.archived = ago(5 * hour) }), old, Backups{BackupPlan: installation.BackupPlan{Schedule: "0 1 * * *"}}, "", ""},
		{"stale, at the bound", good(func(s *sample) { s.archived = ago(hour) }), old, daily, "", ""},
		{"failing", good(func(s *sample) { s.lastFailed, s.failedCount, s.archived = ago(30*time.Second), 2, ago(90*time.Second) }), old, daily, "backup_archiver", "fails since"},
		{"old failure", good(func(s *sample) { s.lastFailed, s.failedCount = ago(10*time.Minute), 2 }), old, daily, "", ""},
		{"count grew", good(func(s *sample) { s.failedCount = 5 }), old, daily, "backup_archiver", "grew from 2 to 5"},
		{"one short", good(func(s *sample) { s.failedCount = 4 }), old, daily, "", ""},
		{"stats reset", good(func(s *sample) { s.failedCount, s.statsReset = 9, 2 }), old, daily, "", ""},
		{"wal at 20%", good(func(s *sample) { s.walBytes = 8 << 30 }), healthy, daily, "", ""},
		{"wal above", good(func(s *sample) { s.walBytes = 81 << 30 / 10 }), healthy, daily, "backup_wal", "8.1 GiB, 20%"},
		{"unknown disk", good(func(s *sample) { s.diskBytes = 0 }), healthy, daily, "", ""},
		{"unreadable", good(func(s *sample) { s.places[0].code = 99 }), healthy, daily, "backup_fresh", "cannot be reached"},
		{"empty", good(func(s *sample) { s.places[0] = placeSample{code: 2} }), healthy, daily, "backup_fresh", "no backup yet"},
		{"newest too old", good(func(s *sample) { s.places[0].backups = copies(3*day, 30*hour+time.Second) }), healthy, daily, "backup_fresh", "newest backup is 30.0 h old"},
		{"at the bounds", good(func(s *sample) { s.places[0].backups = copies(8*day, 30*hour) }), healthy, daily, "", ""},
		{"full too old", good(func(s *sample) { s.places[0].backups = copies(8*day+time.Second, 5*hour) }), healthy, daily, "backup_fresh", "full backup is 192.0 h old"},
		{"no full", good(func(s *sample) { s.places[0].backups = []copyOf{{stop: testNow}} }), healthy, daily, "backup_fresh", "no full backup"},
		{"hourly allows 3 h", good(func(s *sample) { s.places[0].backups = copies(day, 3*hour) }), healthy, Backups{BackupPlan: installation.BackupPlan{Schedule: "0 * * * *"}}, "", ""},
		{"hourly over 3 h", good(func(s *sample) { s.places[0].backups = copies(day, 3*hour+time.Minute) }), healthy, Backups{BackupPlan: installation.BackupPlan{Schedule: "0 * * * *"}}, "backup_fresh", "newest backup"},
		{"weekly allows a week", good(func(s *sample) { s.places[0].backups = copies(7*day+6*hour, 7*day+6*hour) }), healthy, Backups{BackupPlan: installation.BackupPlan{Schedule: "0 1 * * 0"}}, "", ""},
		{"second place", good(func(s *sample) { s.places = append(s.places, placeSample{code: 99}) }), healthy, daily, "backup_fresh", "second place: the backup place cannot"},
	}
	for _, c := range cases {
		got := problems(c.s, c.old, limitsFor(c.b))
		if c.want == "" {
			if len(got) != 0 {
				t.Errorf("%s: %v", c.name, got)
			}
		} else if !strings.Contains(got[c.check], c.want) {
			t.Errorf("%s: %s = %q, want %q", c.name, c.check, got[c.check], c.want)
		}
	}
}

func TestInfoPerPlace(t *testing.T) {
	s, err := parseInfo(`[{"name":"paperboat","status":{"code":4,"message":"different across repos"},
	 "repo":[{"key":1,"status":{"code":0}},{"key":2,"status":{"code":99}}],
	 "backup":[{"type":"full","timestamp":{"start":1,"stop":100},"database":{"id":1,"repo-key":1}}]}]`)
	if err != nil {
		t.Fatal(err)
	}
	got := s.places(2)
	if got[0].code != 0 || len(got[0].backups) != 1 || !got[0].backups[0].full || got[1].code != 99 || len(got[1].backups) != 0 {
		t.Fatalf("%+v", got)
	}
	if _, err := parseInfo(`[]`); err == nil {
		t.Error("an empty list is not a healthy one")
	}
	if places := (stanza{}).places(1); places[0].code == 0 {
		t.Error("a repository nothing is known about is not fine")
	}
}

func TestStateAndMemory(t *testing.T) {
	var m memory
	if got := buildState(m, map[string]string{}, testNow); got.FailedAt != "" || got.LastGoodAt != "" || got.CheckedAt != "2027-01-15T08:00:00Z" {
		t.Fatalf("%+v", got)
	}
	// What is reported to the server reads the same file: an empty time in it would drop the whole report of the backups.
	written, _ := json.Marshal(buildState(m, map[string]string{}, testNow))
	var read installation.Backup
	if err := json.Unmarshal(written, &read); err != nil || read.FailedAt != nil || read.LastGoodAt != nil || !read.CheckedAt.Equal(testNow) {
		t.Fatalf("%s is read as %+v, %v", written, read, err)
	}
	m.record("verify", errors.New("raw output with a host name"), testNow.Add(-hour))
	m.record("backup auto", errors.New("x"), testNow)
	if got := buildState(m, nil, testNow); got.Message != "The last backup did not finish." || got.FailedAt == "" {
		t.Fatalf("%+v", got)
	}
	m.record("backup full", nil, testNow)
	if got := buildState(m, nil, testNow); got.Message != "The stored backups did not pass their check." {
		t.Fatalf("a full backup settles the failed one, the failed check stays: %+v", got)
	}
}

func TestDropTime(t *testing.T) {
	log := "2026-12-24 01:00:00.123 P01   INFO: pushed WAL file\n" +
		"2026-12-24 02:00:00.000 P00   WARN: dropped WAL file '000000010000000000000001' because archive queue exceeded 1GB\n" +
		"2026-12-24 01:30:00.000 P00   WARN: dropped WAL file '000000010000000000000000' because archive queue exceeded 1GB\n" +
		"short dropped WAL file\n"
	if got := dropTime(log); got != "2026-12-24 02:00:00.000" {
		t.Fatalf("got %q", got)
	}
	if got := dropTime("2026-12-24 01:00:00.123 P01   INFO: fine"); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestVerifyResult(t *testing.T) {
	if verifyResult("stanza: paperboat\nstatus: ok\n") != nil || verifyResult("stanza: paperboat\nstatus: error\n") == nil {
		t.Fatal("pgBackRest only says that files are damaged")
	}
}

func TestForeignConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pgbackrest.conf")
	for text, ok := range map[string]bool{"[global]\n[paperboat]\n": true, "# [main]\n[global:archive-push]\n": true, "[global]\n[main]\npg1-path=/x\n": false} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := refuseForeignConfig(path, path+".missing"); (err == nil) != ok {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestClusterList(t *testing.T) {
	ours, taken := findCluster("15 main      5432 down postgres /a /b\n17 paperboat 5433 online postgres /c /d\n\n")
	if ours != 5433 || len(taken) != 2 {
		t.Fatal(ours, taken)
	}
	if ours, _ := findCluster("16 paperboat 5432 online postgres /a /b"); ours != 0 {
		t.Fatal("another version's cluster is not ours")
	}
}

func TestMemorySettings(t *testing.T) {
	for _, c := range []struct {
		total uint64
		alone bool
		want  string
	}{
		{2 << 30, false, "shared_buffers = 256MB\neffective_cache_size = 1024MB\nmaintenance_work_mem = 64MB\n"},
		{512 << 20, false, "shared_buffers = 128MB\neffective_cache_size = 256MB\nmaintenance_work_mem = 64MB\n"},
		{64 << 30, false, "shared_buffers = 2048MB\neffective_cache_size = 32768MB\nmaintenance_work_mem = 512MB\n"},
		{8 << 30, true, "shared_buffers = 2048MB\neffective_cache_size = 4096MB\nmaintenance_work_mem = 256MB\n"},
	} {
		if got := memorySettings(c.total, c.alone); got != c.want {
			t.Errorf("%d %v: %q", c.total, c.alone, got)
		}
	}
}

func TestPgHBA(t *testing.T) {
	got := pgHBA([]netip.Addr{netip.MustParseAddr("192.0.2.7"), netip.MustParseAddr("2001:db8::1"), netip.MustParseAddr("::ffff:192.0.2.8")}, dbName, trackerDB)
	for _, line := range []string{"hostssl paperboat paperboat 192.0.2.7/32 scram-sha-256", "hostssl paperboat paperboat 2001:db8::1/128 scram-sha-256",
		"hostssl paperboat paperboat 192.0.2.8/32 scram-sha-256", "hostssl glitchtip glitchtip 192.0.2.7/32 scram-sha-256"} {
		if !strings.Contains(got, line+"\n") {
			t.Errorf("missing %q in\n%s", line, got)
		}
	}
	if guest := pgHBA([]netip.Addr{netip.MustParseAddr("192.0.2.9")}, trackerDB); !strings.Contains(guest, "hostssl glitchtip glitchtip 192.0.2.9/32 scram-sha-256\n") || strings.Contains(guest, "hostssl paperboat") {
		t.Errorf("the tracker's machine gets into more than its own database:\n%s", guest)
	}
	if strings.Contains(got, "0.0.0.0") || strings.Contains(pgHBA(nil), "hostssl") {
		t.Errorf("nothing wider than the machines:\n%s", got)
	}
}

func TestTrackerDSN(t *testing.T) {
	u, err := url.Parse(dsn("theirs", "2001:db8::1", 5433, "verify-full"))
	if err != nil {
		t.Fatal(err)
	}
	if got := trackerDSN(*u, "own"); got != "postgres://glitchtip:own@[2001:db8::1]:5433/glitchtip?sslmode=verify-full" {
		t.Error(got)
	}
}

func TestParseExisting(t *testing.T) {
	const remote = `postgres://app:p%3Aw%5C@db.example.test:6432/boat`
	const env = "PGCONNECT_TIMEOUT=15 PGDATABASE=boat PGHOST=db.example.test PGPORT=6432%s PGUSER=app"
	for given, tls := range map[string]string{ // the owner's choice, and the authorities the server's driver takes
		"":                                         " PGSSLROOTCERT=/nonexistent",
		"?sslrootcert=/ca.crt":                     " PGSSLROOTCERT=/nonexistent",
		"?sslrootcert=system":                      " PGSSLROOTCERT=system",
		"?sslmode=disable":                         " PGSSLMODE=disable PGSSLROOTCERT=/nonexistent",
		"?sslmode=allow":                           " PGSSLMODE=allow PGSSLROOTCERT=/nonexistent",
		"?sslmode=prefer&sslrootcert=/ca.crt":      " PGSSLMODE=prefer PGSSLROOTCERT=/nonexistent",
		"?sslmode=require":                         " PGSSLMODE=require PGSSLROOTCERT=/nonexistent",
		"?sslmode=require&sslrootcert=/ca.crt":     " PGSSLMODE=require PGSSLROOTCERT=/ca.crt",
		"?sslmode=verify-ca":                       " PGSSLMODE=verify-ca PGSSLROOTCERT=/etc/ssl/certs/ca-certificates.crt",
		"?sslmode=verify-full":                     " PGSSLMODE=verify-full PGSSLROOTCERT=system",
		"?sslmode=verify-ca&sslrootcert=/ca.crt":   " PGSSLMODE=verify-ca PGSSLROOTCERT=/ca.crt",
		"?sslmode=verify-full&sslrootcert=/ca.crt": " PGSSLMODE=verify-full PGSSLROOTCERT=/ca.crt",
	} {
		got, err := parseExisting(remote + given)
		if err != nil {
			t.Fatal(err)
		}
		if line := strings.Join(got.env, " "); line != fmt.Sprintf(env, tls) || got.pass != `*:*:*:*:p\:w\\`+"\n" {
			t.Errorf("%s: %q %q", given, line, got.pass)
		}
	}
	for _, local := range []string{"postgres://a:b@127.0.0.1/d?sslmode=disable", "postgres://a:b@localhost/d", "postgres://a:b@[::1]/d"} {
		if _, err := parseExisting(local); err != nil {
			t.Errorf("%s: %v", local, err)
		}
	}
	for bad, want := range map[string]string{
		"host=db user=a password=hunter2": "give the database as", "postgres://db.example.test/boat": "give the database as",
		"mysql://a:b@h/d": "give the database as", "postgres://a:hunter2@h/": "give the database as",
		"postgres://a:hunter2@h/d?options=-cx": "not supported", "postgres://a:hunter2%0A@h/d": "line break",
		remote + "?sslmode=verify-full&sslmode=disable": "twice", remote + "?host=127.0.0.1": "twice", remote + "?password=hunter2": "twice",
		remote + "?sslmode=verify-full;x": "give the database as", "postgres://a:hunter2@/d?host=/run": "one name", "postgres://a:hunter2@/d?host=h,i": "one name",
	} {
		_, err := parseExisting(bad)
		if err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestLastErrorNamesTheFaultNotTheHint(t *testing.T) {
	for printed, want := range map[string]string{
		"psql: error: connection to server at \"127.0.0.1\", port 5433 failed: Connection refused\n\tIs the server running on that host and accepting TCP/IP connections?": "error: connection to server at \"127.0.0.1\", port 5433 failed: Connection refused",
		"notice\nERROR: no such table": "ERROR: no such table",
		"":                             "",
	} {
		if got := lastError("psql", printed); got != want {
			t.Errorf("lastError(%q) = %q, want %q", printed, got, want)
		}
	}
}

func TestJudgeExisting(t *testing.T) {
	for out, want := range map[string]string{
		"170004 t f 0\n": "", "180000 t t 80": "", "160003 t f 0": "17 or newer", "170000 f f 0": "may not make tables",
		"170000 t f 3": "not empty", "nonsense": "unexpected",
	} {
		err := judgeExisting(out)
		if (err == nil) != (want == "") || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: %v", out, err)
		}
	}
}

func TestUninstallKeepsDataOfARestore(t *testing.T) {
	data := filepath.Join(t.TempDir(), "paperboat")
	replaced, unfinished := data+".replaced-20261224T010000Z", data+".before-restore"
	for _, dir := range []string{data, replaced, unfinished} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := refuseUnfinishedRestore(data); err == nil || err.Error() != "finish or undo the restore first" {
		t.Fatal("an unfinished restore must stop uninstall:", err)
	}
	if err := os.Remove(unfinished); err != nil {
		t.Fatal(err)
	}
	if err := refuseUnfinishedRestore(data); err != nil {
		t.Fatal(err)
	}
	if err := removeReplaced(data); err != nil {
		t.Fatal(err)
	}
	if exists(replaced) || !exists(data) {
		t.Fatal("only the replaced copies go")
	}
}

func TestARestartIsPassedOn(t *testing.T) {
	bin, told, previous := t.TempDir(), 0, Restarted
	t.Cleanup(func() { Restarted = previous })
	Restarted = func(context.Context) { told++ }
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, c := range []struct {
		exit string
		told int
	}{{"0", 1}, {"1", 1}} {
		if err := os.WriteFile(filepath.Join(bin, "pg_ctlcluster"), []byte("#!/bin/sh\nexit "+c.exit+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := Restart(t.Context()); (err == nil) != (c.exit == "0") || told != c.told {
			t.Fatalf("exit %s: error %v, told %d times", c.exit, err, told)
		}
	}
}
