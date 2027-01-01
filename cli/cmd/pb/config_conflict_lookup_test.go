package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// A comparison of a path with no conflict once printed only the generic "could not finish the command".
func TestConfigLookupRefusalsReachTheUser(t *testing.T) {
	item := api.ConfigSyncEnvironmentState{Alias: "laptop", MachineID: "machine_1", EnvironmentID: "env_1"}
	_, conflictErr := findConfigConflict(item, "/home/u/.bashrc")
	_, environmentErr := selectConfigEnvironments([]api.ConfigSyncEnvironmentState{item}, "missing")
	for want, err := range map[string]error{"no configuration conflict": conflictErr, "was not found": environmentErr} {
		message := commandFailureMessage(err, classifyCommandFailure(err))
		if !strings.Contains(message, want) || !strings.Contains(message, "pb config status") {
			t.Fatalf("message = %q, want %q and the next step", message, want)
		}
	}
}

// The refusal once ended with the whole `Usage:` help, as if the arguments were wrong.
func TestConfigRefusalsDoNotPrintCommandHelp(t *testing.T) {
	_, err := findConfigConflict(api.ConfigSyncEnvironmentState{Alias: "laptop"}, "/x")
	if printsUsage(err) || !printsUsage(usageError{publicMessage: "bad flag"}) {
		t.Fatalf("printsUsage: refusal=%v, misuse=%v", printsUsage(err), printsUsage(usageError{publicMessage: "bad flag"}))
	}
}

// pb config status once dropped the skipped paths the server holds, so a link or an unsafe file was never named.
func TestConfigStatusNamesSkippedPaths(t *testing.T) {
	var item api.ConfigSyncEnvironmentState
	if err := json.Unmarshal([]byte(`{"alias":"m","skipped":[{"path":"cfg/app/link.txt","reason":"unsupported_file_type"}]}`), &item); err != nil {
		t.Fatal(err)
	}
	lines := configSkippedLines(item)
	if len(lines) != 1 || lines[0] != "  skipped cfg/app/link.txt: unsupported file type" {
		t.Fatalf("lines = %q", lines)
	}
	if encoded, _ := json.Marshal(item); !strings.Contains(string(encoded), `"skipped":[{"path":"cfg/app/link.txt"`) {
		t.Fatalf("--json drops the skipped paths: %s", encoded)
	}
}

// A file over a limit names the limit and what to do.
func TestConfigStatusNamesTheSizeLimit(t *testing.T) {
	item := api.ConfigSyncEnvironmentState{Skipped: []api.ConfigSyncPathSummary{{Path: "cfg/big", Reason: "max_file_bytes", Detail: "at most 25 MiB"}}}
	want := `  skipped cfg/big: too large to sync (at most 25 MiB per file); leave it out with "exclude", or make it smaller`
	if lines := configSkippedLines(item); len(lines) != 1 || lines[0] != want {
		t.Fatalf("lines = %q, want %q", lines, want)
	}
}

// A file another account owns names that owner, so the user knows whose file to fix.
func TestConfigStatusNamesOwnerOfForeignFile(t *testing.T) {
	var item api.ConfigSyncEnvironmentState
	if err := json.Unmarshal([]byte(`{"alias":"w","skipped":[{"path":"cfg/a.txt","reason":"owned_by_other_user","detail":"DESKTOP\\bob"}]}`), &item); err != nil {
		t.Fatal(err)
	}
	want := `  skipped cfg/a.txt: owned by DESKTOP\bob, not you, Administrators or SYSTEM`
	if lines := configSkippedLines(item); len(lines) != 1 || lines[0] != want {
		t.Fatalf("lines = %q, want %q", lines, want)
	}
}

// A machine enrolled again with an old file on disk reports a conflict; status once printed only the word "conflict".
func TestConfigStatusNamesConflictsAndHowToResolve(t *testing.T) {
	var item api.ConfigSyncEnvironmentState
	if err := json.Unmarshal([]byte(`{"alias":"rx41n-l","state":"conflict","conflicts":[{"path":"cfg/settings.json","reason":"concurrent_update"}]}`), &item); err != nil {
		t.Fatal(err)
	}
	lines := configConflictLines(item)
	want := "  conflict cfg/settings.json: concurrent update; edit the file on the machine if needed, then keep one with `pb config conflict resolve rx41n-l cfg/settings.json --keep machine` or `--keep repository`"
	if len(lines) != 1 || lines[0] != want {
		t.Fatalf("lines = %q", lines)
	}
}

// What a team's policy asks is named with the command that accepts and the one that declines; what kept it from starting is said.
func TestConfigStatusNamesTheTeamsRequest(t *testing.T) {
	root := t.TempDir()
	_ = testRuntimeRoot(t, filepath.Join(root, "state"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/config-sync/status" {
			http.NotFound(w, r)
			return
		}
		writeAPIData(t, w, api.ConfigSyncStatus{Environments: []api.ConfigSyncEnvironmentState{
			{MachineID: "machine1", Alias: "laptop", TeamRequest: &api.ConfigTeamRequest{TeamName: "Acme", RepositoryName: "acme/config"}},
			{MachineID: "machine3", Alias: "nas", TeamRequest: &api.ConfigTeamRequest{TeamName: "Acme", RepositoryName: "acme/config", Replaces: &api.ConfigSyncSource{Name: "me/dotfiles"}}},
			{MachineID: "machine4", Alias: "ci", TeamRequest: &api.ConfigTeamRequest{TeamName: "Acme", RepositoryName: "acme/config", Branch: "live", Replaces: &api.ConfigSyncSource{Name: "acme/config", Branch: "main"}}},
			{MachineID: "machine5", Alias: "box", State: "pending", ErrorCode: "review_required", Review: []api.ConfigSyncPathSummary{{Path: "a"}, {Path: "b"}, {Path: "c"}, {Path: "d"}}},
			{MachineID: "machine6", Alias: "edited", State: "pending", ErrorCode: "configuration_changed"},
			{MachineID: "machine2", Alias: "build", TeamFailure: "The repository is not connected."},
		}})
	}))
	t.Cleanup(server.Close)
	configPath := filepath.Join(root, "config.json")
	writeTestProfile(t, root, configPath, server.URL)
	_, output, err := configExecute(t, "--config", configPath, "config", "status")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Team Acme wants to sync its config here from acme/config.", "`pb config sync apply`", "`pb config unassign laptop`", "from acme/config (live) instead of acme/config (main).", "from acme/config instead of me/dotfiles. Run `pb config sync apply` on this machine to switch, or decline in the console.", "did not start: The repository is not connected.",
		"Waiting for your yes: the repository has changes to a, b, c and 1 more. Run `pb config approve box`", "Waiting for your yes: the config sync files changed. Run `pb config sync apply`"} {
		if !strings.Contains(output, want) {
			t.Errorf("%q is missing in:\n%s", want, output)
		}
	}
}
