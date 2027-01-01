package privateproxyconfig

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestKDEFileIsThereBeforeTheBrowserStarts(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, ".config", "kioslaverc")
	if err := os.Mkdir(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := KeepKDEFile(home); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("written for a user without KDE")
	}
	if err := os.WriteFile(filepath.Join(home, ".config", "kdeglobals"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"[Proxy Settings]\nProxyType=0\n", "the user's own"} {
		if err := KeepKDEFile(home); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(file); err != nil || string(got) != content {
			t.Fatalf("%q %v", got, err)
		}
		if err := os.WriteFile(file, []byte("the user's own"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBrowserPolicyComesAndGoesAndLeavesACompanysAlone(t *testing.T) {
	etc := t.TempDir()
	roots := []string{filepath.Join(etc, "opt", "chrome"), filepath.Join(etc, "chromium")}
	company := filepath.Join(roots[1], "policies", "managed", "company.json")
	if err := os.MkdirAll(filepath.Dir(company), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(company, []byte(`{"ProxyMode":"system"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := setBrowserPolicy(roots, "http://elsewhere.example.test/p.pac"); !errors.Is(err, ErrUntrustedPAC) {
		t.Fatalf("a foreign PAC was taken: %v", err)
	}
	before := syscall.Umask(0o077) // paperboatd's
	err := setBrowserPolicy(roots, ownPAC)
	syscall.Umask(before)
	if err != nil {
		t.Fatal(err)
	}
	for path, mode := filepath.Join(roots[0], browserPolicyFile), os.FileMode(0o644); path != etc; path, mode = filepath.Dir(path), 0o755 {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Fatalf("the user's browser cannot read %s: %v %v", path, info, err)
		}
	}
	var policy map[string]map[string]string
	body, err := os.ReadFile(filepath.Join(roots[0], browserPolicyFile))
	if err != nil || json.Unmarshal(body, &policy) != nil || policy["ProxySettings"]["ProxyPacUrl"] != ownPAC || policy["ProxySettings"]["ProxyMode"] != "pac_script" {
		t.Fatalf("%s %v", body, err)
	}
	if _, err := os.Stat(filepath.Join(roots[1], browserPolicyFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("set beside a company's own proxy")
	}
	if err := removeBrowserPolicy(roots); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(roots[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("empty folders stayed")
	}
	if _, err := os.Stat(company); err != nil {
		t.Fatal("the company's file is gone")
	}
}
