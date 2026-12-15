//go:build darwin

package localdns

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"
)

var guardDNS = netip.MustParseAddr("127.100.0.53")

func resolverFixture(t *testing.T) (*resolverFile, string, string) {
	t.Helper()
	state, dir := t.TempDir(), filepath.Join(t.TempDir(), "resolver")
	return newResolverFile(state, dir), state, dir
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestResolverFileApplyThenRemoveLeavesNothing(t *testing.T) {
	r, state, dir := resolverFixture(t)
	if err := r.Apply(t.Context(), "example.test", guardDNS); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(dir, "example.test")); got != resolverHeader+"nameserver 127.100.0.53\n" {
		t.Fatalf("resolver file = %q", got)
	}
	if err := r.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(dir, "example.test"), filepath.Join(state, "resolver.json")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s left behind: %v", path, err)
		}
	}
	if err := r.Remove(t.Context()); err != nil {
		t.Fatal("a second Remove with nothing applied failed:", err)
	}
}

// A resolver file that was there before ours comes back byte for byte, also from a fresh process (crash restore), and
// the other domains' files are never touched.
func TestResolverFileRestoresTheEarlierFileExactly(t *testing.T) {
	r, state, dir := resolverFixture(t)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	earlier := "nameserver 10.0.0.1\nport 5353\n"
	other := "# someone else\nnameserver 192.0.2.1\n"
	os.WriteFile(filepath.Join(dir, "example.test"), []byte(earlier), 0644)
	os.WriteFile(filepath.Join(dir, "other.test"), []byte(other), 0644)
	if err := r.Apply(t.Context(), "example.test", guardDNS); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(t.Context(), "example.test", guardDNS); err != nil { // reapply never journals our own file
		t.Fatal(err)
	}
	if err := newResolverFile(state, dir).Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(dir, "example.test")); got != earlier {
		t.Fatalf("restored %q, want %q", got, earlier)
	}
	if got := readFile(t, filepath.Join(dir, "other.test")); got != other {
		t.Fatalf("another domain's file changed: %q", got)
	}
}

func TestResolverFileSwitchingDomainRestoresTheOld(t *testing.T) {
	r, _, dir := resolverFixture(t)
	if err := r.Apply(t.Context(), "old.test", guardDNS); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(t.Context(), "new.test", guardDNS); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "old.test")); !os.IsNotExist(err) {
		t.Fatal("the old domain's file stayed")
	}
	if err := r.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "new.test")); !os.IsNotExist(err) {
		t.Fatal("the new domain's file stayed")
	}
}

// A file another program wrote over ours after Apply is theirs now: Remove leaves it.
func TestResolverFileRemoveLeavesAReplacedFile(t *testing.T) {
	r, state, dir := resolverFixture(t)
	if err := r.Apply(t.Context(), "example.test", guardDNS); err != nil {
		t.Fatal(err)
	}
	theirs := "nameserver 198.51.100.7\n"
	os.WriteFile(filepath.Join(dir, "example.test"), []byte(theirs), 0644)
	if err := r.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(dir, "example.test")); got != theirs {
		t.Fatalf("a replaced file was changed: %q", got)
	}
	if _, err := os.Lstat(filepath.Join(state, "resolver.json")); !os.IsNotExist(err) {
		t.Fatal("the journal stayed")
	}
}

func TestResolverFileRefusals(t *testing.T) {
	r, _, dir := resolverFixture(t)
	for _, domain := range []string{"", "test", "../etc.test", "a/b.test", "Example.test", "-a.test", "a-.test", "a..test", "a.test.", "a b.test", "a:b.test",
		"printer.local", "nas.lan", "x.localhost", "1.0.0.127.in-addr.arpa", "router.home", "corp.internal"} {
		if err := r.Apply(t.Context(), domain, guardDNS); err == nil {
			t.Fatalf("domain %q was accepted", domain)
		}
	}
	for _, server := range []string{"192.0.2.53", "::1", "0.0.0.0"} {
		if err := r.Apply(t.Context(), "example.test", netip.MustParseAddr(server)); err == nil {
			t.Fatalf("server %s was accepted", server)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a refused Apply wrote %v", entries)
	}
}

// A symlink at the resolver path is never followed: its target stays as it was.
func TestResolverFileRefusesASymlink(t *testing.T) {
	r, _, dir := resolverFixture(t)
	os.MkdirAll(dir, 0755)
	target := filepath.Join(t.TempDir(), "target")
	os.WriteFile(target, []byte("keep\n"), 0644)
	if err := os.Symlink(target, filepath.Join(dir, "example.test")); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(t.Context(), "example.test", guardDNS); err == nil {
		t.Fatal("a symlinked resolver path was written")
	}
	if got := readFile(t, target); got != "keep\n" {
		t.Fatalf("the symlink target changed: %q", got)
	}
}

func TestResolverFileRefusesABadJournal(t *testing.T) {
	r, state, _ := resolverFixture(t)
	for _, journal := range []string{"{", `{"domain":"../x"}`, `{"domain":""}`} {
		os.WriteFile(filepath.Join(state, "resolver.json"), []byte(journal), 0600)
		if err := r.Remove(t.Context()); err == nil {
			t.Fatalf("journal %q was accepted", journal)
		}
	}
}

// A file written over ours after Apply is restored by Remove even when Apply runs again in between.
func TestResolverFileReapplyJournalsAReplacedFile(t *testing.T) {
	r, _, dir := resolverFixture(t)
	if err := r.Apply(t.Context(), "example.test", guardDNS); err != nil {
		t.Fatal(err)
	}
	theirs := "nameserver 198.51.100.7\n"
	os.WriteFile(filepath.Join(dir, "example.test"), []byte(theirs), 0644)
	if err := r.Apply(t.Context(), "example.test", guardDNS); err != nil {
		t.Fatal(err)
	}
	if err := r.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(dir, "example.test")); got != theirs {
		t.Fatalf("restored %q, want %q", got, theirs)
	}
}
