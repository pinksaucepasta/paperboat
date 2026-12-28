package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
)

// `pb send <file> --to <this computer>` copies the file into this computer's own Inbox, where it is
// listed like a received file, and makes no file transfer. A second send never replaces the first.
func TestSendToThisComputerCopiesIntoItsOwnInbox(t *testing.T) {
	configPath, file, inboxPath, _, requests := selfSendFixture(t, func(http.ResponseWriter, *http.Request) bool { return false })

	run := func(args ...string) string {
		t.Helper()
		command := newRootCommand()
		var out, stderr bytes.Buffer
		command.SetOut(&out)
		command.SetErr(&stderr)
		command.SetArgs(append([]string{"--config", configPath, "--no-customization"}, args...))
		commandCtx, finish := context.WithTimeout(context.Background(), 10*time.Second)
		defer finish()
		if err := command.ExecuteContext(commandCtx); err != nil {
			t.Fatalf("%v failed: %v (%s)", args, err, stderr.String())
		}
		return out.String()
	}
	send := func(account string) error {
		t.Helper()
		command := newRootCommand()
		var out, stderr bytes.Buffer
		command.SetOut(&out)
		command.SetErr(&stderr)
		command.SetArgs([]string{"--config", configPath, "--no-customization", "send", file, "--to", "thiscomputer", "--json", "--as-account", account})
		commandCtx, finish := context.WithTimeout(context.Background(), 10*time.Second)
		defer finish()
		if err := command.ExecuteContext(commandCtx); err != nil {
			return err
		}
		var receipt cliJSONEnvelope
		if err := json.Unmarshal(out.Bytes(), &receipt); err != nil || !receipt.OK {
			t.Fatalf("receipt %s: %v", out.String(), err)
		}
		return nil
	}
	var receipt struct {
		Data struct {
			Transfers []struct {
				TransferID       string `json:"transfer_id"`
				InitiatingUserID string `json:"initiating_user_id"`
				State            string `json:"state"`
			} `json:"transfers"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(run("send", file, "--to", "thiscomputer", "--json")), &receipt); err != nil || len(receipt.Data.Transfers) != 1 {
		t.Fatalf("receipt: %v %+v", err, receipt)
	}
	first := receipt.Data.Transfers[0]
	if first.TransferID == "" || first.InitiatingUserID != "user_1" || first.State != "delivered" {
		t.Fatalf("receipt lacks its identity: %+v", first)
	}
	// The console's sends name the asker: only their own sign-in sends for them.
	if err := send("user_2"); !errors.Is(err, config.ErrNoCredentials) {
		t.Fatalf("a send for another account: %v", err)
	}
	if err := send("user_1"); err != nil {
		t.Fatalf("send to this computer failed: %v", err)
	}
	// The receipt's transfer id is valid for the transfer history afterwards.
	var history struct {
		Data struct {
			Items []struct {
				TransferID string `json:"transfer_id"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(run("send", "list", "--on", "thiscomputer", "--json")), &history); err != nil || len(history.Data.Items) != 2 {
		t.Fatalf("history: %v %+v", err, history)
	}
	if status := run("send", "status", first.TransferID, "--on", "thiscomputer"); !strings.Contains(status, first.TransferID) || !strings.Contains(status, "delivered") {
		t.Fatalf("status: %q", status)
	}
	for _, name := range []string{"notes.txt", "notes (2).txt"} {
		content, err := os.ReadFile(filepath.Join(inboxPath, name))
		if err != nil || string(content) != "notes for later" {
			t.Fatalf("%s in the Inbox: %q %v", name, content, err)
		}
	}
	// A folder lands with its files, and a second one beside it.
	folder := filepath.Join(filepath.Dir(file), "photos")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "a.txt"), []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"photos", "photos (2)"} {
		run("send", folder, "--to", "thiscomputer")
		if content, err := os.ReadFile(filepath.Join(inboxPath, name, "a.txt")); err != nil || string(content) != "one" {
			t.Fatalf("%s in the Inbox: %q %v", name, content, err)
		}
	}
	for _, path := range requests() {
		if path != "/v1/machines" && path != "/v1/team-inbox/requests" {
			t.Fatalf("requests=%v", requests())
		}
	}
}

// selfSendFixture is a computer signed in as user_1 with its own Inbox and a file to send. answer takes the requests
// a plain send to itself does not make.
func selfSendFixture(t *testing.T, answer func(http.ResponseWriter, *http.Request) bool) (configPath, file, inboxPath, machineID string, requests func() []string) {
	t.Helper()
	_, configPath = localDaemonReadinessTestConfig(t, true)
	t.Setenv("PAPERBOAT_TERMINAL_SESSION_ID", "")
	directory := filepath.Dir(configPath)
	file = filepath.Join(directory, "notes.txt")
	if err := os.WriteFile(file, []byte("notes for later"), 0600); err != nil {
		t.Fatal(err)
	}
	state, err := identity.Open(identity.Config{StateRoot: helperconfig.RuntimeRoot()})
	if err != nil {
		t.Fatal(err)
	}
	registration, err := state.Registration()
	if err != nil {
		t.Fatal(err)
	}
	inboxPath = filepath.Join(directory, "Inbox")
	if err := inbox.EnsurePath(inboxPath); err != nil { // secured as the product does; Windows validates its ACL
		t.Fatal(err)
	}
	var mu sync.Mutex
	var asked []string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/v1/machines":
			machine := api.UserMachine{ID: registration.MachineID, Alias: "thiscomputer", OwnerAccount: "user_1", State: "ready", Online: true, Capabilities: api.MachineCapabilities{FileReceive: api.MachineCapability{Configured: true, Observed: true}}}
			writeAPIData(t, w, map[string]any{"items": []api.UserMachine{machine}, "pagination": api.Pagination{Limit: 200, Total: 1}})
		case "/v1/client-configuration": // pb share asks how much one link takes
			writeAPIData(t, w, clientapi.ClientConfiguration{Version: "1", MachinesURL: "https://console.example.test/machines", SharedFileMaxBytes: 1 << 20})
		case "/v1/team-inbox/requests":
			writeAPIData(t, w, api.TeamInboxRequest{RequestID: "request_self", Status: "not_required"})
		default:
			if answer(w, r) {
				return
			}
			t.Errorf("a send to this computer reached %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(backend.Close)
	writeTestProfileOf(t, directory, configPath, backend.URL, config.Account{ID: "user_1"})
	registration.ServerURL, registration.InboxPath = backend.URL, inboxPath
	registration.UpdatedAt = time.Now().UTC()
	if err = state.SaveRegistration(registration); err != nil {
		t.Fatal(err)
	}
	server, _ := localDaemonReadinessServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	t.Cleanup(func() { stopLocalDaemonReadinessServer(t, cancel, done) })
	paths, err := hostDependenciesOf(t.Context()).daemonPaths()
	if err != nil {
		t.Fatal(err)
	}
	waitForCommandSocket(t, paths.SocketPath)
	return configPath, file, inboxPath, registration.MachineID, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(asked)
	}
}
