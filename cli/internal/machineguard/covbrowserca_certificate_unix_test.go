//go:build linux || darwin

package machineguard

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func covBrowserCACreateCA(t *testing.T, state, domain string) []byte {
	t.Helper()
	ca, err := prepareNamespaceCA(state, domain, false)
	if err != nil {
		t.Fatal(err)
	}
	return ca.CertPEM()
}

// existingOnly must load a complete CA but refuse — without creating or
// altering anything — a missing directory, missing files, a symlinked
// directory, a non-regular CA file, and unsafe key permissions.
func TestCovBrowserCAPrepareNamespaceCAExistingOnlyRefusals(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root-owned temporary guard state")
	}
	state := testStateDir(t)
	caDir := func(domain string) string { return filepath.Join(state, "certificates", domain) }

	t.Run("valid existing CA loads", func(t *testing.T) {
		created := covBrowserCACreateCA(t, state, "base.example.test")
		loaded, err := prepareNamespaceCA(state, "base.example.test", true)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(loaded.CertPEM(), created) {
			t.Fatal("existingOnly loaded a different CA than the one created")
		}
	})

	t.Run("missing directory refused and not created", func(t *testing.T) {
		_, err := prepareNamespaceCA(state, "missing.example.test", true)
		if err == nil || !strings.Contains(err.Error(), "approved browser CA is missing") {
			t.Fatalf("missing directory: %v", err)
		}
		if _, err := os.Lstat(caDir("missing.example.test")); !os.IsNotExist(err) {
			t.Fatalf("missing directory was created: %v", err)
		}
	})

	t.Run("missing files refused and not created", func(t *testing.T) {
		dir := caDir("empty.example.test")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := prepareNamespaceCA(state, "empty.example.test", true); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing files: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(dir, "rootCA.pem")); !os.IsNotExist(err) {
			t.Fatalf("missing CA file was created: %v", err)
		}
	})

	t.Run("symlinked directory refused", func(t *testing.T) {
		covBrowserCACreateCA(t, state, "linked.example.test")
		dir := caDir("linked.example.test")
		before, err := os.ReadFile(filepath.Join(dir, "rootCA.pem"))
		if err != nil {
			t.Fatal(err)
		}
		realDir := filepath.Join(state, "linked-ca-real")
		if err := os.Rename(dir, realDir); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realDir, dir); err != nil {
			t.Fatal(err)
		}
		if _, err := prepareNamespaceCA(state, "linked.example.test", true); err == nil || !strings.Contains(err.Error(), "approved browser CA is missing") {
			t.Fatalf("symlinked directory: %v", err)
		}
		info, err := os.Lstat(dir)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("symlink replaced: %v", err)
		}
		after, err := os.ReadFile(filepath.Join(realDir, "rootCA.pem"))
		if err != nil || !bytes.Equal(after, before) {
			t.Fatalf("symlink target changed: %v", err)
		}
	})

	t.Run("non-regular CA file preserved", func(t *testing.T) {
		covBrowserCACreateCA(t, state, "dirfile.example.test")
		path := filepath.Join(caDir("dirfile.example.test"), "rootCA.pem")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := prepareNamespaceCA(state, "dirfile.example.test", true); err == nil || !strings.Contains(err.Error(), "unsafe local browser CA state; preserved") {
			t.Fatalf("directory as rootCA.pem: %v", err)
		}
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() {
			t.Fatalf("planted directory was replaced: %v", err)
		}
	})

	t.Run("unsafe key permissions preserved", func(t *testing.T) {
		covBrowserCACreateCA(t, state, "keyperms.example.test")
		path := filepath.Join(caDir("keyperms.example.test"), "rootCA-key.pem")
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := prepareNamespaceCA(state, "keyperms.example.test", true); err == nil || !strings.Contains(err.Error(), "unsafe machine guard private key permissions; preserved") {
			t.Fatalf("world-readable key: %v", err)
		}
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(after, before) {
			t.Fatalf("key changed: %v", err)
		}
		if info, err := os.Lstat(path); err != nil || info.Mode().Perm() != 0o644 {
			t.Fatalf("key permissions changed: %v %v", info, err)
		}
	})
}
