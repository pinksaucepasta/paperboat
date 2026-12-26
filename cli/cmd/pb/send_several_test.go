package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/spf13/cobra"
)

func severalMachine(id, alias string, tags ...string) api.UserMachine {
	return api.UserMachine{ID: id, Alias: alias, OwnerAccount: "user_1", State: "ready", SeatState: "occupied", Online: true, Platform: "linux", Tags: tags, Permissions: []string{"files"},
		Capabilities: api.MachineCapabilities{FileReceive: api.MachineCapability{Configured: true, Observed: true}}}
}

func TestSendTargets(t *testing.T) {
	_, _ = localDaemonReadinessTestConfig(t, true)
	noFiles := severalMachine("m_nofiles", "viewer", "tag:ci")
	noFiles.Permissions = []string{"terminal"}
	phone := severalMachine("m_phone", "pixel", "tag:web")
	phone.Phone, phone.SeatState = &api.Phone{}, "none"
	machines := []api.UserMachine{
		severalMachine("m_me", "me", "tag:ci", "tag:mine"), severalMachine("m_1", "ci-1", "tag:ci"), severalMachine("m_2", "both", "tag:ci", "tag:web", "tag:old"),
		severalMachine("m_3", "web-1", "tag:web"), severalMachine("m_all", "all"), noFiles, phone,
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/machines" {
			http.NotFound(w, r)
			return
		}
		writeAPIData(t, w, map[string]any{"items": machines, "pagination": api.Pagination{Limit: 200, Total: len(machines)}})
	}))
	defer backend.Close()
	client := api.New(backend.URL, config.Credential{AccessToken: "token"}, nil)
	for _, test := range []struct {
		name, refs, want, leftOut, fails string
	}{
		{name: "one tag, without this computer", refs: "tag:ci", want: "m_1 m_2", leftOut: "viewer"},
		{name: "overlapping tags name a machine once", refs: "tag:ci tag:web", want: "m_1 m_2 m_3 m_phone", leftOut: "viewer"},
		{name: "a tag reaches the app that has it", refs: "tag:web", want: "m_2 m_3 m_phone"},
		{name: "a plus asks for both tags", refs: "tag:ci+web", want: "m_2"},
		{name: "all leaves out app machines, this computer and machines that take no files", refs: "all", want: "m_1 m_2 m_3 m_all"},
		{name: "twice the same machine", refs: "ci-1 m_1 tag:ci", want: "m_1 m_2", leftOut: "viewer"},
		{name: "a machine named all, by its ID", refs: "m_all ci-1", want: "m_all m_1"},
		{name: "this computer by name", refs: "me ci-1", want: "m_me m_1"},
		{name: "a tag nobody has", refs: "ci-1 tag:none", fails: "No machine in this workspace has tag:none."},
		{name: "tags no machine has together", refs: "tag:old+mine", fails: "No machine in this workspace has tag:old and tag:mine."},
		{name: "a tag only this computer has", refs: "tag:mine", fails: "No other machine with tag:mine takes files from you."},
		{name: "not a tag", refs: "tag:", fails: "invalid tag"},
	} {
		t.Run(test.name, func(t *testing.T) {
			refs := strings.Fields(test.refs)
			if !severalMachines(refs) {
				t.Fatalf("%v is taken for one machine", refs)
			}
			targets, leftOut, err := sendTargets(t.Context(), client, refs, "m_me")
			if test.fails != "" {
				if err == nil || !strings.Contains(err.Error(), test.fails) {
					t.Fatalf("err = %v, want %q", err, test.fails)
				}
				return
			}
			var ids []string
			for _, target := range targets {
				ids = append(ids, target.ID)
			}
			if err != nil || strings.Join(ids, " ") != test.want || strings.Join(leftOut, " ") != test.leftOut {
				t.Fatalf("targets %v, left out %v, %v; want %s and %s", ids, leftOut, err, test.want, test.leftOut)
			}
		})
	}
	if severalMachines([]string{"m_all"}) || severalMachines(nil) {
		t.Fatal("one machine is treated as several")
	}
}

