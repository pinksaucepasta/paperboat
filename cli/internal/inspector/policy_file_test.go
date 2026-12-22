package inspector

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func reloaded(t *testing.T, path string, keep func(string) bool) *Store {
	t.Helper()
	store := NewStore()
	if err := store.RestorePolicies(path, keep); err != nil {
		t.Fatal(err)
	}
	return store
}

// Capture the owner enabled is still on after a runtime restart (a new Store), with its body modes, so the next
// request is captured without anyone re-enabling it; a preview that cannot resume loses its policy.
func TestCapturePolicySurvivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preview", "inspector-policies.json")
	keepAll := func(string) bool { return true }
	first := reloaded(t, path, keepAll)
	if err := first.SetPolicy("preview_a", ResourcePolicy{Enabled: true, CaptureRequestBody: true, CaptureResponseBody: true, CaptureRaw: true, ResourceGeneration: 7}); err != nil {
		t.Fatal(err)
	}
	if err := first.SetPolicy("preview_b", ResourcePolicy{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := first.SetPolicy("preview_off", ResourcePolicy{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("policy file = %v, %v; want owner-only", info, err)
		}
	}

	second := reloaded(t, path, keepAll)
	if !second.Enabled("preview_a") || !second.Enabled("preview_b") || second.Enabled("preview_off") {
		t.Fatal("enabled previews were not restored exactly")
	}
	a := second.policies["preview_a"]
	if !a.CaptureRequestBody || !a.CaptureResponseBody || !a.CaptureRaw || a.ResourceGeneration != 0 {
		t.Fatalf("restored policy = %+v, want bodies and raw on and no stored generation", a)
	}
	if _, err := second.TryBegin("preview_b"); err != nil {
		t.Fatalf("capture after restart: %v", err)
	}

	third := reloaded(t, path, func(id string) bool { return id == "preview_b" })
	if third.Enabled("preview_a") || !third.Enabled("preview_b") {
		t.Fatal("a preview that cannot resume kept its policy")
	}
	if err := third.Forget("preview_b"); err != nil {
		t.Fatal(err)
	}
	if reloaded(t, path, keepAll).Enabled("preview_b") {
		t.Fatal("a forgotten policy came back")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("policy file with no enabled capture: %v", err)
	}
}

// Stopping the runtime revokes every running preview; their capture is on again after the next start.
func TestStoppingKeepsCapturePolicies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preview", "inspector-policies.json")
	keepAll := func(string) bool { return true }
	store, running := reloaded(t, path, keepAll), true
	store.SaveWhile(func() bool { return running })
	for _, id := range []string{"preview_a", "preview_ended"} {
		if err := store.SetPolicy(id, ResourcePolicy{Enabled: true, CaptureRequestBody: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Revoke("preview_ended"); err != nil {
		t.Fatal(err)
	}
	running = false
	if err := store.Revoke("preview_a"); err != nil {
		t.Fatal(err)
	}
	if store.Enabled("preview_a") {
		t.Fatal("a revoked preview still captures")
	}
	restarted := reloaded(t, path, keepAll)
	if !restarted.Enabled("preview_a") || restarted.Enabled("preview_ended") {
		t.Fatal("want capture back on for the running preview only")
	}
}

// Revoking a preview removes its policy from the file on disk, so a restart does not bring it back; revoking an
// id the file never held leaves the remaining policies intact.
func TestRevokeRemovesPolicyFromDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preview", "inspector-policies.json")
	keepAll := func(string) bool { return true }
	store := reloaded(t, path, keepAll)
	if err := store.SetPolicy("preview_a", ResourcePolicy{Enabled: true, CaptureRequestBody: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPolicy("preview_b", ResourcePolicy{Enabled: true, CaptureResponseBody: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.Revoke("preview_a"); err != nil {
		t.Fatalf("revoke preview_a: %v", err)
	}
	if err := store.Revoke("preview_unknown"); err != nil {
		t.Fatalf("revoke unknown id: %v", err)
	}

	restarted := reloaded(t, path, keepAll)
	if restarted.Enabled("preview_a") {
		t.Fatal("revoked preview came back after a restart")
	}
	if !restarted.Enabled("preview_b") {
		t.Fatal("untouched preview lost its policy after a revoke")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file policyFile
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatalf("policy file is corrupt: %v", err)
	}
	if file.Schema != policyFileSchema || len(file.Policies) != 1 || file.Policies["preview_b"].ResponseBody != true {
		t.Fatalf("policy file = %+v, want only preview_b", file)
	}
}
