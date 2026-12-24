package containers

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Only a global claim with a DSN requires reporting; without a DSN only the setting does.
func TestReportingIsRequiredOnlyOnManagedGlobalNodes(t *testing.T) {
	claimed := func(scope string) string {
		dir := t.TempDir()
		body := `{"version":1}`
		if scope != "" {
			body = `{"version":1,"claim":{"scope_type":"` + scope + `"}}`
		}
		if err := os.WriteFile(filepath.Join(dir, "selfhost.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, SentryDSNFile), []byte("https://key@errors.example.test/1"), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	want := []string{"--env", "PAPERBOAT_REPORTING_REQUIRED=1"}
	t.Setenv("PAPERBOAT_REPORTING_REQUIRED", "")
	if got := reportingRequirement(claimed("global")); !slices.Equal(got, want) {
		t.Fatalf("global: %v", got)
	}
	for _, dir := range []string{claimed("account"), claimed("team"), claimed(""), t.TempDir()} {
		if got := reportingRequirement(dir); got != nil {
			t.Fatalf("%s: %v", dir, got)
		}
	}
	bare := claimed("global")
	if err := os.Remove(filepath.Join(bare, SentryDSNFile)); err != nil {
		t.Fatal(err)
	}
	if got := reportingRequirement(bare); got != nil {
		t.Fatalf("without a DSN: %v", got)
	}
	t.Setenv("PAPERBOAT_REPORTING_REQUIRED", "1")
	if got := reportingRequirement(bare); !slices.Equal(got, want) {
		t.Fatalf("required by the setting: %v", got)
	}
	t.Setenv("PAPERBOAT_REPORTING_REQUIRED", "0")
	if got := reportingRequirement(claimed("global")); got != nil {
		t.Fatalf("opted out: %v", got)
	}
}
