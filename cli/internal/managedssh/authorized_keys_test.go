//go:build darwin || linux

package managedssh

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestReconcileAuthorizedKeysPreservesUnrelatedBytesAndIsIdempotent(t *testing.T) {
	home := managedSSHTestHome(t)
	directory := filepath.Join(home, ".ssh")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	unrelated := "# user comment\nfrom=\"10.0.0.0/8\" " + authorizedPublicLine(t) + " existing-key\n\n"
	path := filepath.Join(directory, "authorized_keys")
	if err := os.WriteFile(path, []byte(unrelated), 0o600); err != nil {
		t.Fatal(err)
	}
	firstKey, secondKey := authorizedPublicLine(t), authorizedPublicLine(t)
	result, err := ReconcileAuthorizedKeys(home, uint32(os.Getuid()), []string{secondKey, firstKey}, testPrincipal, true)
	if err != nil || !result.Changed || result.Count != 2 {
		t.Fatalf("result=%+v error=%v", result, err)
	}
	updated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(updated), unrelated) || strings.Count(string(updated), managedAuthorizedKeyMarker) != 2 {
		t.Fatalf("updated authorized_keys=%q", updated)
	}
	replay, err := ReconcileAuthorizedKeys(home, uint32(os.Getuid()), []string{firstKey, secondKey}, testPrincipal, true)
	if err != nil || replay.Changed || replay.Count != 2 {
		t.Fatalf("replay=%+v error=%v", replay, err)
	}
	removed, err := ReconcileAuthorizedKeys(home, uint32(os.Getuid()), nil, testPrincipal, true)
	if err != nil || !removed.Changed || removed.Count != 0 {
		t.Fatalf("removed=%+v error=%v", removed, err)
	}
	final, err := os.ReadFile(path)
	if err != nil || string(final) != unrelated {
		t.Fatalf("final=%q error=%v", final, err)
	}
}

