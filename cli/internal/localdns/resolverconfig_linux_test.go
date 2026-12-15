package localdns

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
)

var guardDNS = machineloopback.LocalDNS.Addr()

type fakeSystem struct {
	*resolvedConfig
	calls    []string
	inactive bool
	failNext error
}

// newFakeSystem is a resolvedConfig over fixture files: resolv.conf pointing at resolved's stub, no nss-resolve.
func newFakeSystem(t *testing.T) *fakeSystem {
	t.Helper()
	dir := t.TempDir()
	f := &fakeSystem{resolvedConfig: &resolvedConfig{
		journal:    filepath.Join(dir, "state", "resolved-dropin.journal"),
		dropIn:     filepath.Join(dir, "etc", "systemd", "resolved.conf.d", "paperboat.conf"),
		resolvConf: filepath.Join(dir, "etc", "resolv.conf"),
		nsswitch:   filepath.Join(dir, "etc", "nsswitch.conf"),
	}}
	f.systemctl = func(_ context.Context, args ...string) error {
		f.calls = append(f.calls, strings.Join(args, " "))
		if args[0] == "is-active" && f.inactive {
			return &exec.ExitError{} // systemctl is-active exits 3 for an inactive unit
		}
		err := f.failNext
		f.failNext = nil
		return err
	}
	for path, body := range map[string]string{
		f.resolvConf: "# This is /run/systemd/resolve/stub-resolv.conf managed by man:systemd-resolved(8).\nnameserver 127.0.0.53\noptions edns0 trust-ad\nsearch .\n",
		f.nsswitch:   "passwd: files\nhosts: files dns\n",
	} {
		writeFixture(t, path, body)
	}
	if err := os.MkdirAll(filepath.Dir(f.journal), 0o700); err != nil {
		t.Fatal(err)
	}
	return f
}

func writeFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

func TestResolvedApplyWritesARouteOnlyDropInAndReloads(t *testing.T) {
	f := newFakeSystem(t)
	if err := f.Apply(t.Context(), "pprbt.example.test", guardDNS); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(f.dropIn)
	if err != nil {
		t.Fatal(err)
	}
	want := dropInHeader + "[Resolve]\nDNS=127.100.0.53\nDomains=~pprbt.example.test\n"
	if string(got) != want {
		t.Fatalf("drop-in:\n%s\nwant:\n%s", got, want)
	}
	if exists(f.journal) {
		t.Fatal("the journal outlived a successful reload")
	}
	if !slices.Equal(f.calls, []string{"is-active --quiet systemd-resolved.service", "try-reload-or-restart systemd-resolved.service"}) {
		t.Fatalf("systemctl calls %q", f.calls)
	}
	f.calls = nil
	if err := f.Apply(t.Context(), "pprbt.example.test", guardDNS); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(f.calls, "try-reload-or-restart systemd-resolved.service") {
		t.Fatal("an unchanged drop-in reloaded resolved again")
	}
}

// Remove leaves /etc as it was before Apply, and a guard that crashed after Apply (a new instance over the same
// state directory) still removes the drop-in from the journal alone.
func TestResolvedRemoveRestoresExactlyAfterACrash(t *testing.T) {
	f := newFakeSystem(t)
	before := snapshot(t, filepath.Dir(f.resolvConf))
	if err := f.Apply(t.Context(), "pprbt.example.test", guardDNS); err != nil {
		t.Fatal(err)
	}
	restarted := &fakeSystem{resolvedConfig: &resolvedConfig{journal: f.journal, dropIn: f.dropIn, resolvConf: f.resolvConf, nsswitch: f.nsswitch}}
	restarted.systemctl = f.systemctl
	f.calls = nil
	if err := restarted.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Files only: the drop-in directory may stay, empty, as systemd itself ships it.
	after := snapshot(t, filepath.Dir(f.resolvConf))
	if !maps.Equal(before, after) {
		t.Fatalf("/etc differs after Remove:\nbefore %v\nafter  %v", before, after)
	}
	if exists(f.journal) || !slices.Equal(f.calls, []string{"try-reload-or-restart systemd-resolved.service"}) {
		t.Fatalf("journal left %v, calls %q", exists(f.journal), f.calls)
	}
	f.calls = nil
	if err := f.Remove(t.Context()); err != nil || len(f.calls) != 0 {
		t.Fatalf("Remove with nothing applied: %v, calls %q", err, f.calls)
	}
}

// A failed reload keeps the journal, so the next Remove reloads again even though the file is already gone.
func TestResolvedRemoveRetriesAFailedReload(t *testing.T) {
	f := newFakeSystem(t)
	if err := f.Apply(t.Context(), "pprbt.example.test", guardDNS); err != nil {
		t.Fatal(err)
	}
	f.failNext = errors.New("reload failed")
	if err := f.Remove(t.Context()); err == nil {
		t.Fatal("a failed reload was reported as success")
	}
	if exists(f.dropIn) || !exists(f.journal) {
		t.Fatalf("drop-in %v journal %v; want gone, kept", exists(f.dropIn), exists(f.journal))
	}
	f.calls = nil
	if err := f.Remove(t.Context()); err != nil || !slices.Equal(f.calls, []string{"try-reload-or-restart systemd-resolved.service"}) || exists(f.journal) {
		t.Fatalf("retry: %v, calls %q, journal %v", err, f.calls, exists(f.journal))
	}
}

