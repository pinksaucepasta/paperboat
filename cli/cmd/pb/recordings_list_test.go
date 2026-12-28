package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmentmanager"
	irecording "github.com/pinksaucepasta/paperboat/cli/internal/recording"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/spf13/cobra"
)

// recordingListServer holds total recordings and, like paperboat-server, refuses a limit above 200.
// pageStart picks where the page asked for at offset begins; a negative start fails the request.
func recordingListServer(t *testing.T, total int, pageStart func(offset int) int) (string, *atomic.Int32) {
	t.Helper()
	requests := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/teams/acme/recordings" {
			t.Errorf("unexpected request %s", r.URL)
		}
		requests.Add(1)
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		w.Header().Set("Content-Type", "application/json")
		if limit < 1 || limit > 200 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, apiFailure("invalid_request", "null"))
			return
		}
		start := pageStart(offset)
		if start < 0 {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, apiFailure("forbidden", "null"))
			return
		}
		page := recording.List{Recordings: []recording.Recording{}, Total: int64(total)}
		for i := start; i < min(start+limit, total); i++ {
			page.Recordings = append(page.Recordings, recording.Recording{ID: listedRecordingID(i), MachineID: "m_1"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": page})
	}))
	t.Cleanup(server.Close)
	return server.URL, requests
}

func listedRecordingID(i int) string { return fmt.Sprintf("rec_00000000-0000-4000-8000-%012d", i) }

func TestRecordingsListReadsBoundedPages(t *testing.T) {
	for _, tc := range []struct {
		name        string
		total, want int
		requests    int32
		pageStart   func(int) int
		args        []string
	}{
		{"all", 450, 450, 3, func(offset int) int { return offset }, []string{"--all"}},
		{"all, whole pages", 400, 400, 2, func(offset int) int { return offset }, []string{"--all"}},
		{"all, none", 0, 0, 1, func(offset int) int { return offset }, []string{"--all"}},
		{"all, capped", 10100, 10000, 50, func(offset int) int { return offset }, []string{"--all"}},
		{"one page", 450, 7, 1, func(offset int) int { return offset }, []string{"--limit", "7"}},
		// A new recording between requests shifts the offsets: the repeated one is listed once.
		{"shifted", 450, 450, 3, func(offset int) int { return max(offset-1, 0) }, []string{"--all"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, requests := recordingListServer(t, tc.total, tc.pageStart)
			code, out, errOut := runPolicyCLI(t, url, append([]string{"recordings", "list", "--team", "acme", "--json"}, tc.args...)...)
			if code != 0 {
				t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
			}
			var envelope struct {
				Data struct {
					Recordings []recording.Recording `json:"recordings"`
					Total      int64                 `json:"total"`
				}
			}
			if err := json.Unmarshal([]byte(out), &envelope); err != nil {
				t.Fatal(err)
			}
			got := envelope.Data
			if got.Recordings == nil {
				t.Fatalf("recordings is not an array: %.300s", out)
			}
			if len(got.Recordings) != tc.want || got.Total != int64(tc.total) || requests.Load() != tc.requests {
				t.Fatalf("listed %d total %d in %d requests: %.300s", len(got.Recordings), got.Total, requests.Load(), out)
			}
			for i, r := range got.Recordings {
				if r.ID != listedRecordingID(i) {
					t.Fatalf("recording %d is %s", i, r.ID)
				}
			}
		})
	}
}

func TestRecordingsListStopsOnAStallOrAFailedPage(t *testing.T) {
	for _, tc := range []struct {
		name      string
		pageStart func(int) int
		message   string
	}{
		{"offset ignored", func(int) int { return 0 }, "repeated a page of recordings"},
		{"second page refused", func(offset int) int {
			if offset > 0 {
				return -1
			}
			return 0
		}, "permission"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, requests := recordingListServer(t, 450, tc.pageStart)
			code, out, errOut := runPolicyCLI(t, url, "recordings", "list", "--team", "acme", "--all")
			if code == 0 || requests.Load() != 2 || strings.Contains(out, "rec_") || errOut+out == "" || !strings.Contains(errOut+out, tc.message) {
				t.Fatalf("code=%d requests=%d out=%.300s err=%s", code, requests.Load(), out, errOut)
			}
		})
	}
}

