package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox/inboxtest"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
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
	configPath, file, inboxPath, id, _ := selfSendFixture(t, func(w http.ResponseWriter, r *http.Request) bool {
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
				Target: api.TunnelTarget{Scheme: "file", Address: inboxtest.FileID("notes.txt")}, AccessMode: "private", Endpoint: url, EndpointState: "ready",
				LeaseDeadline: end, UserDeadline: &end, State: "ready", CreatedAt: now, LastRenewedAt: now, Generation: 1, ETag: `"ptv1:tunnel:cHJ2XzAx:1"`})
		default:
			return false
		}
		return true
	})
	inboxtest.Key(t, inboxPath)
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
		!slices.Equal(asked[0].FileIDs, []string{inboxtest.FileID("notes.txt"), inboxtest.FileID("data.csv")}) || asked[0].AccessMode != "private" || !lasts(asked[0], 2*time.Hour) ||
		!slices.Equal(asked[1].FileIDs, []string{inboxtest.FileID("notes (2).txt")}) || asked[1].AccessMode != "" || !lasts(asked[1], 24*time.Hour) {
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

func TestShareRefusesTooMuchBeforeCopying(t *testing.T) {
	configPath, file, inboxPath, _, requests := selfSendFixture(t, func(http.ResponseWriter, *http.Request) bool { return false })
	if err := os.Truncate(file, 1<<20+1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runShare(t, configPath, file); err == nil || err.Error() != "Up to 1 MB can be shared as one link. Send more with pb send." {
		t.Fatalf("err=%v", err)
	}
	if entries, err := os.ReadDir(inboxPath); err != nil || len(entries) != 0 || slices.Contains(requests(), "/v1/team-inbox/requests") {
		t.Fatalf("inbox=%v err=%v requests=%v", entries, err, requests())
	}
	// A folder is measured by its files, not by the larger tar stream that carries it.
	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "full.bin"), make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sharedSizeRefusal([]string{folder}, 1<<20); err != nil {
		t.Fatalf("a folder that fits: %v", err)
	}
	// Automatic transfers take less than the link would, and nobody is told of a flag pb share does not have.
	over := shareable(func(string) (*filetransfer.PreparedBatch, error) {
		return nil, &filetransfer.LimitError{Scope: filetransfer.LimitBatchBytes, Value: 5e9, Limit: 2e9}
	}, 2<<30)
	if _, err := over("linux"); err == nil || !strings.Contains(err.Error(), "Up to 1907 MB") {
		t.Fatalf("over the Automatic limit: %v", err)
	}
}

// otherMachine is the receiving end of one file: an Inbox that already holds the name.
type otherMachine struct {
	*httptest.Server
	got bytes.Buffer
}

func (*otherMachine) PrepareFileTransfer(context.Context, localapi.Peer, localapi.FileTransferRequest) (localapi.FileTransferResult, error) {
	return localapi.FileTransferResult{Handle: "transferhandle"}, nil
}
func (m *otherMachine) OpenFileTransferStream(ctx context.Context, _ localapi.Peer, _ string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", m.Listener.Addr().String())
}
func (*otherMachine) ReleaseFileTransfer(localapi.Peer, string) error { return nil }

func newOtherMachine(t *testing.T, receiptPath string) *otherMachine {
	t.Helper()
	m := &otherMachine{}
	var mu sync.Mutex
	var manifest filetransfer.Manifest
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == filetransfer.NativeEndpointPath:
			var create struct {
				filetransfer.Manifest
				Files []struct {
					filetransfer.Manifest
					Directory bool `json:"directory"`
				} `json:"files"`
			}
			if err := json.NewDecoder(r.Body).Decode(&create); err != nil || len(create.Files) != 1 || !create.Files[0].Directory {
				t.Errorf("create: %v %+v", err, create)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			manifest = create.Manifest
			manifest.TransferID, manifest.State = "ft_1", "created"
			manifest.Basename, manifest.Size, manifest.SHA256 = create.Files[0].Basename, create.Files[0].Size, create.Files[0].SHA256
			_ = json.NewEncoder(w).Encode(filetransfer.Batch{BatchID: manifest.BatchID, Transfers: []filetransfer.Manifest{manifest}})
		case r.Method == http.MethodPatch:
			if _, err := m.got.ReadFrom(r.Body); err != nil {
				t.Error(err)
			}
			w.Header().Set("Upload-Offset", strconv.Itoa(m.got.Len()))
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/complete"):
			manifest.CommittedOffset, manifest.State, manifest.ReceiptPath = manifest.Size, "published", receiptPath
			_ = json.NewEncoder(w).Encode(map[string]any{"transfer": manifest, "result": map[string]string{"code": "published", "path": receiptPath, "file_id": "00112233aabbccdd"}})
		default:
			t.Errorf("the other machine was asked %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(m.Close)
	return m
}

// pb share ./photos --on destination from start to finish: the folder goes to that machine, which serves the link.
func TestShareAFolderFromAnotherMachine(t *testing.T) {
	const url = "https://quiet-river-7.tunnel.example.test"
	folder := filepath.Join(t.TempDir(), "photos")
	if err := os.MkdirAll(filepath.Join(folder, "beach"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "beach", "one.txt"), []byte("the sea"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := newOtherMachine(t, "/home/ana/Inbox/photos (2)")
	end := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	var asked shareRequest
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/client-configuration":
			writeAPIData(t, w, clientapi.ClientConfiguration{Version: "1", MachinesURL: "https://console.example.test/machines", SharedFileMaxBytes: 1 << 20})
		case "POST /v1/sends/prepare":
			var send api.TeamInboxRequest // SendPrepareRequest has no json tags; the body uses these names
			if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
				t.Error(err)
			}
			writeAPIData(t, w, api.SendPrepareResponse{Request: api.TeamInboxRequest{RequestID: send.RequestID, Status: "not_required"}, FileTransferMode: "automatic", Descriptor: &api.FileTransfer{
				Endpoint: other.URL + filetransfer.NativeEndpointPath, SourceMachineID: send.SourceMachineID, DestinationMachineID: "machine_destination", InitiatingUserID: "account_me",
				Auth:   api.AuthMaterial{Method: "bearer", Token: "transfer-token", AccessSessionID: "session_own", ExpiresAt: time.Now().Add(time.Hour).UTC()},
				Policy: api.FileTransferPolicy{Revision: "1", MaxBatchFiles: 100, AutomaticMaxBatchBytes: api.AutomaticTransferLimit, MaxConcurrentTransfers: 2, RetentionSeconds: 3600, DeliveryTimeoutSeconds: 60, MaxPendingSpoolBytes: api.AutomaticTransferLimit}}})
		case "POST /v1/file-transfer-sessions/release":
			w.WriteHeader(http.StatusNoContent)
		case "POST /v1/machines/machine_destination/inbox/share":
			if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusAccepted)
			writeAPIData(t, w, json.RawMessage(shareOperation))
		case "GET /v1/tunnels/prv_01":
			now := time.Now().UTC().Truncate(time.Second)
			w.Header().Set("ETag", `"ptv1:tunnel:cHJ2XzAx:1"`)
			writeAPIData(t, w, api.TunnelLease{ID: "prv_01", AccountID: "account_me", ActorID: "account_me", OwnerMachineID: "machine_destination", OwnerSessionID: "console_01", OwnerSessionKind: "foreground",
				Target: api.TunnelTarget{Scheme: "file", Address: "00112233aabbccdd"}, AccessMode: "private", Endpoint: url, EndpointState: "ready",
				LeaseDeadline: end, UserDeadline: &end, State: "ready", CreatedAt: now, LastRenewedAt: now, Generation: 1, ETag: `"ptv1:tunnel:cHJ2XzAx:1"`})
		default:
			t.Errorf("the server was asked %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(backend.Close)
	configPath, hostCtx, stop := serveKnownMachines(t, []localapi.MachineStatus{countedMachine("account_me")}, backend.URL, other)
	defer stop()
	root := newRootCommand()
	var out, stderr bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&stderr)
	root.SetArgs([]string{"--config", configPath, "--no-customization", "share", folder, "--on", "destination"})
	ctx, finish := context.WithTimeout(hostCtx, 15*time.Second)
	defer finish()
	if err := root.ExecuteContext(ctx); err != nil {
		t.Fatalf("share: %v %s", err, stderr.String())
	}
	want := url + "\nWho can open it: only you\nServed by destination until " + end.Local().Format(time.RFC1123) + ", also while this computer is off.\nStop it: pb tunnel delete prv_01\n"
	if out.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), want)
	}
	for _, line := range []string{"Sending to destination (machine_destination)\n", "Folder photos: 1 files, 1 folders, ", "Making the link..."} {
		if !strings.Contains(stderr.String(), line) {
			t.Errorf("progress lacks %q:\n%s", line, stderr.String())
		}
	}
	if !slices.Equal(asked.FileIDs, []string{"00112233aabbccdd"}) || !bytes.Contains(other.got.Bytes(), []byte("the sea")) {
		t.Errorf("asked %+v, the other machine got %d bytes", asked, other.got.Len())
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
	teams := api.UserMachine{ID: "machine_3", Alias: "build", OwnerTeamID: "team-1", OwnerAccount: "user_2", CanManage: true, Online: true, Permissions: []string{"files", "tunnel_manage"}}
	enrolled, noFiles, noTunnels := teams, teams, teams
	enrolled.OwnerAccount, enrolled.CanManage = "user_1", false
	noFiles.Permissions, noTunnels.Permissions = []string{"tunnel_manage"}, []string{"files"}
	teammates, offline := own, own
	teammates.OwnerAccount, offline.Online = "user_2", false
	for _, test := range []struct {
		machine api.UserMachine
		want    string
	}{{own, ""}, {teammates, "not a machine of yours"}, {offline, "homelab is offline"},
		{teams, ""}, {enrolled, "you may not share links from it"}, {noFiles, "you may not"}, {noTunnels, "you may not"}, {api.UserMachine{ID: "this"}, ""}} {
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
