package inspector

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func reloaded(t *testing.T, path string) *Store {
	t.Helper()
	store := NewStore()
	if err := store.RestorePolicies(path); err != nil {
		t.Fatal(err)
	}
	return store
}

// Capture the owner enabled is still on after a runtime restart (a new Store), with its body modes, so the next
// request is captured without anyone re-enabling it, until it is forgotten.
func TestCapturePolicySurvivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tunnel", "inspector-policies.json")
	first := reloaded(t, path)
	if err := first.SetPolicy("tunnel_a", ResourcePolicy{Enabled: true, CaptureRequestBody: true, CaptureResponseBody: true, CaptureRaw: true, ResourceGeneration: 7}); err != nil {
		t.Fatal(err)
	}
	if err := first.SetPolicy("tunnel_b", ResourcePolicy{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := first.SetPolicy("tunnel_off", ResourcePolicy{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("policy file = %v, %v; want owner-only", info, err)
		}
	}

	second := reloaded(t, path)
	if !second.Enabled("tunnel_a") || !second.Enabled("tunnel_b") || second.Enabled("tunnel_off") {
		t.Fatal("enabled temporary tunnels were not restored exactly")
	}
	a := second.policies["tunnel_a"]
	if !a.CaptureRequestBody || !a.CaptureResponseBody || !a.CaptureRaw || a.ResourceGeneration != 0 {
		t.Fatalf("restored policy = %+v, want bodies and raw on and no stored generation", a)
	}
	if _, err := second.TryBegin("tunnel_b"); err != nil {
		t.Fatalf("capture after restart: %v", err)
	}

	for _, id := range []string{"tunnel_a", "tunnel_b"} {
		if err := second.Forget(id); err != nil {
			t.Fatal(err)
		}
	}
	if reloaded(t, path).Enabled("tunnel_b") {
		t.Fatal("a forgotten policy came back")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("policy file with no enabled capture: %v", err)
	}
}

// Stopping the runtime revokes every running temporary tunnel; their capture is on again after the next start.
func TestStoppingKeepsCapturePolicies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tunnel", "inspector-policies.json")
	store, running := reloaded(t, path), true
	store.SaveWhile(func() bool { return running })
	for _, id := range []string{"tunnel_a", "tunnel_ended"} {
		if err := store.SetPolicy(id, ResourcePolicy{Enabled: true, CaptureRequestBody: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Revoke("tunnel_ended"); err != nil {
		t.Fatal(err)
	}
	running = false
	if err := store.Revoke("tunnel_a"); err != nil {
		t.Fatal(err)
	}
	if store.Enabled("tunnel_a") {
		t.Fatal("a revoked temporary tunnel still captures")
	}
	restarted := reloaded(t, path)
	if !restarted.Enabled("tunnel_a") || restarted.Enabled("tunnel_ended") {
		t.Fatal("want capture back on for the running temporary tunnel only")
	}
}

// Revoking a temporary tunnel removes its policy from the file on disk, so a restart does not bring it back; revoking an
// id the file never held leaves the remaining policies intact.
func TestRevokeRemovesPolicyFromDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tunnel", "inspector-policies.json")
	store := reloaded(t, path)
	if err := store.SetPolicy("tunnel_a", ResourcePolicy{Enabled: true, CaptureRequestBody: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPolicy("tunnel_b", ResourcePolicy{Enabled: true, CaptureResponseBody: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.Revoke("tunnel_a"); err != nil {
		t.Fatalf("revoke tunnel_a: %v", err)
	}
	if err := store.Revoke("tunnel_unknown"); err != nil {
		t.Fatalf("revoke unknown id: %v", err)
	}

	restarted := reloaded(t, path)
	if restarted.Enabled("tunnel_a") {
		t.Fatal("revoked temporary tunnel came back after a restart")
	}
	if !restarted.Enabled("tunnel_b") {
		t.Fatal("untouched temporary tunnel lost its policy after a revoke")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file policyFile
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatalf("policy file is corrupt: %v", err)
	}
	if file.Schema != policyFileSchema || len(file.Policies) != 1 || file.Policies["tunnel_b"].ResponseBody != true {
		t.Fatalf("policy file = %+v, want only tunnel_b", file)
	}
}