// severalSender runs pb send on a computer (machine_me) whose sends the server answers per destination: "asks" has to
// approve first, "refuses" is not allowed.
func severalSender(t *testing.T, machines []api.UserMachine) (run func(input string, args ...string) (stdout, stderr string, err error), prepared func() []string) {
	t.Helper()
	_, configPath := localDaemonReadinessTestConfig(t, true)
	t.Setenv("PAPERBOAT_TERMINAL_SESSION_ID", "")
	directory := filepath.Dir(configPath)
	state, err := identity.Open(identity.Config{StateRoot: helperconfig.RuntimeRoot()})
	if err != nil {
		t.Fatal(err)
	}
	registration, err := state.Registration()
	if err != nil {
		t.Fatal(err)
	}
	inboxPath := filepath.Join(directory, "Inbox")
	if err := inbox.EnsurePath(inboxPath); err != nil {
		t.Fatal(err)
	}
	machines = append([]api.UserMachine{severalMachine(registration.MachineID, "me")}, machines...)
	var mu sync.Mutex
	var asked []string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/machines":
			items := machines
			if r.URL.Query().Get("workspace") == "team-a" {
				items = []api.UserMachine{severalMachine("team_nas", "team-nas")}
			}
			writeAPIData(t, w, map[string]any{"items": items, "pagination": api.Pagination{Limit: 200, Total: len(items)}})
		case "GET /v1/workspaces":
			writeTestWorkspaces(t, w, "personal", "team-a")
		case "POST /v1/team-inbox/requests":
			writeAPIData(t, w, api.TeamInboxRequest{RequestID: "request_self", Status: "not_required"})
		case "POST /v1/sends/prepare":
			var in struct { // the wire form of the prepare call
				DestinationMachineID string `json:"destination_machine_id"`
				HolderMachineID      string `json:"holder_machine_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Error(err)
			}
			mu.Lock()
			asked = append(asked, strings.TrimSpace(fmt.Sprintf("%s:%s %s", r.URL.Query().Get("workspace"), in.DestinationMachineID, in.HolderMachineID)))
			mu.Unlock()
			if strings.HasPrefix(in.DestinationMachineID, "asks") {
				writeAPIData(t, w, api.SendPrepareResponse{Request: api.TeamInboxRequest{RequestID: "request_asked", Status: "pending"}, FileTransferMode: "automatic"})
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"forbidden","message":"no"}}`))
		default:
			http.NotFound(w, r)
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
	file := filepath.Join(directory, "notes.txt")
	if err := os.WriteFile(file, []byte("notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	return func(input string, args ...string) (string, string, error) {
			command := newRootCommand()
			var out, stderr bytes.Buffer
			command.SetIn(strings.NewReader(input))
			command.SetOut(&out)
			command.SetErr(&stderr)
			command.SetArgs(append([]string{"--config", configPath, "--no-customization", "send", file}, args...))
			commandCtx, finish := context.WithTimeout(context.Background(), 20*time.Second)
			defer finish()
			err := command.ExecuteContext(commandCtx)
			return out.String(), stderr.String(), err
		}, func() []string {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(asked)
		}
}

// One machine that refuses stops neither of the others: each gets its line, --json lists all three, and pb fails.
func TestSendToSeveralGoesOnAfterOneFails(t *testing.T) {
	run, _ := severalSender(t, []api.UserMachine{severalMachine("refuses_1", "locked"), severalMachine("asks_1", "studio")})
	stdout, stderr, err := run("", "--to", "locked", "--to", "me", "--to", "studio", "--no-wait")
	var exit exitCodeError
	if !errors.As(err, &exit) || exit.code != 1 {
		t.Fatalf("err = %v, want exit code 1\n%s%s", err, stdout, stderr)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	slices.Sort(lines)
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "locked: not sent. ") || lines[1] != "me: sent" || !strings.HasPrefix(lines[2], "studio: waiting. Asked studio to approve") {
		t.Fatalf("lines: %q", lines)
	}
	if !strings.Contains(stderr, "1 of 3 machines did not get the files.") {
		t.Fatalf("stderr: %s", stderr)
	}

	stdout, _, err = run("", "--to", "locked", "--to", "me", "--to", "studio", "--no-wait", "--json")
	var answer struct {
		OK   bool `json:"ok"`
		Data struct {
			Machines []struct {
				MachineID string `json:"machine_id"`
				Machine   string `json:"machine"`
				Status    string `json:"status"`
				Data      struct {
					RequestID string            `json:"request_id"`
					Transfers []json.RawMessage `json:"transfers"`
				} `json:"data"`
				Error *cliJSONError `json:"error"`
			} `json:"machines"`
		} `json:"data"`
		Error *cliJSONError `json:"error"`
	}
	if decodeErr := json.Unmarshal([]byte(stdout), &answer); decodeErr != nil || !errors.As(err, &exit) || answer.OK || answer.Error == nil || len(answer.Data.Machines) != 3 {
		t.Fatalf("answer %s: %v, %v", stdout, decodeErr, err)
	}
	refused, own, asked := answer.Data.Machines[0], answer.Data.Machines[1], answer.Data.Machines[2]
	if refused.MachineID != "refuses_1" || refused.Status != "failed" || refused.Error == nil || refused.Error.Message == "" ||
		own.Machine != "me" || own.Status != "sent" || len(own.Data.Transfers) != 1 || asked.Status != "waiting" || asked.Data.RequestID != "request_asked" {
		t.Fatalf("machines: %+v", answer.Data.Machines)
	}

	// One machine named once answers as it always did.
	stdout, _, err = run("", "--to", "me", "--json")
	var one struct {
		OK   bool `json:"ok"`
		Data struct {
			Transfers []json.RawMessage `json:"transfers"`
			Machines  []json.RawMessage `json:"machines"`
		} `json:"data"`
	}
	if decodeErr := json.Unmarshal([]byte(stdout), &one); err != nil || decodeErr != nil || !one.OK || len(one.Data.Transfers) != 1 || one.Data.Machines != nil {
		t.Fatalf("one machine: %s, %v, %v", stdout, decodeErr, err)
	}
}

