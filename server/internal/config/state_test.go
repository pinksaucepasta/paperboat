package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func loadState(t *testing.T, env map[string]string) (Config, error) {
	t.Helper()
	return Load(context.Background(), LoadOptions{
		LookupEnv: func(k string) (string, bool) { v, ok := env[k]; return v, ok },
		ReadFile:  os.ReadFile,
	})
}

// stateDir is an empty state directory the server accepts: t.TempDir() may be created 0755 under the umask.
func stateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestStateDirectoryGeneratesKeysOnceAndReusesThem(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	env := map[string]string{"PAPERBOAT_ENV": "production", "PAPERBOAT_DOMAIN": "example.test", "PAPERBOAT_STATE_DIRECTORY": dir}
	first, err := loadState(t, env)
	if err != nil {
		t.Fatal(err)
	}
	s := first.Secrets
	if len(s.SessionKeys) != 1 || len(s.SessionKeys[0]) < 32 || len(s.EncryptionKey) < 32 || len(s.EdgeControlCredential) < 32 ||
		len(s.MintSigningKeys) != 1 || !strings.HasPrefix(s.MintSigningKeys[0], "current:") {
		t.Fatalf("generated secrets: %d session keys, mint %d", len(s.SessionKeys), len(s.MintSigningKeys))
	}
	for _, name := range []string{"session_keys", "encryption_key", "mint_signing_keys", "edge_control_credential"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", name, err, info)
		}
	}
	// A restart reuses every key.
	second, err := loadState(t, env)
	if err != nil || !reflect.DeepEqual(first.Secrets, second.Secrets) {
		t.Fatalf("restart generated new keys: %v", err)
	}
	// Production validation finds the keys strong (the provider secrets are still missing).
	if err := first.Validate(); err == nil || strings.Contains(err.Error(), "production secrets") || strings.Contains(err.Error(), "mint") || strings.Contains(err.Error(), "edge control") {
		t.Fatalf("generated keys refused: %v", err)
	}
	// Rotation: the new key first, the old one kept.
	if err := os.WriteFile(filepath.Join(dir, "session_keys"), []byte("new-session-key-0123456789abcdef0123,"+s.SessionKeys[0]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rotated, err := loadState(t, env); err != nil || len(rotated.Secrets.SessionKeys) != 2 || rotated.Secrets.SessionKeys[1] != s.SessionKeys[0] {
		t.Fatalf("rotated ring not read: %v", err)
	}
}

func TestStateDirectoryKeepsGivenKeysAndRefusesLooseFiles(t *testing.T) {
	dir := stateDir(t)
	given, err := loadState(t, map[string]string{"PAPERBOAT_STATE_DIRECTORY": dir, "PAPERBOAT_SESSION_KEYS": "given-session-key"})
	if err != nil || len(given.Secrets.SessionKeys) != 1 || given.Secrets.SessionKeys[0] != "given-session-key" {
		t.Fatalf("given key replaced: %v %v", err, given.Secrets.SessionKeys)
	}
	if _, err := os.Stat(filepath.Join(dir, "session_keys")); !os.IsNotExist(err) {
		t.Fatal("a given key was also generated")
	}
	if err := os.Chmod(filepath.Join(dir, "encryption_key"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(t, map[string]string{"PAPERBOAT_STATE_DIRECTORY": dir}); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("a group-readable key was accepted: %v", err)
	}
	if _, err := loadState(t, map[string]string{"PAPERBOAT_STATE_DIRECTORY": "relative/state"}); err == nil {
		t.Fatal("a relative state directory was accepted")
	}
	if plain, err := loadState(t, nil); err != nil || plain.Secrets.EdgeControlCredential != "" {
		t.Fatal("without a state directory nothing may be generated")
	}
}

func TestStateDirectoryConcurrentStartsAgree(t *testing.T) {
	dir := stateDir(t)
	var wg sync.WaitGroup
	keys := make([]string, 8)
	for i := range keys {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cfg, err := loadState(t, map[string]string{"PAPERBOAT_STATE_DIRECTORY": dir})
			if err != nil {
				t.Error(err)
				return
			}
			keys[i] = cfg.Secrets.EncryptionKey
		}()
	}
	wg.Wait()
	for _, k := range keys {
		if k != keys[0] || k == "" {
			t.Fatal("concurrent starts generated different keys")
		}
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, ".new-*")); len(leftovers) != 0 {
		t.Fatalf("temporary files left: %v", leftovers)
	}
}

func TestStateDirectoryIsNotUsedWithSeveralInstances(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	cfg := Default()
	cfg.StateDirectory, cfg.ServerInstances = dir, 3
	if err := cfg.loadGeneratedSecrets(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err == nil || len(cfg.Secrets.MintSigningKeys) != 0 {
		t.Fatalf("instances sharing a database must be given the keys, not generate their own (%v)", err)
	}
}

func TestEmptyEnvironmentValuesKeepDerivedNames(t *testing.T) {
	env := map[string]string{"PAPERBOAT_DOMAIN": "example.test"}
	want, err := loadState(t, env)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"PAPERBOAT_PUBLIC_BASE_URL", "PAPERBOAT_BROWSER_LOGIN_ORIGIN", "PAPERBOAT_ALLOWED_ORIGINS",
		"PAPERBOAT_RUNTIME_BASE_DOMAIN", "PAPERBOAT_LOCAL_ACCESS_BASE_DOMAIN", "PAPERBOAT_MAIL_FROM", "PAPERBOAT_RELEASE_BASE_URL"} {
		env[name] = ""
	}
	got, err := loadState(t, env)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("empty optional variables changed the config (%v)", err)
	}
}

