package containers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The server, edge and relay get one rule: the same driver, each with its own tag, or the same rotation.
func TestContainerLoggingIsOneRuleForServerEdgeAndRelay(t *testing.T) {
	for _, c := range []struct {
		journald  bool
		component string
		want      []string
	}{
		{true, "server", []string{"--log-driver", "journald", "--log-opt", "tag=paperboat-server"}},
		{true, "tunnel", []string{"--log-driver", "journald", "--log-opt", "tag=paperboat-edge"}},
		{true, "edge", []string{"--log-driver", "journald", "--log-opt", "tag=paperboat-edge"}},
		{true, "relay", []string{"--log-driver", "journald", "--log-opt", "tag=paperboat-relay"}},
		{false, "server", []string{"--log-driver", "json-file", "--log-opt", "max-file=5", "--log-opt", "max-size=50m"}},
		{false, "tunnel", []string{"--log-driver", "json-file", "--log-opt", "max-file=5", "--log-opt", "max-size=50m"}},
		{false, "relay", []string{"--log-driver", "json-file", "--log-opt", "max-file=5", "--log-opt", "max-size=50m"}},
	} {
		if got := ContainerLogging(c.journald, c.component).dockerArgs(); !reflect.DeepEqual(got, c.want) {
			t.Errorf("ContainerLogging(%v, %q) = %q, want %q", c.journald, c.component, got, c.want)
		}
	}
	// Every tag the containers get is one the syslog rule keeps out of /var/log/syslog.
	for _, c := range Components {
		tag := ContainerLogging(true, c).Options["tag"]
		if !strings.Contains(syslogRuleText(), `:programname, isequal, "`+tag+`" stop`) {
			t.Errorf("syslog rule misses %s:\n%s", tag, syslogRuleText())
		}
	}
}

func TestParseSize(t *testing.T) {
	for raw, want := range map[string]uint64{"32G": 32 << 30, "500m": 500 << 20, " 1T ": 1 << 40, "4096": 4096, "8K": 8 << 10} {
		if got, err := parseSize(raw); err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v, want %d", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "G", "-1G", "1.5G", "32GB", "10X", "99999999999T"} {
		if got, err := parseSize(raw); err == nil {
			t.Errorf("parseSize(%q) = %d, want an error", raw, got)
		}
	}
}

func TestJournalLimits(t *testing.T) {
	env := func(vars map[string]string) func(string) string { return func(k string) string { return vars[k] } }
	previous := JournalLimits{MaxSize: 20 << 30, KeepFree: 5 << 30}.dropIn()
	const disk = 100 << 30
	for _, c := range []struct {
		name     string
		env      map[string]string
		previous string
		disk     uint64
		want     JournalLimits
	}{
		{"defaults", nil, "", disk, JournalLimits{32 << 30, 10 << 30}},
		{"an update without the environment keeps the last setting", nil, previous, disk, JournalLimits{20 << 30, 5 << 30}},
		{"the environment wins", map[string]string{MaxSizeEnv: "64G", KeepFreeEnv: "2G"}, previous, disk, JournalLimits{64 << 30, 2 << 30}},
		{"one variable keeps the other's last value", map[string]string{MaxSizeEnv: "8G"}, previous, disk, JournalLimits{8 << 30, 5 << 30}},
		{"an unreadable previous value is the default", nil, "SystemMaxUse=4G\n", disk, JournalLimits{32 << 30, 10 << 30}},
		{"a small disk gets a fifth of it as the default floor", nil, "", 10 << 30, JournalLimits{32 << 30, 2 << 30}},
	} {
		got, err := journalLimits(env(c.env), c.previous, c.disk)
		if err != nil || got != c.want {
			t.Errorf("%s: journalLimits = %+v, %v, want %+v", c.name, got, err, c.want)
		}
	}
	for name, vars := range map[string]map[string]string{
		"not a size":                 {MaxSizeEnv: "lots"},
		"no floor":                   {KeepFreeEnv: "0"},
		"cap below the minimum":      {MaxSizeEnv: "100M"},
		"floor not below the disk":   {KeepFreeEnv: "100G"},
		"floor bigger than the disk": {KeepFreeEnv: "1T"},
	} {
		if got, err := journalLimits(env(vars), "", 100<<30); err == nil {
			t.Errorf("%s: journalLimits = %+v, want an error", name, got)
		}
	}
}