func TestResolvedNeverTouchesAFileItDidNotWrite(t *testing.T) {
	f := newFakeSystem(t)
	foreign := "[Resolve]\nDNS=192.0.2.1\n"
	writeFixture(t, f.dropIn, foreign)
	if err := f.Apply(t.Context(), "pprbt.example.test", guardDNS); err == nil {
		t.Fatal("Apply replaced a drop-in Paperboat did not write")
	}
	writeFixture(t, f.journal, "stale")
	if err := f.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(f.dropIn); string(got) != foreign {
		t.Fatalf("foreign drop-in changed to %q", got)
	}
}

// Without resolved answering lookups the typed error lets doctor report it; nothing is written, resolv.conf least
// of all.
func TestResolvedApplyReportsAnUnsupportedSystemResolver(t *testing.T) {
	for name, tc := range map[string]struct {
		resolv, nss string
		inactive    bool
	}{
		"resolved stopped":          {resolv: "nameserver 127.0.0.53\n", inactive: true},
		"direct resolv.conf":        {resolv: "nameserver 192.0.2.53\n"},
		"stub plus another":         {resolv: "nameserver 127.0.0.53\nnameserver 192.0.2.53\n"},
		"no nameserver":             {resolv: "# empty\n"},
		"uplink file":               {resolv: "# This is /run/systemd/resolve/resolv.conf\nnameserver 192.0.2.53\n"},
		"nss dns ahead of resolve":  {resolv: "nameserver 192.0.2.53\n", nss: "hosts: files dns resolve\n"},
		"nss resolve but stopped":   {resolv: "nameserver 192.0.2.53\n", nss: "hosts: files resolve dns\n", inactive: true},
		"commented stub nameserver": {resolv: "# nameserver 127.0.0.53\nnameserver 192.0.2.53\n"},
	} {
		f := newFakeSystem(t)
		writeFixture(t, f.resolvConf, tc.resolv)
		if tc.nss != "" {
			writeFixture(t, f.nsswitch, tc.nss)
		}
		f.inactive = tc.inactive
		err := f.Apply(t.Context(), "pprbt.example.test", guardDNS)
		if !errors.Is(err, ErrResolverUnsupported) {
			t.Errorf("%s: got %v, want ErrResolverUnsupported", name, err)
		}
		if got, _ := os.ReadFile(f.resolvConf); string(got) != tc.resolv {
			t.Errorf("%s: resolv.conf changed", name)
		}
		if exists(f.dropIn) || exists(f.journal) {
			t.Errorf("%s: wrote state for an unsupported resolver", name)
		}
	}
}

