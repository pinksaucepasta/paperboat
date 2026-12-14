package config

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The system daemon cannot open a login keychain: pairing from a GUI session stored the sign-in there and the
// macOS daemon reported its account credentials unavailable. The shared sign-in is an owner-only file instead.
func TestSignInTheDaemonReadsIsAnOwnerOnlyFile(t *testing.T) {
	shorttemp.LocalRoot(t)
	previous := daemonReadsKeychain
	t.Cleanup(func() { daemonReadsKeychain = previous })
	daemonReadsKeychain = false
	root := t.TempDir()
	t.Setenv(EnvConfigPath, filepath.Join(root, "default", "config.json"))
	cfg, err := Load(filepath.Join(root, "profile", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := ProfileStoreFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	files, ok := store.Secrets.(FileSecretStore)
	if !ok {
		t.Fatalf("sign-in store %T is not readable by a system daemon", store.Secrets)
	}
	if err := files.Set("access", "secret-value"); err != nil {
		t.Fatal(err)
	}
	if value, err := files.Get("access"); err != nil || value != "secret-value" {
		t.Fatalf("read back: %q %v", value, err)
	}
	if runtime.GOOS == "windows" {
		return // the directory's access list guards it there
	}
	for path, mode := range map[string]os.FileMode{files.Dir: 0o700, files.path("access"): 0o600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Fatalf("%s: %v %v, want %o", path, info, err, mode)
		}
	}
}
