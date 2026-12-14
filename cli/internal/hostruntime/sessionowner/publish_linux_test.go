package sessionowner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// Report §5/T5(3): fixtures used to bypass PublishSessions (publishForTest wrote the descriptor JSON directly,
// 0644, unvalidated), so publish validation and atomicity were never exercised. Publish through the real
// PublishSessions instead: a valid descriptor reads back through Read and the catalog, an invalid one is
// refused without writing anything.
func TestPublishSessionsPublishesValidatesAndReadsBack(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root custody checks refuse a catalog under /tmp; run as the login user")
	}
	// The statedir test root lives under /tmp, whose sticky parent only user mode's catalog may sit under
	// (catalog_sticky_unix_test.go); system mode refuses it by design. Create the roots directly under /tmp
	// (0600-0700, ours) rather than under $TMPDIR, whose ancestors a CI image may leave group-writable —
	// checkCatalogRoot walks every ancestor.
	t.Setenv(usermode.Env, "1")
	base, err := os.MkdirTemp("/tmp", "pbpub-state-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	run, err := os.MkdirTemp("/tmp", "pbpub-run-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(run) })
	t.Cleanup(statedir.SetBaseForTest(base, run))
	executable, source, err := installsource.Current()
	if err != nil {
		t.Fatal(err)
	}
	generation, err := VersionGeneration(source.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	runtimeRoot := t.TempDir()
	if err := os.Chmod(runtimeRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	descriptor := Descriptor{
		Schema: Schema, Generation: generation, Instance: SessionsInstance, Source: source,
		Executable: filepath.Clean(executable), RuntimeRoot: runtimeRoot,
		Endpoint: "/tmp/pbpub-" + generation[:8] + ".sock",
		UID:      os.Getuid(), GID: os.Getgid(), Workspace: t.TempDir(), Shell: "/bin/sh",
	}

	t.Run("publishes and reads back through the catalog", func(t *testing.T) {
		if err := PublishSessions(descriptor); err != nil {
			t.Fatal(err)
		}
		got, err := Read(SessionsDescriptorPath(generation))
		if err != nil || got != descriptor {
			t.Fatalf("read back: %+v, %v", got, err)
		}
		catalog := Catalog{Root: SessionsCatalogRoot(), Maximum: 2}
		all, err := catalog.ReadAll(t.Context(), SessionsInstance)
		if err != nil || len(all) != 1 || all[0] != descriptor {
			t.Fatalf("catalog: %+v, %v", all, err)
		}
		// The real publish is atomic and owner-only (the old bypass wrote 0644).
		info, err := os.Stat(SessionsDescriptorPath(generation))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("descriptor mode = %v, %v, want 0600", info.Mode(), err)
		}
		if _, err := os.Stat(sessionsPath(generation, ".pid")); err != nil {
			t.Fatalf("pid file PublishSessions writes for __sessions --stop: %v", err)
		}
	})

	t.Run("refuses an invalid descriptor without writing it", func(t *testing.T) {
		invalid := descriptor
		invalid.Generation = strings.Repeat("b", 32)
		invalid.Instance = "" // Validate refuses: a sessions child never publishes anonymously
		if err := PublishSessions(invalid); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid descriptor: %v, want ErrInvalid", err)
		}
		if _, err := os.Stat(SessionsDescriptorPath(invalid.Generation)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("invalid descriptor was written: %v", err)
		}
	})

	t.Run("refuses beyond Maximum", func(t *testing.T) {
		// Blocked on fix/l9-hostservice (report L11): PublishSessions self-publish has no Catalog.Maximum
		// check yet, while ReadAll hard-fails past Maximum. Unskip when that lane lands the refusal.
		t.Skip("blocked on fix/l9-hostservice (L11): PublishSessions does not enforce Catalog.Maximum yet")
	})
}
