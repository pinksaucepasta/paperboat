package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// fakeUpdateAdmin answers paperboatd's admin ops for the update commands and records what was sent.
type fakeUpdateAdmin struct {
	state    string // OpUpdateState's result
	requests []adminapi.Request
}

func (f *fakeUpdateAdmin) install(t *testing.T) {
	original := adminDo
	t.Cleanup(func() { adminDo = original })
	adminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		f.requests = append(f.requests, request)
		if request.Op == adminapi.OpUpdateState {
			return adminapi.Response{OK: true, Result: json.RawMessage(f.state)}, nil
		}
		return adminapi.Response{OK: true}, nil
	}
}

func runUpdateCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	shorttemp.LocalRoot(t)
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), append([]string{"--no-customization", "update"}, args...), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestUpdateSettingsReadsByDefaultAndWritesOnlyChangedValues(t *testing.T) {
	fake := &fakeUpdateAdmin{state: `{"version":"1.2.3","automatic":true,"local_time":"04:00","supported":true}`}
	fake.install(t)
	if code, stdout, stderr := runUpdateCLI(t, "settings"); code != 0 || !strings.Contains(stdout, "Automatic updates: On") ||
		!strings.Contains(stdout, "Daily time: 04:00 ") || len(fake.requests) != 1 || fake.requests[0].Op != adminapi.OpUpdateState {
		t.Fatalf("read: code=%d stdout=%q stderr=%q requests=%v", code, stdout, stderr, fake.requests)
	}

	fake = &fakeUpdateAdmin{state: `{"version":"1.2.3","automatic":true,"local_time":"22:15","supported":true}`}
	fake.install(t)
	code, stdout, stderr := runUpdateCLI(t, "settings", "--time", "22:15", "--json")
	if code != 0 || len(fake.requests) != 2 || fake.requests[0].Op != adminapi.OpUpdateSettings || fake.requests[1].Op != adminapi.OpUpdateState {
		t.Fatalf("time: code=%d stderr=%q requests=%v", code, stderr, fake.requests)
	}
	if got := string(fake.requests[0].Args); got != `{"local_time":"22:15"}` {
		t.Fatalf("only the time must be sent, got %s", got)
	}
	var value struct {
		Data updateSettingsResult `json:"data"`
	}
	if json.Unmarshal([]byte(stdout), &value) != nil || !value.Data.AutomaticUpdates || value.Data.LocalTime != "22:15" {
		t.Fatalf("json %q", stdout)
	}

	fake = &fakeUpdateAdmin{state: `{"version":"1.2.3","automatic":true,"local_time":"04:00","supported":true}`}
	fake.install(t)
	if code, _, stderr := runUpdateCLI(t, "settings", "--auto=false"); code == 0 || !strings.Contains(stderr, "did not confirm") {
		t.Fatalf("an unconfirmed change must fail: code=%d stderr=%q", code, stderr)
	}
	if got := string(fake.requests[0].Args); got != `{"enabled":false}` {
		t.Fatalf("only enabled must be sent, got %s", got)
	}

	// Ported from 5de27f71b6 update_settings_test.go:200 (report §4 T3): opting out (--auto=false) confirms
	// against the state the service then reports, explains that availability checks continue, and preserves
	// the configured 04:00 time — only `enabled` is sent.
	t.Run("opt-out preserves the configured time", func(t *testing.T) {
		fake := &fakeUpdateAdmin{state: `{"version":"1.2.3","automatic":false,"local_time":"04:00","supported":true}`}
		fake.install(t)
		code, stdout, stderr := runUpdateCLI(t, "settings", "--auto=false")
		if code != 0 || !strings.Contains(stdout, "Automatic updates: Off") ||
			!strings.Contains(stdout, "Availability checks continue") ||
			!strings.Contains(stdout, "Daily time: 04:00 ") {
			t.Fatalf("opt-out: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if len(fake.requests) != 2 || fake.requests[0].Op != adminapi.OpUpdateSettings || fake.requests[1].Op != adminapi.OpUpdateState {
			t.Fatalf("opt-out requests=%v", fake.requests)
		}
		if got := string(fake.requests[0].Args); got != `{"enabled":false}` {
			t.Fatalf("only enabled must be sent (time preserved), got %s", got)
		}
	})

	fake = &fakeUpdateAdmin{}
	fake.install(t)
	if code, _, stderr := runUpdateCLI(t, "settings", "--time", "25:60"); code != 2 || len(fake.requests) != 0 || !strings.Contains(stderr, "HH:MM") {
		t.Fatalf("invalid time: code=%d stderr=%q requests=%v", code, stderr, fake.requests)
	}
}

func TestUpdateStatusMapsRootUpdateState(t *testing.T) {
	fake := &fakeUpdateAdmin{state: `{"version":"1.2.3","previous":"1.2.2","available":"1.2.4","automatic":false,"local_time":"04:00",
		"supported":true,"bad":["1.2.4"],"last":{"result":"rolled_back","from":"1.2.3","to":"1.2.4","at":"2026-12-09T10:00:00Z","error":"health check failed","output":"starting\nfatal: listener handover refused"},
		"last_check":"2026-12-09T09:00:00Z","next_check":"2026-12-09T15:00:00Z","last_failure":"release server unreachable"}`}
	fake.install(t)
	code, stdout, stderr := runUpdateCLI(t, "status", "--json")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	var value struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &value); err != nil {
		t.Fatalf("json %q: %v", stdout, err)
	}
	data := value.Data
	settings, _ := data["settings"].(map[string]any)
	if data["runtime_version"] != "1.2.3" || data["update_available"] != true || data["activation_pending"] != false ||
		data["activation_failure"] != "rolled_back: health check failed" || data["activation_output"] != "starting\nfatal: listener handover refused" || data["cli_version"] == nil || settings["enabled"] != false ||
		data["last_result"] != "rolled_back" || data["last_from"] != "1.2.3" || data["last_to"] != "1.2.4" ||
		data["last_at"] != "2026-12-09T10:00:00Z" || data["previous_version"] != "1.2.2" || data["latest_version"] != "1.2.4" ||
		fmt.Sprint(data["bad_versions"]) != "[1.2.4]" || data["pending_version"] != nil ||
		data["last_check"] != "2026-12-09T09:00:00Z" || data["next_check"] != "2026-12-09T15:00:00Z" || data["last_failure"] != "release server unreachable" {
		t.Fatalf("status %v", data)
	}
	code, stdout, stderr = runUpdateCLI(t, "status")
	if code != 0 || !strings.Contains(stdout, "Its last output: fatal: listener handover refused\n") || strings.Contains(stdout, "starting") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestUpdateFromSendsAnAbsolutePathAndRefusesURLs(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("pb-release.tar.gz", []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := &fakeUpdateAdmin{}
	fake.install(t)
	if code, _, stderr := runUpdateCLI(t, "--from", "pb-release.tar.gz"); code != 0 || len(fake.requests) != 1 || fake.requests[0].Op != adminapi.OpUpdateFrom {
		t.Fatalf("code=%d stderr=%q requests=%v", code, stderr, fake.requests)
	}
	var args adminapi.UpdateFromArgs
	if json.Unmarshal(fake.requests[0].Args, &args) != nil || !filepath.IsAbs(args.Path) || filepath.Base(args.Path) != "pb-release.tar.gz" || args.Force {
		t.Fatalf("args %s", fake.requests[0].Args)
	}
	fake = &fakeUpdateAdmin{}
	fake.install(t)
	if code, _, stderr := runUpdateCLI(t, "--from", "pb-release.tar.gz", "--force"); code != 0 || len(fake.requests) != 1 || json.Unmarshal(fake.requests[0].Args, &args) != nil || !args.Force {
		t.Fatalf("--force: code=%d stderr=%q requests=%v", code, stderr, fake.requests)
	}
	fake = &fakeUpdateAdmin{}
	fake.install(t)
	if code, _, stderr := runUpdateCLI(t, "--from", "https://example.test/pb"); code == 0 || len(fake.requests) != 0 || !strings.Contains(stderr, "local release file") {
		t.Fatalf("url: code=%d stderr=%q requests=%v", code, stderr, fake.requests)
	}
}
