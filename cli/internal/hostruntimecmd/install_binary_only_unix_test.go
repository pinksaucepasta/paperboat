//go:build darwin || linux

package hostruntimecmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// pb install on a machine without systemd copies the pb and changes nothing else (main 15fc66e584
// TestInstallBinaryOnlyCopiesThePbAndNothingElse).
func TestInstallBinaryOnlyCopiesThePbAndNothingElse(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir()) // macOS TempDir is under /var, a link to /private/var
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "downloaded")
	if err := os.WriteFile(source, []byte("pb-binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(root, "bin")
	var stderr bytes.Buffer
	defer func(previous string) { systemCommandDirectory = previous }(systemCommandDirectory)
	systemCommandDirectory = directory
	target, err := installBinaryOnly(t.Context(), source, &stderr)
	if err != nil || target != filepath.Join(directory, "pb") {
		t.Fatalf("target = %q, %v", target, err)
	}
	if body, _ := os.ReadFile(target); string(body) != "pb-binary" {
		t.Fatalf("installed %q", body)
	}
	if info, _ := os.Stat(target); info.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %v", info.Mode().Perm())
	}
	if entries, _ := os.ReadDir(directory); len(entries) != 1 {
		t.Fatalf("install left %d entries, want only pb", len(entries))
	}
	for _, want := range []string{"no systemd", "pb login, or pb pair with a token, starts Paperboat"} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("message %q lacks %q", stderr.String(), want)
		}
	}
	// Running the installed copy again must not replace it (a new file would be a new inode).
	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := installBinaryOnly(t.Context(), target, &stderr); err != nil || again != target {
		t.Fatalf("reinstall = %q, %v", again, err)
	}
	if after, err := os.Stat(target); err != nil || !os.SameFile(before, after) {
		t.Fatalf("the installed pb was rewritten by its own reinstall: %v", err)
	}
}

// A box an older uninstall left with its pb in place (golden 2026.12.17.1 box cells): a fresh install replaces it.
func TestInstallBinaryOnlyReplacesALeftoverPb(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(root, "bin")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "pb"), []byte("old-pb"), 0o755); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "downloaded")
	if err := os.WriteFile(source, []byte("new-pb"), 0o700); err != nil {
		t.Fatal(err)
	}
	defer func(previous string) { systemCommandDirectory = previous }(systemCommandDirectory)
	systemCommandDirectory = directory
	target, err := installBinaryOnly(t.Context(), source, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("install over the leftover pb: %v", err)
	}
	if body, _ := os.ReadFile(target); string(body) != "new-pb" {
		t.Fatalf("installed %q over the leftover, want the new pb", body)
	}
}

// A non-root account without sudo that cannot write the system command directory is told plainly what to do, and
// callers still recognise the cause (it was a masked "could not finish the command" with only a support reference).
func TestInstallBinaryOnlyRefusalSaysWhatToDo(t *testing.T) {
	refusal := systemCommandRefusal("/usr/local/bin/pb", os.ErrPermission)
	var shown *adminclient.Refusal
	if !errors.As(refusal, &shown) || !errors.Is(refusal, ErrSystemCommandNotWritable) || !errors.Is(refusal, os.ErrPermission) {
		t.Fatalf("refusal %T %v", refusal, refusal)
	}
	for _, want := range []string{"/usr/local/bin/pb", "as root", "pb daemon start", "sudo did not do it"} {
		if !strings.Contains(refusal.Error(), want) {
			t.Errorf("refusal lacks %q: %s", want, refusal)
		}
	}
}

// In user mode (no systemd, no system install, not root) pb install puts pb in the account's own ~/.local/bin, so an
// account without sudo installs and pairs (container, 2026-12-14).
func TestInstallBinaryOnlyUserModeNeedsNoAdministrator(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("user mode is never on for root")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", root)
	t.Setenv(usermode.Env, "1")
	t.Setenv("PATH", "/usr/bin")
	source := filepath.Join(root, "downloaded")
	if err := os.WriteFile(source, []byte("pb-binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	target, err := installBinaryOnly(t.Context(), source, &stderr)
	if want := filepath.Join(root, ".local", "bin", "pb"); err != nil || target != want {
		t.Fatalf("target = %q, %v; want %q", target, err, want)
	}
	if !strings.Contains(stderr.String(), "is not on your PATH") {
		t.Fatalf("message %q does not say ~/.local/bin is off PATH", stderr.String())
	}
}