// The journal holds its cap while the disk has room, and shrinks so the disk keeps the floor free.
func TestJournalRoom(t *testing.T) {
	l := JournalLimits{MaxSize: 32 << 30, KeepFree: 10 << 30}
	for _, c := range []struct{ used, free, want uint64 }{
		{0, 50 << 30, 32 << 30},        // plenty of space: the cap
		{30 << 30, 20 << 30, 32 << 30}, // used counts as room too: it is the journal's own
		{2 << 30, 18 << 30, 10 << 30},  // the floor leaves 10 GiB of the 20
		{1 << 30, 5 << 30, 0},          // below the floor already: nothing
		{0, 10 << 30, 0},
	} {
		if got := journalRoom(l, c.used, c.free); got != c.want {
			t.Errorf("journalRoom(used %d, free %d) = %d, want %d", c.used, c.free, got, c.want)
		}
	}
}

// The file count never binds before the size cap: production's 100-file default held 5 GiB of a 32 GiB cap
// (56 MiB files, 2026-12-14). Files that small, or down to 8 MiB, fill the whole cap.
func TestJournalFileCountLetsTheSizeCapBind(t *testing.T) {
	for _, maxSize := range []uint64{minMaxSize, 1 << 30, 32 << 30, 1 << 40} {
		l := JournalLimits{MaxSize: maxSize, KeepFree: 10 << 30}
		for _, fileSize := range []uint64{8 << 20, 56 << 20, 128 << 20} {
			if l.maxFiles()*fileSize < maxSize {
				t.Errorf("cap %s: %d files of %d MiB hold less than the cap", gib(maxSize), l.maxFiles(), fileSize>>20)
			}
		}
		if l.maxFiles() < 100 {
			t.Errorf("cap %s: SystemMaxFiles %d is below journald's default", gib(maxSize), l.maxFiles())
		}
		if !strings.Contains(l.dropIn(), fmt.Sprintf("\nSystemMaxFiles=%d\n", l.maxFiles())) {
			t.Errorf("cap %s: drop-in lacks SystemMaxFiles:\n%s", gib(maxSize), l.dropIn())
		}
	}
}

func TestJournalDropIn(t *testing.T) {
	text := JournalLimits{MaxSize: 32 << 30, KeepFree: 10 << 30}.dropIn()
	for _, line := range []string{"[Journal]", "Storage=persistent", "SystemMaxUse=34359738368", "SystemKeepFree=10737418240",
		"SystemMaxFiles=4096", "MaxRetentionSec=0", "RateLimitIntervalSec=30s", "RateLimitBurst=100000"} {
		if !strings.Contains(text, "\n"+line+"\n") {
			t.Errorf("drop-in lacks %q:\n%s", line, text)
		}
	}
	if lastValue(text, "SystemMaxUse") != "34359738368" {
		t.Errorf("pbh cannot read its own cap back from:\n%s", text)
	}
}

