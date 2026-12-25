package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
)

func runShare(t *testing.T, configPath string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	command := newRootCommand()
	var out, errOut bytes.Buffer
	command.SetOut(&out)
	command.SetErr(&errOut)
	command.SetArgs(append([]string{"--config", configPath, "--no-customization", "share"}, args...))
	ctx, finish := context.WithTimeout(context.Background(), 10*time.Second)
	defer finish()
	err = command.ExecuteContext(ctx)
	return out.String(), errOut.String(), err
}

type shareAnswer struct {
	OK   bool `json:"ok"`
	Data struct {
		Transfers []json.RawMessage `json:"transfers"`
		Link      *madeLink         `json:"link"`
	} `json:"data"`
	Error *cliJSONError `json:"error"`
}

// shareRequest is the document of the share route.
type shareRequest struct {
	FileIDs    []string  `json:"file_ids"`
	AccessMode string    `json:"access_mode"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// shareOperation is the answer of the share route.
const shareOperation = `{"schema":"paperboat.tunnel/v1","kind":"operation","id":"op_01","resource_kind":"tunnel","resource_id":"prv_01","phase":"connecting","state":"running","progress":1,"retrying":false,"correlation_id":"correlation_01","created_at":"2026-08-30T12:00:00Z","updated_at":"2026-08-30T12:00:00Z"}`

func TestShareMakesOneLinkForAllFiles(t *testing.T) {
	const url = "https://quiet-river-7.tunnel.example.test"
	var asked []shareRequest
	var paths []string
	var machineID string
	configPath, file, _, id, _ := selfSendFixture(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/inbox/share"):
			var body shareRequest
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			asked, paths = append(asked, body), append(paths, r.URL.Path)
			w.WriteHeader(http.StatusAccepted)
			writeAPIData(t, w, json.RawMessage(shareOperation))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/tunnels/prv_01":
			now := time.Now().UTC().Truncate(time.Second)
			end := now.Add(2 * time.Hour)
			w.Header().Set("ETag", `"ptv1:tunnel:cHJ2XzAx:1"`)
			writeAPIData(t, w, api.TunnelLease{ID: "prv_01", AccountID: "user_1", ActorID: "user_1", OwnerMachineID: machineID, OwnerSessionID: "console_01", OwnerSessionKind: "foreground",
				Target: api.TunnelTarget{Scheme: "file", Address: inbox.FileID("notes.txt")}, AccessMode: "private", Endpoint: url, EndpointState: "ready",
				LeaseDeadline: end, UserDeadline: &end, State: "ready", CreatedAt: now, LastRenewedAt: now, Generation: 1, ETag: `"ptv1:tunnel:cHJ2XzAx:1"`})
		default:
			return false
		}
		return true
	})
	machineID = id
	second := filepath.Join(filepath.Dir(file), "data.csv")
	if err := os.WriteFile(second, []byte("a,b"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, stderr, err := runShare(t, configPath, file, second, "--private", "--ttl", "2h", "--json")
	var got shareAnswer
	if err != nil || json.Unmarshal([]byte(out), &got) != nil || !got.OK || len(got.Data.Transfers) != 2 || got.Data.Link == nil {
		t.Fatalf("share: %v %s %s", err, out, stderr)
	}
	if link := got.Data.Link; link.URL != url || link.TunnelID != "prv_01" || link.MachineID != id || link.ExpiresAt.IsZero() {
		t.Fatalf("link = %+v", link)
	}
	// Shared again, the Inbox holds it under another name, and that is the one the link serves.
	out, stderr, err = runShare(t, configPath, file)
	if err != nil {
		t.Fatalf("share: %v %s", err, stderr)
	}
	for _, want := range []string{url + "\nWho can open it: only you\n", "pb tunnel delete prv_01", "Served by this computer (thiscomputer) until ", "Keep it on"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	lasts := func(request shareRequest, want time.Duration) bool {
		return (time.Until(request.ExpiresAt) - want).Abs() < time.Minute
	}
	if len(asked) != 2 || paths[0] != "/v1/machines/"+id+"/inbox/share" ||
		!slices.Equal(asked[0].FileIDs, []string{inbox.FileID("notes.txt"), inbox.FileID("data.csv")}) || asked[0].AccessMode != "private" || !lasts(asked[0], 2*time.Hour) ||
		!slices.Equal(asked[1].FileIDs, []string{inbox.FileID("notes (2).txt")}) || asked[1].AccessMode != "" || !lasts(asked[1], 24*time.Hour) {
		t.Fatalf("asked %v %+v", paths, asked)
	}
}

func TestShareKeepsTheFileWhenTheLinkFails(t *testing.T) {
	const reason = "Files up to 1 MB can be shared as a link."
	configPath, file, inboxPath, _, _ := selfSendFixture(t, func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/inbox/share") {
			return false
		}
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write([]byte(`{"error":{"code":"file_too_large","message":"` + reason + `"}}`))
		return true
	})
	out, stderr, err := runShare(t, configPath, file)
	if err == nil || out != "" || !strings.Contains(stderr, "pb: "+reason) || !strings.Contains(stderr, "in thiscomputer's Inbox") {
		t.Fatalf("err=%v out=%q stderr=%q", err, out, stderr)
	}
	if _, err := os.Stat(filepath.Join(inboxPath, "notes.txt")); err != nil {
		t.Fatal(err)
	}
	out, _, err = runShare(t, configPath, file, "--json")
	var got shareAnswer
	if err == nil || json.Unmarshal([]byte(out), &got) != nil || got.OK || got.Data.Link != nil || len(got.Data.Transfers) != 1 || got.Error == nil || got.Error.Message != reason {
		t.Fatalf("err=%v out=%s", err, out)
	}
}

// A link that was made and then lost from sight is named, so it can be stopped.
func TestShareNamesTheLinkItCannotSee(t *testing.T) {
	configPath, file, _, _, _ := selfSendFixture(t, func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/inbox/share") {
			w.WriteHeader(http.StatusAccepted)
			writeAPIData(t, w, json.RawMessage(shareOperation))
			return true
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"Not found."}}`))
		return r.URL.Path == "/v1/tunnels/prv_01"
	})
	out, stderr, err := runShare(t, configPath, file)
	if err == nil || out != "" || !strings.Contains(stderr, "pb tunnel delete prv_01") {
		t.Fatalf("err=%v out=%q stderr=%q", err, out, stderr)
	}
}