func TestReconcileAuthorizedKeysRejectsMarkerConflictSymlinkAndPermissions(t *testing.T) {
	home := managedSSHTestHome(t)
	directory := filepath.Join(home, ".ssh")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "authorized_keys")
	original := "# " + managedAuthorizedKeyMarker + "forged\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReconcileAuthorizedKeys(home, uint32(os.Getuid()), []string{authorizedPublicLine(t)}, testPrincipal, true); !errors.Is(err, ErrAuthorizedKeysConflict) {
		t.Fatalf("marker conflict error=%v", err)
	}
	unchanged, _ := os.ReadFile(path)
	if string(unchanged) != original {
		t.Fatal("conflicting authorized_keys was modified")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "target")
	if err := os.WriteFile(target, []byte("unrelated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := ReconcileAuthorizedKeys(home, uint32(os.Getuid()), nil, testPrincipal, true); err == nil {
		t.Fatal("symlinked authorized_keys was accepted")
	}
	targetValue, _ := os.ReadFile(target)
	if string(targetValue) != "unrelated\n" {
		t.Fatal("symlink target was modified")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("unrelated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReconcileAuthorizedKeys(home, uint32(os.Getuid()), nil, testPrincipal, true); err == nil {
		t.Fatal("permissive authorized_keys was accepted")
	}
}

// Report §4 T2 twin: the Unix guard (authorized_keys_unix.go:40) refuses more than MaxUserCAs before touching
// the owner's authorized_keys.
func TestReconcileAuthorizedKeysRejectsMoreThanMaxUserCAsWithoutChangingFile(t *testing.T) {
	home := managedSSHTestHome(t)
	directory := filepath.Join(home, ".ssh")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "authorized_keys")
	original := "unrelated\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, wire.MaxUserCAs+1)
	for i := range keys {
		keys[i] = authorizedPublicLine(t)
	}
	if _, err := ReconcileAuthorizedKeys(home, uint32(os.Getuid()), keys, testPrincipal, true); !errors.Is(err, ErrAuthorizedKeysConflict) {
		t.Fatalf("over-limit CA set error=%v, want ErrAuthorizedKeysConflict", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != original {
		t.Fatalf("authorized_keys changed after over-limit set: %q err=%v", after, err)
	}
}

func TestReconcileAuthorizedKeysSerializesConcurrentRepair(t *testing.T) {
	home := managedSSHTestHome(t)
	keys := []string{authorizedPublicLine(t), authorizedPublicLine(t)}
	var group sync.WaitGroup
	errorsFound := make(chan error, 12)
	for range 12 {
		group.Add(1)
		go func() {
			defer group.Done()
			_, err := ReconcileAuthorizedKeys(home, uint32(os.Getuid()), keys, testPrincipal, true)
			errorsFound <- err
		}()
	}
	group.Wait()
	close(errorsFound)
	for err := range errorsFound {
		if err != nil {
			t.Fatal(err)
		}
	}
	value, err := os.ReadFile(filepath.Join(home, ".ssh", "authorized_keys"))
	if err != nil || strings.Count(string(value), managedAuthorizedKeyMarker) != 2 {
		t.Fatalf("authorized_keys=%q error=%v", value, err)
	}
}

func TestRemoveManagedAuthorizedKeysTakesOnlyOurLines(t *testing.T) {
	uid := uint32(os.Getuid())
	for _, mode := range []os.FileMode{0o600, 0o644} {
		home := managedSSHTestHome(t)
		path := filepath.Join(home, ".ssh", "authorized_keys")
		if _, err := ReconcileAuthorizedKeys(home, uid, []string{authorizedPublicLine(t), authorizedPublicLine(t)}, testPrincipal, true); err != nil {
			t.Fatal(err)
		}
		managed, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		before, after := "# mine\n"+authorizedPublicLine(t)+" me@home\n", "\n  # last, without a newline"
		if err := os.WriteFile(path, []byte(before+string(managed)+after), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(os.Chmod(path, mode), os.Chmod(filepath.Dir(path), 0o755)); err != nil {
			t.Fatal(err)
		}
		if err := RemoveManagedAuthorizedKeys(home, uid); err != nil {
			t.Fatal(err)
		}
		value, err := os.ReadFile(path)
		if err != nil || string(value) != before+after {
			t.Fatalf("authorized_keys=%q error=%v", value, err)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Fatalf("mode=%v error=%v, want %v", info, err, mode)
		}
	}
}

func TestRemoveManagedAuthorizedKeysLeavesWhatIsNotOurs(t *testing.T) {
	uid := uint32(os.Getuid())
	home := managedSSHTestHome(t)
	if err := RemoveManagedAuthorizedKeys(home, uid); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(home, ".ssh")
	if _, err := os.Lstat(directory); !os.IsNotExist(err) {
		t.Fatalf("~/.ssh was created: %v", err)
	}
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	// A file others may write to and a link fail nothing while no line of ours is in reach.
	path, target := filepath.Join(directory, "authorized_keys"), filepath.Join(home, "dotfile")
	own := authorizedPublicLine(t) + " own\n"
	if err := errors.Join(os.WriteFile(target, []byte(own), 0o600), os.Chmod(target, 0o666), os.Symlink(target, path)); err != nil {
		t.Fatal(err)
	}
	if err := RemoveManagedAuthorizedKeys(home, uid); err != nil {
		t.Fatalf("link: %v", err)
	}
	linked := own + "ssh-ed25519 AAAA " + managedAuthorizedKeyMarker + "x\n"
	if err := os.WriteFile(target, []byte(linked), 0o600); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	err = RemoveManagedAuthorizedKeys(home, uid)
	if !errors.Is(err, ErrAuthorizedKeysConflict) || !strings.Contains(err.Error(), managedAuthorizedKeyMarker+" from "+resolved) {
		t.Fatalf("our line behind a link: %v", err)
	}
	if value, err := os.ReadFile(target); err != nil || string(value) != linked {
		t.Fatalf("wrote through the link: %q %v", value, err)
	}
	if err := os.WriteFile(target, []byte(own), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(path), os.Rename(target, path)); err != nil {
		t.Fatal(err)
	}
	if err := RemoveManagedAuthorizedKeys(home, uid); err != nil {
		t.Fatalf("0666 without our line: %v", err)
	}
	ours := own + "ssh-ed25519 AAAA " + managedAuthorizedKeyMarker + "x\n"
	if err := os.WriteFile(path, []byte(ours), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := RemoveManagedAuthorizedKeys(home, uid); !errors.Is(err, ErrAuthorizedKeysConflict) {
		t.Fatalf("0666 with our line: %v", err)
	}
	if value, err := os.ReadFile(path); err != nil || string(value) != ours {
		t.Fatalf("a refused file changed: %q %v", value, err)
	}
}

func managedSSHTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	if err := os.Chmod(home, 0o755); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestReconcileAuthorizedKeysTrustsTheCAOnlyOnLoopback(t *testing.T) {
	home := managedSSHTestHome(t)
	directory := filepath.Join(home, ".ssh")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "authorized_keys")
	own := "command=\"/bin/true\" " + authorizedPublicLine(t) + " own\n"
	key := authorizedPublicLine(t)
	// A managed line whose option was edited out is rewritten with it; the user's own line is kept.
	bare := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(mustParseKey(t, key)))) + " " + managedAuthorizedKeyMarker + fingerprintHex(t, key) + "\n"
	if err := os.WriteFile(path, []byte(own+bare), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := ReconcileAuthorizedKeys(home, uint32(os.Getuid()), []string{key}, testPrincipal, true)
	if err != nil || !result.Changed {
		t.Fatalf("result=%+v error=%v", result, err)
	}
	value, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSpace(string(value)), "\n")
	if len(lines) != 2 || lines[0]+"\n" != own || !strings.HasPrefix(lines[1], wire.CATrustOptions(testPrincipal, true)+" ssh-ed25519 ") || !strings.HasSuffix(lines[1], managedAuthorizedKeyMarker+fingerprintHex(t, key)) {
		t.Fatalf("authorized_keys=%q", value)
	}
	parsed, _, options, _, err := ssh.ParseAuthorizedKey([]byte(lines[1]))
	if err != nil || parsed == nil || strings.Join(options, ",") != wire.CATrustOptions(testPrincipal, true) {
		t.Fatalf("managed line options=%q error=%v", options, err)
	}
	if replay, err := ReconcileAuthorizedKeys(home, uint32(os.Getuid()), []string{key}, testPrincipal, true); err != nil || replay.Changed {
		t.Fatalf("replay=%+v error=%v", replay, err)
	}
	// Where the bridge loses its own source addresses the line widens to loopback, and narrows again when they return.
	wide := own + strings.Replace(lines[1], wire.CATrustFromBridge, wire.CATrustFromLoopback, 1) + "\n"
	for _, step := range []struct {
		bridgeOnly bool
		want       string
	}{{false, wide}, {true, string(value)}} {
		if rewritten, err := ReconcileAuthorizedKeys(home, uint32(os.Getuid()), []string{key}, testPrincipal, step.bridgeOnly); err != nil || !rewritten.Changed {
			t.Fatalf("bridgeOnly=%t: changed=%+v error=%v", step.bridgeOnly, rewritten, err)
		}
		if after, _ := os.ReadFile(path); string(after) != step.want {
			t.Fatalf("bridgeOnly=%t: %q, want %q", step.bridgeOnly, after, step.want)
		}
	}
	// Any other option on a managed line, or a from= beyond loopback, is a conflict, never rewritten silently.
	for _, from := range []string{`from="127.0.0.1,10.0.0.0/8"`, `from="0.0.0.0/0"`, `from="*.example.test"`} {
		edited := strings.Replace(lines[1], wire.CATrustFromBridge, from, 1) + "\n"
		if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReconcileAuthorizedKeys(home, uint32(os.Getuid()), []string{key}, testPrincipal, true); !errors.Is(err, ErrAuthorizedKeysConflict) {
			t.Fatalf("%s error=%v", from, err)
		}
	}
	widened := strings.Replace(lines[1], wire.CATrustFromBridge, `from="*"`, 1) + "\n"
	if err := os.WriteFile(path, []byte(widened), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReconcileAuthorizedKeys(home, uint32(os.Getuid()), []string{key}, testPrincipal, true); !errors.Is(err, ErrAuthorizedKeysConflict) {
		t.Fatalf("widened option error=%v", err)
	}
	if after, _ := os.ReadFile(path); string(after) != widened {
		t.Fatal("conflicting authorized_keys was modified")
	}
}

const testPrincipal = "pb:machine_1"

func mustParseKey(t *testing.T, line string) ssh.PublicKey {
	t.Helper()
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func fingerprintHex(t *testing.T, line string) string {
	t.Helper()
	sum := sha256.Sum256(mustParseKey(t, line).Marshal())
	return hex.EncodeToString(sum[:])
}
