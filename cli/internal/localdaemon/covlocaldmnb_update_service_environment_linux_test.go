//go:build linux

package localdaemon

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// covLocalDmnBStubSystemdAvailable chooses the container/system declaration branch deterministically,
// whatever host runs the test; containerRoot and daemonDeclarationPath both consult this seam.
func covLocalDmnBStubSystemdAvailable(t *testing.T, available bool) {
	t.Helper()
	old := service.SystemdAvailable
	t.Cleanup(func() { service.SystemdAvailable = old })
	service.SystemdAvailable = func() bool { return available }
}

// covLocalDmnBWriteContainerDeclaration writes a valid declaration where a container (no systemd)
// host keeps it, owned by the test process's euid.
func covLocalDmnBWriteContainerDeclaration(t *testing.T, home string) string {
	t.Helper()
	path := filepath.Join(home, ".config", "systemd", "user", "paperboatd.service")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	body := "[Service]\nEnvironment=\"TMPDIR=/private/run\"\nEnvironment=\"XDG_RUNTIME_DIR=/run/user/1000\"\n"
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCovLocalDmnBUpdateServiceEnvironmentOwnerSelection(t *testing.T) {
	// The container declaration is written by the operator, so its expected owner is the euid, not
	// root: expecting uid 0 here would reject the real declaration whenever euid != 0.
	t.Run("container declaration owned by euid is accepted", func(t *testing.T) {
		covLocalDmnBStubSystemdAvailable(t, false)
		home := shorttemp.Dir(t)
		covLocalDmnBWriteContainerDeclaration(t, home)
		got, err := updateServiceEnvironment("linux", home)
		if err != nil {
			t.Fatalf("container declaration owned by euid %d rejected: %v", os.Geteuid(), err)
		}
		if got["HOME"] != home || got["TMPDIR"] != "/private/run" || got["XDG_RUNTIME_DIR"] != "/run/user/1000" || len(got) != 3 {
			t.Fatalf("unexpected environment: %#v", got)
		}
	})

	// Only root can give the declaration to another user; as root euid is 0, so this pins the
	// refusal itself (the accepted case above pins euid-vs-0 selection when euid != 0).
	t.Run("container declaration owned by another user is refused", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("chowning the declaration to another user requires root")
		}
		covLocalDmnBStubSystemdAvailable(t, false)
		home := shorttemp.Dir(t)
		path := covLocalDmnBWriteContainerDeclaration(t, home)
		if err := os.Chown(path, os.Geteuid()+1, -1); err != nil {
			t.Fatal(err)
		}
		got, err := updateServiceEnvironment("linux", home)
		if got != nil {
			t.Fatalf("environment from a foreign-owned declaration = %#v, want nil", got)
		}
		if !errors.Is(err, localapi.ErrUnsafeSocket) {
			t.Fatalf("foreign-owned declaration error = %v, want ErrUnsafeSocket", err)
		}
	})

	// On a systemd host the declaration is the root-owned system unit: a container declaration in
	// the home must not be read instead, and its absence is ErrNotExist (the caller treats that as
	// not installed), never an environment parsed from the wrong file.
	t.Run("systemd host reports missing system declaration", func(t *testing.T) {
		if _, err := os.Lstat("/etc/systemd/system/paperboatd.service"); err == nil {
			t.Skip("system declaration present on this host; missing-file case is not reachable")
		}
		covLocalDmnBStubSystemdAvailable(t, true)
		home := shorttemp.Dir(t)
		covLocalDmnBWriteContainerDeclaration(t, home)
		got, err := updateServiceEnvironment("linux", home)
		if got != nil {
			t.Fatalf("environment = %#v, want nil when the system declaration is missing", got)
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing system declaration error = %v, want ErrNotExist", err)
		}
	})
}