// --hold-on may name a machine of another workspace; the send itself stays in its own.
func TestHoldOnKeepsTheSendInItsWorkspace(t *testing.T) {
	run, prepared := severalSender(t, []api.UserMachine{severalMachine("asks_1", "studio"), severalMachine("asks_2", "office")})
	for _, to := range [][]string{{"--to", "studio"}, {"--to", "studio", "--to", "office"}} {
		before := len(prepared())
		stdout, stderr, err := run("", append(to, "--hold-on", "team-nas", "--no-wait")...)
		asked := prepared()[before:]
		if err != nil || len(asked) != len(to)/2 {
			t.Fatalf("%v: %v, asked %q\n%s%s", to, err, asked, stdout, stderr)
		}
		for _, one := range asked {
			if !strings.HasSuffix(one, " team_nas") || !strings.HasPrefix(one, "personal:") && !strings.HasPrefix(one, ":") {
				t.Errorf("%v: asked %q, want the holder team_nas and the personal workspace", to, one)
			}
		}
	}
}

// More than ten machines are asked about in a terminal; a script and --yes just send.
func TestSendToManyMachinesAsksInATerminal(t *testing.T) {
	var machines []api.UserMachine
	for i := range 11 {
		machines = append(machines, severalMachine(fmt.Sprintf("asks_%d", i), fmt.Sprintf("box-%d", i)))
	}
	run, prepared := severalSender(t, machines)
	terminal := true
	was := confirmInputIsTerminal
	confirmInputIsTerminal = func(*cobra.Command) bool { return terminal }
	t.Cleanup(func() { confirmInputIsTerminal = was })
	if _, stderr, err := run("n\n", "--to", "all", "--no-wait"); !errors.Is(err, prompt.ErrCanceled) || !strings.Contains(stderr, "11 machines") || len(prepared()) != 0 {
		t.Fatalf("answered no: %v, asked %v\n%s", err, prepared(), stderr)
	}
	if stdout, stderr, err := run("", "--to", "all", "--no-wait", "--yes"); err != nil || len(prepared()) != 11 || strings.Count(stdout, ": waiting. ") != 11 {
		t.Fatalf("--yes: %v\n%s%s", err, stdout, stderr)
	}
	terminal = false
	if stdout, stderr, err := run("", "--to", "all", "--no-wait"); err != nil || len(prepared()) != 22 {
		t.Fatalf("a script: %v\n%s%s", err, stdout, stderr)
	}
}

// The progress of a send to several counts what went out: nothing for a machine that failed or was only asked.
func TestProgressOfSeveralMachines(t *testing.T) {
	var out bytes.Buffer
	all := newSendTransferOutput(&out, false, 400)
	part := func(id string) *sendTransferOutput {
		return newSendTransferOutput(&machineNotes{all: all, machine: sendTarget{UserMachine: api.UserMachine{ID: id, Alias: id}}}, false, 100)
	}
	part("sent").committed("file", 60)
	part("stored").committed("sealed", 120)
	part("failed").committed("file", 30)
	part("sent").waiting("busy")
	for id, status := range map[string]string{"sent": sendSent, "stored": sendWaiting, "failed": sendFailed, "asked": sendWaiting} {
		all.settle(id, 100, status)
	}
	if all.total != 200 || all.sentLocked() != 200 || out.String() != "sent: busy\n" {
		t.Fatalf("%d of %d, %q", all.sentLocked(), all.total, out.String())
	}
}