func TestStateDirectoryRefusesSymlinksAndOpenDirectories(t *testing.T) {
	root := t.TempDir()
	env := func(dir string) map[string]string {
		return map[string]string{"PAPERBOAT_ENV": "production", "PAPERBOAT_DOMAIN": "example.test", "PAPERBOAT_STATE_DIRECTORY": dir}
	}
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if _, err := loadState(t, env(link)); err == nil || !strings.Contains(err.Error(), "real directory") {
		t.Fatalf("a symlinked state directory was accepted: %v", err)
	}
	open := filepath.Join(root, "open")
	if err := os.Mkdir(open, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(t, env(open)); err == nil || !strings.Contains(err.Error(), "not writable by others") {
		t.Fatalf("a world-writable state directory was accepted: %v", err)
	}
	// A key file that is a symlink to a readable-only-by-us file is still refused: it could be swapped.
	target := filepath.Join(root, "target")
	if err := os.WriteFile(target, []byte("planted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(real, "encryption_key")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(t, env(real)); err == nil || !strings.Contains(err.Error(), "symlinks and special files are refused") {
		t.Fatalf("a symlinked key file was accepted: %v", err)
	}
}

func TestStateDirectoryKeyRingsAndMintKeyID(t *testing.T) {
	dir := stateDir(t)
	if err := os.WriteFile(filepath.Join(dir, "session_keys"), []byte("new-session-key-0123456789abcdef0123\nold-session-key-0123456789abcdef0123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadState(t, map[string]string{"PAPERBOAT_STATE_DIRECTORY": dir})
	if err != nil || len(cfg.Secrets.SessionKeys) != 2 {
		t.Fatalf("a two-line key ring must load as two keys: %v %d", err, len(cfg.Secrets.SessionKeys))
	}
	empty := stateDir(t)
	if _, err := loadState(t, map[string]string{"PAPERBOAT_STATE_DIRECTORY": empty, "PAPERBOAT_MINT_ACTIVE_KEY_ID": " "}); err == nil {
		t.Fatal("an empty mint key id generated a key")
	}
	if _, err := os.Stat(filepath.Join(empty, "mint_signing_keys")); !os.IsNotExist(err) {
		t.Fatal("a broken mint key file was written")
	}
}

// An emergency run needs new keys beside the old ones; the server that made its keys makes those too.
func TestServerReplacesTheKeysItMade(t *testing.T) {
	dir := stateDir(t)
	env := map[string]string{"PAPERBOAT_STATE_DIRECTORY": dir}
	load := func() Config {
		t.Helper()
		cfg, err := loadState(t, env)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	before := load()
	for range 2 { // a second try changes nothing more
		if err := before.AddKeys(time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
	both := load()
	ring := strings.Split(both.Secrets.EncryptionKey, ",")
	if len(both.Secrets.SessionKeys) != 2 || both.Secrets.SessionKeys[1] != before.Secrets.SessionKeys[0] || len(ring) != 2 || ring[1] != before.Secrets.EncryptionKey ||
		len(both.Secrets.MintSigningKeys) != 2 || both.Secrets.MintSigningKeys[1] != before.Secrets.MintSigningKeys[0] || both.CLIAuth.MintActiveKeyID != "key-20261226-080000" {
		t.Fatal("the new keys are not in use beside the old ones")
	}
	if err := both.DropOldKeys(); !errors.Is(err, ErrStateShared) {
		t.Fatalf("while another server process uses the keys: %v", err)
	}
	if err := both.stateHeld.Close(); err != nil {
		t.Fatal(err)
	}
	if err := before.DropOldKeys(); err == nil {
		t.Fatal("a process that does not use the new keys yet dropped the old ones")
	}
	before.stateHeld.Close()
	both = load()
	if err := both.DropOldKeys(); err != nil {
		t.Fatal(err)
	}
	after := load()
	if after.Secrets.EncryptionKey != ring[0] || !reflect.DeepEqual(after.Secrets.SessionKeys, both.Secrets.SessionKeys[:1]) || !reflect.DeepEqual(after.Secrets.MintSigningKeys, both.Secrets.MintSigningKeys[:1]) {
		t.Fatal("an old key stayed, or a new one went")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".new-*")); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
	env["PAPERBOAT_MINT_ACTIVE_KEY_ID"] = strings.Split(after.Secrets.MintSigningKeys[0], ":")[0]
	if named := load(); named.ReplaceableKeys() {
		t.Fatal("a server whose signing key was named would keep the old one")
	}
	env["PAPERBOAT_SESSION_KEYS"] = "given-session-key"
	if given := load(); given.ReplaceableKeys() || given.AddKeys(time.Now()) == nil {
		t.Fatal("a server that was given a key replaced its keys")
	}
}