// fakeJournalHost points SetupJournal at a temp tree with a journald socket, a Docker daemon with the journald driver,
// and systemctl, rsyslogd and systemd-analyze that record their calls (systemctl fails when failSystemctl is set).
func fakeJournalHost(t *testing.T, failSystemctl bool) (calls string) {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	calls = filepath.Join(root, "calls")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	fail := ""
	if failSystemctl {
		fail = "exit 1\n"
	}
	for name, body := range map[string]string{
		"docker":          "echo '[\"journald\",\"json-file\"]'\n",
		"rsyslogd":        "echo rsyslogd \"$@\" >> \"$CALLS\"\n",
		"systemctl":       "echo systemctl \"$@\" >> \"$CALLS\"\n" + fail,
		"systemd-analyze": "cat \"$DROPIN\" 2>/dev/null\n",
		"journalctl":      "echo journalctl \"$@\" >> \"$CALLS\"\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	listener, err := net.Listen("unix", filepath.Join(root, "journal.sock"))
	if err != nil {
		t.Fatal(err)
	}
	old := []string{journalSocket, journalDir, JournalDropIn, syslogRule}
	journalSocket, journalDir = filepath.Join(root, "journal.sock"), filepath.Join(root, "journal")
	JournalDropIn, syslogRule = filepath.Join(root, "journald.conf.d", "90-paperboat.conf"), filepath.Join(root, "rsyslog.conf")
	t.Cleanup(func() {
		listener.Close()
		journalSocket, journalDir, JournalDropIn, syslogRule = old[0], old[1], old[2], old[3]
	})
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CALLS", calls)
	t.Setenv("DROPIN", JournalDropIn)
	t.Setenv(MaxSizeEnv, "")
	t.Setenv(KeepFreeEnv, "1M") // below any test host's disk
	return calls
}

func TestSetupJournalWritesTheCapOnceAndKeepsIt(t *testing.T) {
	calls := fakeJournalHost(t, false)
	t.Setenv(MaxSizeEnv, "1G")
	var out strings.Builder
	journald, err := SetupJournal(t.Context(), os.Getenv, &out)
	if err != nil || !journald {
		t.Fatalf("SetupJournal = %v, %v; output %s", journald, err, out.String())
	}
	dropIn, _ := os.ReadFile(JournalDropIn)
	if string(dropIn) != (JournalLimits{MaxSize: 1 << 30, KeepFree: 1 << 20}).dropIn() {
		t.Fatalf("drop-in:\n%s", dropIn)
	}
	if rule, _ := os.ReadFile(syslogRule); string(rule) != syslogRuleText() {
		t.Fatalf("syslog rule:\n%s", rule)
	}
	ran, _ := os.ReadFile(calls)
	if want := "rsyslogd -N1\nsystemctl try-restart rsyslog\nsystemctl restart systemd-journald\njournalctl --flush\n"; string(ran) != want {
		t.Fatalf("host commands %q, want %q", ran, want)
	}
	if strings.Contains(out.String(), "WARNING") || !strings.Contains(out.String(), "capped at 1.0 GiB") {
		t.Fatalf("report: %s", out.String())
	}
	// An update runs pbh install without the operator's environment: the cap stays and nothing restarts.
	t.Setenv(MaxSizeEnv, "")
	t.Setenv(KeepFreeEnv, "")
	os.Remove(calls)
	if journald, err := SetupJournal(t.Context(), os.Getenv, io.Discard); err != nil || !journald {
		t.Fatalf("second SetupJournal = %v, %v", journald, err)
	}
	if again, _ := os.ReadFile(JournalDropIn); string(again) != string(dropIn) {
		t.Fatalf("an update changed the cap:\n%s", again)
	}
	if ran, _ := os.ReadFile(calls); len(ran) != 0 {
		t.Fatalf("an unchanged setting restarted %q", ran)
	}
}

func TestSetupJournalRefusesAnInvalidSizeAndChangesNothing(t *testing.T) {
	calls := fakeJournalHost(t, false)
	t.Setenv(KeepFreeEnv, "ten")
	if _, err := SetupJournal(t.Context(), os.Getenv, io.Discard); err == nil || !strings.Contains(err.Error(), KeepFreeEnv) {
		t.Fatalf("SetupJournal error = %v, want one naming %s", err, KeepFreeEnv)
	}
	for _, path := range []string{JournalDropIn, syslogRule, calls} {
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s was written for an invalid setting", path)
		}
	}
}

// A journald that does not restart with a new setting gets the previous one back (none on a first setup), and the
// containers keep json files.
func TestSetupJournalFallsBackWhenJournaldRefuses(t *testing.T) {
	fakeJournalHost(t, true)
	previous := JournalLimits{MaxSize: 1 << 30, KeepFree: 1 << 20}.dropIn()
	os.MkdirAll(filepath.Dir(JournalDropIn), 0o755)
	os.WriteFile(JournalDropIn, []byte(previous), 0o644)
	t.Setenv(MaxSizeEnv, "2G")
	if journald, err := SetupJournal(t.Context(), os.Getenv, io.Discard); err != nil || journald {
		t.Fatalf("SetupJournal = %v, %v, want json files without an error", journald, err)
	}
	if kept, _ := os.ReadFile(JournalDropIn); string(kept) != previous {
		t.Fatalf("the previous setting was not put back:\n%s", kept)
	}
	os.Remove(JournalDropIn)
	var out strings.Builder
	journald, err := SetupJournal(t.Context(), os.Getenv, &out)
	if err != nil || journald {
		t.Fatalf("SetupJournal = %v, %v, want json files without an error", journald, err)
	}
	if _, err := os.Stat(JournalDropIn); err == nil {
		t.Fatal("the refused drop-in was left in place")
	}
	if !strings.Contains(out.String(), "WARNING") {
		t.Fatalf("no warning: %s", out.String())
	}
}