// recordingKeyHolder is this computer with an unlocked vault that holds team "acme"'s recording key, that key, and the
// copy of it the server keeps for this account.
func recordingKeyHolder(t *testing.T) (context.Context, hybridkemtest.Key, []byte) {
	t.Helper()
	fixture := newCommandVaultFixture(t)
	if err := fixture.manager.InitializeWithRecovery(context.Background(), []byte("list test password"), nil); err != nil {
		t.Fatal(err)
	}
	var sharing []byte
	if err := fixture.manager.WithUnlockedKeys(context.Background(), func(keys *environmente2ee.VaultKeys) error {
		private, err := hybridkemtest.KeyOf(keys.SharingPrivate)
		if err == nil {
			sharing = private.Public
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	team, err := hybridkemtest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	_, signing, _ := ed25519.GenerateKey(rand.Reader)
	viewerCopy, err := irecording.SealBundle(sharing, "acme", 1, irecording.Bundle{Private: team.Private, Signing: signing})
	if err != nil {
		t.Fatal(err)
	}
	return withEnvDependencies(t.Context(), func(d *envDependencies) {
		d.passwordVault = func(*cobra.Command) (environmentmanager.PasswordVault, error) { return fixture.manager, nil }
	}), team, viewerCopy
}

// pb recordings list shows each recording's kind, name and what ran, opened with the list's key copy only while this
// computer's vault is unlocked, else "(locked)"; an exec recording adds its OS user and exit code.
func TestRecordingsListShowsKindsNamesAndCommands(t *testing.T) {
	unlocked, team, viewerCopy := recordingKeyHolder(t)
	execID, lockedID := listedRecordingID(2), listedRecordingID(3)
	command, err := irecording.SealCommand(team.Public, execID, 1, "ls -la '/tmp/a b'\n\x1b[2J")
	if err != nil {
		t.Fatal(err)
	}
	name, err := irecording.SealName(team.Public, listedRecordingID(1), 1, "deploy box")
	if err != nil {
		t.Fatal(err)
	}
	title, err := irecording.SealCommand(team.Public, listedRecordingID(1), 1, "vim notes.md")
	if err != nil {
		t.Fatal(err)
	}
	ended := time.Now().UTC()
	deploy, three := "dep\u202eloy", int32(3) // a bidi override is shown as a space
	page := recording.List{Total: 3, TeamID: "acme", ViewerKey: &recording.SealedKey{Generation: 1, Sealed: viewerCopy}, Recordings: []recording.Recording{
		{ID: listedRecordingID(1), MachineID: "m_1", MachineName: "prod", Kind: recording.KindTerminal, NameSealed: name, CommandSealed: title, Trigger: recording.TriggerRule, State: recording.StateRecording, KeyGeneration: 1, StartedAt: ended},
		{ID: execID, MachineID: "m_1", MachineName: "prod", Kind: recording.KindExec, CommandSealed: command, RunAs: &deploy, ExitCode: &three, Trigger: recording.TriggerRule, State: "ended", KeyGeneration: 1, StartedAt: ended, EndedAt: &ended},
		{ID: lockedID, MachineID: "m_1", MachineName: "prod", Kind: recording.KindExec, CommandSealed: []byte("sealed to another key, too short"), Trigger: recording.TriggerRule, State: recording.StateRecording, KeyGeneration: 1, StartedAt: ended},
	}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": page})
	}))
	t.Cleanup(server.Close)
	listCLI := func(ctx context.Context, args ...string) string {
		t.Helper()
		root := t.TempDir()
		configPath := filepath.Join(root, "config.json")
		writeTestProfile(t, root, configPath, server.URL)
		var stdout, stderr bytes.Buffer
		if code := run(ctx, append([]string{"--config", configPath, "--workspace", "acme", "recordings", "list", "--team", "acme"}, args...), &stdout, &stderr); code != 0 {
			t.Fatalf("code=%d out=%s err=%s", code, stdout.String(), stderr.String())
		}
		return stdout.String()
	}
	out := listCLI(unlocked)
	lines := strings.Split(out, "\n")
	if !strings.Contains(lines[0], "  prod  ") || !strings.HasSuffix(lines[0], "  terminal  rule  recording  deploy box  vim notes.md") ||
		!strings.HasSuffix(lines[1], "  exec  rule  ended  dep loy  exit 3  ls -la '/tmp/a b'  [2J") ||
		!strings.HasSuffix(lines[2], "  exec  rule  recording  -  running  (locked)") {
		t.Fatalf("table:\n%s", out)
	}
	var envelope struct {
		Data struct {
			Recordings []struct {
				ID      string  `json:"id"`
				Kind    string  `json:"kind"`
				RunAs   *string `json:"run_as"`
				Name    *string `json:"name"`
				Command *string `json:"command"`
			} `json:"recordings"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(listCLI(unlocked, "--json")), &envelope); err != nil {
		t.Fatal(err)
	}
	got := envelope.Data.Recordings
	if len(got) != 3 || got[0].Kind != recording.KindTerminal || got[0].Name == nil || *got[0].Name != "deploy box" || got[0].Command == nil || got[1].Name != nil || got[1].Kind != recording.KindExec || got[1].Command == nil ||
		*got[1].Command != "ls -la '/tmp/a b'\n\x1b[2J" || got[1].RunAs == nil || *got[1].RunAs != deploy || got[2].Command != nil {
		t.Fatalf("json = %+v", got)
	}
	locked := withEnvDependencies(t.Context(), func(d *envDependencies) {
		d.passwordVault = func(*cobra.Command) (environmentmanager.PasswordVault, error) {
			return environmentmanager.PasswordVault{}, environmentmanager.ErrVaultLocked
		}
	})
	if out := listCLI(locked); !strings.Contains(out, "dep loy  exit 3  (locked)") || !strings.Contains(out, "terminal  rule  recording  (locked)") || strings.Contains(out, "deploy box") || strings.Contains(out, "/tmp/a b") {
		t.Fatalf("locked table:\n%s", out)
	}
}

// Deleted recordings are listed only when asked for: the flag asks the server for them.
func TestRecordingsListAsksForDeletedOnes(t *testing.T) {
	var asked atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Store(r.URL.Query().Get("deleted"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": recording.List{Recordings: []recording.Recording{}}})
	}))
	t.Cleanup(server.Close)
	client := api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
	for deleted, want := range map[bool]string{false: "", true: "true"} {
		if _, err := client.ListRecordings(context.Background(), "acme", "", deleted, 50); err != nil || asked.Load() != want {
			t.Fatalf("deleted %v asked %q, %v", deleted, asked.Load(), err)
		}
	}
}