func TestResolvedSupportedResolvers(t *testing.T) {
	for name, tc := range map[string]struct{ resolv, nss string }{
		"stub twice":                   {resolv: "nameserver 127.0.0.53\nnameserver 127.0.0.53\n"},
		"nss resolve with direct file": {resolv: "nameserver 192.0.2.53\n", nss: "hosts: mymachines resolve [!UNAVAIL=return] files myhostname dns\n"},
	} {
		f := newFakeSystem(t)
		writeFixture(t, f.resolvConf, tc.resolv)
		if tc.nss != "" {
			writeFixture(t, f.nsswitch, tc.nss)
		}
		if err := f.Apply(t.Context(), "pprbt.example.test", guardDNS); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The domain and server come from outside and land in a root-owned resolver file: anything that could add a
// line, a second domain or a non-loopback server is refused before any file or command is touched.
func TestResolvedApplyRefusesBadInput(t *testing.T) {
	for _, domain := range []string{
		"", "dev", "pprbt.dev\nDNS=192.0.2.1", "pprbt dev", "~pprbt.dev", "pprbt..dev", ".pprbt.dev", "pprbt.dev.",
		"-a.dev", "a-.dev", "PPRBT.dev", "10.in-addr.arpa", "pprbt.local", "pprbt.localhost", "home.lan", "x.invalid", "co.uk", "*.pprbt.dev", strings.Repeat("a", 64) + ".dev", strings.Repeat("a.", 127) + "dev",
	} {
		f := newFakeSystem(t)
		if err := f.Apply(t.Context(), domain, guardDNS); err == nil || exists(f.dropIn) || len(f.calls) != 0 {
			t.Errorf("domain %q: err %v, wrote %v, calls %q", domain, err, exists(f.dropIn), f.calls)
		}
	}
	for _, server := range []netip.Addr{{}, netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("::1"),
		netip.MustParseAddr("127.0.0.53"), netip.MustParseAddr("127.0.0.54"), netip.MustParseAddr("127.101.0.53"), netip.MustParseAddr("127.100.0.54"), netip.MustParseAddr("::ffff:127.100.0.53")} {
		f := newFakeSystem(t)
		if err := f.Apply(t.Context(), "pprbt.example.test", server); err == nil || exists(f.dropIn) || len(f.calls) != 0 {
			t.Errorf("server %v: err %v, wrote %v, calls %q", server, err, exists(f.dropIn), f.calls)
		}
	}
}

// A crash between the drop-in write and the reload leaves the journal: the next Apply reloads even though the
// file already holds the wanted content, and a failed reload is retried the same way.
func TestResolvedApplyFinishesAReloadAfterACrashOrFailure(t *testing.T) {
	f := newFakeSystem(t)
	want := dropInHeader + "[Resolve]\nDNS=127.100.0.53\nDomains=~pprbt.example.test\n"
	writeFixture(t, f.dropIn, want)
	writeFixture(t, f.journal, "pprbt.example.test\n")
	if err := f.Apply(t.Context(), "pprbt.example.test", guardDNS); err != nil || !slices.Contains(f.calls, "try-reload-or-restart systemd-resolved.service") || exists(f.journal) {
		t.Fatalf("after a crash: %v, calls %q, journal %v", err, f.calls, exists(f.journal))
	}
	f.calls, f.failNext = nil, nil
	writeFixture(t, f.dropIn, dropInHeader+"[Resolve]\nDNS=127.100.0.53\nDomains=~old.example.test\n")
	f.systemctl = failReload(f)
	if err := f.Apply(t.Context(), "pprbt.example.test", guardDNS); err == nil || !exists(f.journal) {
		t.Fatalf("failed reload: %v, journal %v", err, exists(f.journal))
	}
	if got, _ := os.ReadFile(f.dropIn); string(got) != want {
		t.Fatalf("own drop-in for another domain not replaced: %q", got)
	}
	f.calls = nil
	if err := f.Apply(t.Context(), "pprbt.example.test", guardDNS); err != nil || !slices.Contains(f.calls, "try-reload-or-restart systemd-resolved.service") || exists(f.journal) {
		t.Fatalf("retry: %v, calls %q, journal %v", err, f.calls, exists(f.journal))
	}
}

// failReload makes the next reload fail once, keeping the fake's other answers.
func failReload(f *fakeSystem) func(context.Context, ...string) error {
	next := f.systemctl
	failed := false
	return func(ctx context.Context, args ...string) error {
		if args[0] == "try-reload-or-restart" && !failed {
			failed = true
			return errors.New("reload failed")
		}
		return next(ctx, args...)
	}
}

// The header alone marks the drop-in as Paperboat's: a wiped state directory (uninstall --remove-data) must not
// strand it, and a temp file a crash left beside it goes too.
func TestResolvedRemoveWithoutAJournal(t *testing.T) {
	f := newFakeSystem(t)
	writeFixture(t, f.dropIn, dropInHeader+"[Resolve]\nDNS=127.100.0.53\nDomains=~pprbt.example.test\n")
	temp := filepath.Join(filepath.Dir(f.dropIn), ".paperboat.conf12345")
	writeFixture(t, temp, "partial")
	if err := f.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	if exists(f.dropIn) || exists(temp) || exists(f.journal) || !slices.Equal(f.calls, []string{"try-reload-or-restart systemd-resolved.service"}) {
		t.Fatalf("drop-in %v temp %v journal %v calls %q", exists(f.dropIn), exists(temp), exists(f.journal), f.calls)
	}
}

// Only a definite answer is "unsupported" (doctor tells the user names use the public wildcard); a systemctl that
// timed out says nothing about the resolver.
func TestResolvedCheckErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		err         error
		unsupported bool
	}{
		"no systemctl":  {fmt.Errorf("systemctl: %w", exec.ErrNotFound), true},
		"inactive unit": {fmt.Errorf("systemctl: %w", &exec.ExitError{}), true},
		"timed out":     {fmt.Errorf("systemctl: %w", context.DeadlineExceeded), false},
		"cancelled":     {context.Canceled, false},
	} {
		f := newFakeSystem(t)
		f.systemctl = func(context.Context, ...string) error { return tc.err }
		err := f.Apply(t.Context(), "pprbt.example.test", guardDNS)
		if err == nil || errors.Is(err, ErrResolverUnsupported) != tc.unsupported {
			t.Errorf("%s: got %v, unsupported want %v", name, err, tc.unsupported)
		}
	}
	f := newFakeSystem(t)
	writeFixture(t, f.resolvConf, strings.Repeat("nameserver 127.0.0.53\n", maxResolverFile/20))
	if err := f.Apply(t.Context(), "pprbt.example.test", guardDNS); !errors.Is(err, ErrResolverUnsupported) {
		t.Errorf("oversized resolv.conf: %v", err)
	}
}

func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := os.ReadFile(path)
		out[path] = string(body)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