func TestShareFailureKeepsItsOwnWords(t *testing.T) {
	server := &api.APIError{Code: "viewer_policy_conflict", ServerMessage: "Conflict."}
	run := sendRun{ctx: &command.Context{Context: t.Context()}}
	failure := run.shareFailure(usageError{err: server, refusal: true, publicMessage: "The list of people was not saved."})
	if failure.Message != "The list of people was not saved." || failure.StateChanged != true || failure.Code == "invalid_invocation" {
		t.Fatalf("%+v", failure)
	}
}

func TestShareRefusesBeforeSending(t *testing.T) {
	configPath, file, _, _, requests := selfSendFixture(t, func(http.ResponseWriter, *http.Request) bool { return false })
	for _, test := range []struct {
		want string
		args []string
	}{
		{"Name the file or folder", nil},
		{"pb tunnel 3000", []string{"3000"}},
		{"pb tunnel 3000", []string{"http://localhost:3000"}},
		{"pb tunnel 3000", []string{"localhost:3000"}},
		{"at most 100", slices.Repeat([]string{file}, 101)},
		{"at most 24h", []string{file, "--ttl", "48h"}},
		{"--on needs the name", []string{file, "--on", ""}},
		{"", []string{file, "--public", "--allow", "ana@example.test"}},
	} {
		if _, _, err := runShare(t, configPath, test.args...); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("share %q: %v, want %q", test.args, err, test.want)
		}
	}
	for _, path := range requests() {
		if path != "/v1/machines" {
			t.Errorf("a refused share asked %s", path)
		}
	}
	own := api.UserMachine{ID: "machine_2", Alias: "homelab", OwnerAccount: "user_1", Online: true}
	teammates, offline := own, own
	teammates.OwnerAccount, offline.Online = "user_2", false
	for _, test := range []struct {
		machine api.UserMachine
		want    string
	}{{own, ""}, {teammates, "not a machine of yours"}, {offline, "homelab is offline"}, {api.UserMachine{ID: "this"}, ""}} {
		err := shareMachineRefusal(test.machine, "this", "user_1")
		if (err == nil) != (test.want == "") || err != nil && !strings.Contains(err.Error(), test.want) {
			t.Errorf("%+v: %v, want %q", test.machine, err, test.want)
		}
	}
}

func TestTunnelOfAFileOrFolderNamesShare(t *testing.T) {
	folder := t.TempDir()
	page := filepath.Join(folder, "index.html")
	if err := os.WriteFile(page, []byte("page"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(folder)
	for _, arg := range []string{folder, page, "index.html", "." + string(filepath.Separator) + "index.html"} {
		root := newRootCommand()
		root.SetOut(&bytes.Buffer{})
		root.SetErr(&bytes.Buffer{})
		root.SetArgs([]string{"--no-customization", "tunnel", arg})
		if err := root.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "pb share "+arg) {
			t.Errorf("pb tunnel %s: %v", arg, err)
		}
	}
	if err := sharedPathRefusal(newRootCommand(), "3000"); err != nil {
		t.Errorf("a port: %v", err)
	}
}

func TestInboxNamesOfTheReceivingPlatform(t *testing.T) {
	for _, test := range [][3]string{{"windows", `C:\Users\a\Inbox\b.txt`, "b.txt"}, {"linux", `/home/a/Inbox/b\c.txt`, `b\c.txt`}, {"darwin", "/Users/a/Inbox/b.txt", "b.txt"}} {
		if got := inboxNames(test[0], filetransfer.Batch{Transfers: []filetransfer.Manifest{{ReceiptPath: test[1]}}}); got[0] != test[2] {
			t.Errorf("%s: %q", test[0], got)
		}
	}
}