func TestSetupJournalWarnsWhenDockerHasNoJournaldDriver(t *testing.T) {
	fakeJournalHost(t, false)
	bin := filepath.Join(t.TempDir(), "bin")
	os.Mkdir(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\necho '[\"json-file\"]'\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var out strings.Builder
	if journald, err := SetupJournal(t.Context(), os.Getenv, &out); err != nil || journald {
		t.Fatalf("SetupJournal = %v, %v, want json files", journald, err)
	}
	if !strings.Contains(out.String(), "no journald log driver") {
		t.Fatalf("no warning: %s", out.String())
	}
}

// journald reads "key = value" too, and the last file wins.
func TestLastValue(t *testing.T) {
	config := "# /etc/systemd/journald.conf\n[Journal]\nSystemMaxUse=4G\n# /etc/systemd/journald.conf.d/99-x.conf\nSystemMaxUse = 8G\nSystemMaxUseX=1\n"
	if got := lastValue(config, "SystemMaxUse"); got != "8G" {
		t.Fatalf("lastValue = %q, want 8G", got)
	}
}

// Uninstall removes exactly what SetupJournal added and restarts what read it; a rerun finds nothing to do.
func TestRemoveJournalSetupUndoesSetupJournal(t *testing.T) {
	calls := fakeJournalHost(t, false)
	if _, err := SetupJournal(t.Context(), os.Getenv, io.Discard); err != nil {
		t.Fatal(err)
	}
	os.Remove(calls)
	if err := RemoveJournalSetup(t.Context(), io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{JournalDropIn, syslogRule} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived uninstall: %v", path, err)
		}
	}
	if ran, _ := os.ReadFile(calls); string(ran) != "systemctl restart systemd-journald\nsystemctl try-restart rsyslog\n" {
		t.Fatalf("host commands %q", ran)
	}
	os.Remove(calls)
	if err := RemoveJournalSetup(t.Context(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if ran, _ := os.ReadFile(calls); len(ran) != 0 {
		t.Fatalf("a rerun restarted %q", ran)
	}
}

func TestJournaldUnavailableWithoutSocket(t *testing.T) {
	old := journalSocket
	journalSocket = filepath.Join(t.TempDir(), "missing")
	defer func() { journalSocket = old }()
	if journaldAvailable(context.Background()) {
		t.Fatal("journald reported available without its socket; the start must fall back to json-file")
	}
}

// startContainerNamed passes the journald driver when the daemon and host have it, and rotated json-file otherwise.
func TestStartContainerLogDriver(t *testing.T) {
	for _, journald := range []bool{true, false} {
		bin := t.TempDir()
		log := filepath.Join(bin, "args")
		plugins := `["json-file"]`
		if journald {
			plugins = `["journald","json-file"]`
		}
		script := "#!/bin/sh\nif [ \"$1\" = info ]; then echo '" + plugins + "'; exit 0; fi\necho \"$@\" >> \"$FIXTURE_LOG\"\n"
		if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FIXTURE_LOG", log)
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		socket := filepath.Join(t.TempDir(), "journal.sock")
		listener, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		old, oldDropIn := journalSocket, JournalDropIn
		journalSocket = socket
		JournalDropIn = filepath.Join(bin, "dropin.conf") // pbh set the journal up
		if err := os.WriteFile(JournalDropIn, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		l := &Launcher{StateDir: t.TempDir()}
		err = l.startContainerNamed(t.Context(), "tunnel", "image", "paperboat-pbh-test-edge")
		journalSocket, JournalDropIn = old, oldDropIn
		listener.Close()
		if err != nil {
			t.Fatal(err)
		}
		runs, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		want := " --log-driver json-file --log-opt max-file=5 --log-opt max-size=50m "
		if journald {
			want = " --log-driver journald --log-opt tag=paperboat-edge "
		}
		if !strings.Contains(string(runs), want) || !strings.HasPrefix(string(runs), "run ") {
			t.Fatalf("journald=%v: docker run args %q, want %q", journald, runs, want)
		}
	}
}
