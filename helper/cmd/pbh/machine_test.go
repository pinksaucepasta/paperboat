package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// Adding a machine goes on after the server restarted, and stops at the server's own no.
func TestAServerThatRestartsIsWaitedFor(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	_, unanswered := http.Get(gone.URL)
	for _, c := range []struct {
		err  error
		away bool
	}{
		{unanswered, true},
		{containers.ResponseError{Status: http.StatusServiceUnavailable}, true},
		{containers.ResponseError{Status: http.StatusForbidden}, false},
		{containers.JoinRefused{Code: "join_expired", Message: "expired"}, false},
		{nil, false},
	} {
		if containers.ServerAway(c.err) != c.away {
			t.Errorf("%v: away is not %v", c.err, c.away)
		}
	}
}

// The admin panel gets the settings without a secret in them.
func TestTheShownSettingsHaveNoSecret(t *testing.T) {
	file, err := settings.Parse(strings.Join([]string{"PAPERBOAT_PARTS=server,node", "PAPERBOAT_DATABASE_DSN=postgres://u:hidden-1@db/x", "PAPERBOAT_WORKOS_API_KEY_FILE=/hidden-2",
		"PAPERBOAT_DNS_PROVIDER=acme", "PAPERBOAT_DNS_API_TOKEN=hidden-3", "PAPERBOAT_BACKUP_TO_TYPE=sftp", "PAPERBOAT_BACKUP_TO_PASSWORD=hidden-4", "PAPERBOAT_REGISTRY_TOKEN=hidden-5",
		"PAPERBOAT_HTTPS_PROXY=http://u:hidden-6@proxy.example.test", "PAPERBOAT_HTTP_PROXY=http://proxy.example.test", "PAPERBOAT_TYPO=hidden-7",
		"PAPERBOAT_ERROR_TRACKER_DATABASE_DSN=postgres://u:hidden-8@db/y", "PAPERBOAT_SENTRY_DSN=https://hidden-9@tracker.example.test/7"}, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, s := range shownSettings(file, testServerNames) {
		if strings.Contains(s.Value, "hidden") || s.Secret && s.Value != "" {
			t.Errorf("%s shows %q", s.Name, s.Value)
		}
		values[s.Name] = s.Value
	}
	if len(values) != 12 || values["PAPERBOAT_SENTRY_DSN"] != "tracker.example.test" || values["PAPERBOAT_DNS_PROVIDER"] != "acme" || values["PAPERBOAT_HTTP_PROXY"] == "" || values["PAPERBOAT_PARTS"] != "server,node" {
		t.Errorf("shown %v", values)
	}
}

func TestAMachineWithoutTheServer(t *testing.T) {
	dir := stateDir(t)
	for text, want := range map[string]string{
		"PAPERBOAT_PARTS=node\n":    "PAPERBOAT_SERVER_URL is missing",
		"PAPERBOAT_PARTS=admin\n":   "PAPERBOAT_SERVER_URL is missing",
		"PAPERBOAT_PARTS=tracker\n": "PAPERBOAT_SERVER_URL is missing",
		"PAPERBOAT_PARTS=node\nPAPERBOAT_SERVER_URL=https://api.example.test\nPAPERBOAT_DATABASE_DSN=x\n": "line 3: PAPERBOAT_DATABASE_DSN belongs",
		"PAPERBOAT_PARTS=node\nPAPERBOAT_SERVER_URL=https://api.example.test\n":                           "",
	} {
		useSettings(t, text)
		if err := applyIn(dir); want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: %v", text, err)
		}
	}
}

// A machine stays with its server, and a part does not silently stay behind when the file drops it.
func TestAJoinedMachineIsHeldToWhatItRuns(t *testing.T) {
	dir := t.TempDir()
	if m, err := joinedMachine(dir, "https://api.example.test", nil); m != nil || err != nil {
		t.Fatal(m, err)
	}
	server := newMainServer(t, `["node"]`)
	if _, err := containers.JoinInstallation(t.Context(), dir, containers.Machine{ServerURL: server.url, ControlCA: server.ca}, "pbm_1", "a", "203.0.113.7", "1", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := joinedMachine(dir, strings.ToUpper(server.url)+"/", []installation.Part{installation.Node}); err != nil {
		t.Fatal(err)
	}
	// The node may be taken away (pbh apply removes it then); every other part may not.
	if _, err := joinedMachine(dir, server.url, []installation.Part{installation.Watcher}); err != nil {
		t.Errorf("the node taken away was refused: %v", err)
	}
	server2 := newMainServer(t, `["server","node"]`)
	dir2 := t.TempDir()
	if _, err := containers.JoinInstallation(t.Context(), dir2, containers.Machine{ServerURL: server2.url, ControlCA: server2.ca}, "pbm_1", "a", "203.0.113.7", "1", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := joinedMachine(dir2, server2.url, []installation.Part{installation.Node}); err == nil {
		t.Error("the server taken away was accepted")
	}
	server3, dir3 := newMainServer(t, `["server","storage","tracker"]`), t.TempDir()
	if _, err := containers.JoinInstallation(t.Context(), dir3, containers.Machine{ServerURL: server3.url, ControlCA: server3.ca}, "pbm_1", "a", "203.0.113.7", "1", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := joinedMachine(dir3, server3.url, []installation.Part{installation.Server}); err != nil {
		t.Errorf("the file storage and the error tracker cannot be taken away: %v", err)
	}
	if _, err := joinedMachine(dir, "https://other.example.test", []installation.Part{installation.Node}); err == nil {
		t.Error("another server was accepted")
	}
	if args := installArgs(dir); args[0] != "apply" {
		t.Errorf("an update of a joined machine runs pbh %v, which refuses it", args)
	}
	before := settingsPath
	settingsPath = filepath.Join(t.TempDir(), "paperboat.env")
	t.Cleanup(func() { settingsPath = before })
	if args := installArgs(t.TempDir()); args[0] != "install" {
		t.Errorf("an update of a node runs pbh %v", args)
	}
	if err := os.WriteFile(settingsPath, []byte("PAPERBOAT_PARTS=database\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if args := installArgs(t.TempDir()); args[0] != "apply" {
		t.Errorf("an update of a database alone runs pbh %v, which refuses it", args)
	}

	dir, page := t.TempDir(), newMainServer(t, `["console","watcher"]`)
	if _, err := containers.JoinInstallation(t.Context(), dir, containers.Machine{ServerURL: page.url, ControlCA: page.ca}, "pbm_1", "a", "203.0.113.7", "1", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if m, err := joinedMachine(dir, page.url, []installation.Part{installation.Watcher}); err != nil || len(m.Taking) != 1 || m.Taking[0] != installation.Console {
		t.Errorf("a page cannot be taken away: %+v %v", m, err)
	}
}

// A line whose parts cannot run here changes nothing.
func TestALineWithAPartThatCannotRunChangesNothing(t *testing.T) {
	server := newMainServer(t, `["server"]`)
	path := filepath.Join(t.TempDir(), "etc", "paperboat.env")
	before := settingsPath
	settingsPath = path
	t.Cleanup(func() { settingsPath = before })
	fs := newJoinTestFlags(server.ca)
	err := installMachine(t.Context(), fs, t.TempDir(), server.url, "pbm_1", containers.Images{}, false, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "the server only runs on the server's machine") {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("a settings file was written")
	}
}

type mainServer struct{ url, ca string }

// newMainServer answers every join with parts.
func newMainServer(t *testing.T, parts string) mainServer {
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"parts":`+parts+`}}`)
	}))
	t.Cleanup(s.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return mainServer{s.URL, ca}
}

func newJoinTestFlags(ca string) valuesFlags {
	return valuesFlags{"control-ca": ca}
}

// Taking node out of PAPERBOAT_PARTS removes it only when the machine
// record lists it; --unattended never removes it, --check only announces
// it, and a node installation the record does not know is left alone.
func TestNodeRemovalDecision(t *testing.T) {
	known := &containers.Machine{Parts: []installation.Part{installation.Server, installation.Node}}
	without := []installation.Part{installation.Server}
	with := []installation.Part{installation.Server, installation.Node}
	for name, test := range map[string]struct {
		known           *containers.Machine
		here            []installation.Part
		unattended      bool
		check           bool
		nodeHere        bool
		wantRemove      bool
		wantStays       bool
		wantLineInitial string
	}{
		"removed and announced":      {known: known, here: without, nodeHere: true, wantRemove: true, wantLineInitial: "Removing the node"},
		"check only announces":       {known: known, here: without, check: true, nodeHere: true, wantRemove: true, wantLineInitial: "Removing the node"},
		"unattended leaves it":       {known: known, here: without, unattended: true, nodeHere: true, wantStays: true, wantLineInitial: "The settings file no longer names the node"},
		"unattended check announces": {known: known, here: without, unattended: true, check: true, nodeHere: true, wantRemove: true, wantLineInitial: "Removing the node"},
		"still named":                {known: known, here: with, nodeHere: true},
		"not joined, unknown node":   {here: without, nodeHere: true, wantLineInitial: "pbh apply: found a node installation"},
		"record without node":        {known: &containers.Machine{Parts: without}, here: without, nodeHere: true, wantLineInitial: "pbh apply: found a node installation"},
		"no node here":               {known: &containers.Machine{Parts: without}, here: without},
	} {
		remove, stays, line := nodeRemoval(test.known, test.here, test.unattended, test.check, test.nodeHere, "/state")
		if remove != test.wantRemove || stays != test.wantStays || !strings.HasPrefix(line, test.wantLineInitial) {
			t.Errorf("%s: got remove=%v stays=%v line=%q", name, remove, stays, line)
		}
	}
}

// removeNode deletes only the node's own files; the server's files, the
// machine record (minus the node), the installation number and the flood
// state stay, and a second run does nothing.
func TestRemoveNodeDeletesOnlyNodeFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	server := newMainServer(t, `["server","node"]`)
	if _, err := containers.JoinInstallation(t.Context(), dir, containers.Machine{ServerURL: server.url, ControlCA: server.ca}, "pbm_1", "a", "203.0.113.7", "1", "", "", ""); err != nil {
		t.Fatal(err)
	}
	config := containers.ServerConfig{Domain: "pb.example.test", Email: "ops@example.test", TLS: containers.TLSACME,
		Images: containers.ServerImages{Server: "example.test/server:1", Proxy: "caddy:2", Console: "example.test/console:1"}, BehindEdge: true}
	if err := containers.SaveServerConfig(dir, config); err != nil {
		t.Fatal(err)
	}
	nodeFiles := []string{"selfhost.json", "images.json", "tls.crt", "tls.key", ".selfhost.lock", "control-ca-abc.pem"}
	keepFiles := []string{"machine.json", installationFile, reporting.FloodStateFile, containers.ServerConfigFile}
	for _, name := range nodeFiles {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// machine.json and the server configuration were written for real above;
	// only the files pbh itself maintains get dummy contents.
	for _, name := range []string{installationFile, reporting.FloodStateFile} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\ncase \"$1\" in inspect) exit 1;; *) exit 0;; esac\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	previous := systemctlCommand
	systemctlCommand = func(context.Context, string, ...string) (string, error) { return "", nil }
	defer func() { systemctlCommand = previous }()
	previousRemover := hostNetworkRemover
	firewall := errors.New("the firewall refused")
	hostNetworkRemover = func(context.Context, string, io.Writer) error { return firewall }
	defer func() { hostNetworkRemover = previousRemover }()
	unit := filepath.Join(t.TempDir(), "paperboat-selfhost.service")
	previousUnit := serviceUnitFile
	serviceUnitFile = unit
	defer func() { serviceUnitFile = previousUnit }()

	var out strings.Builder
	if err := removeNode(t.Context(), dir, &out); !errors.Is(err, firewall) {
		t.Fatal(err)
	}
	if m, err := containers.LoadMachine(dir); err != nil || !slices.Contains(m.Parts, installation.Node) {
		t.Fatalf("a node that is still here was forgotten: %+v %v", m.Parts, err)
	}
	firewall = nil
	if err := removeNode(t.Context(), dir, &out); err != nil {
		t.Fatal(err)
	}
	if c, err := containers.LoadProxyConfig(dir); err != nil || c.BehindEdge {
		t.Errorf("the server does not serve port 443 itself: %v", err)
	}
	for _, name := range nodeFiles {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("node file %s survived: %v", name, err)
		}
	}
	for _, name := range keepFiles {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("server file %s was removed: %v", name, err)
		}
	}
	if m, err := containers.LoadMachine(dir); err != nil || slices.Contains(m.Parts, installation.Node) {
		t.Errorf("machine record still lists the node: %+v %v", m.Parts, err)
	}
	if _, err := os.Stat(unit); err != nil {
		t.Errorf("the service was not installed again: %v", err)
	}
	// A second removal (a second apply) does nothing and does not fail.
	if err := removeNode(t.Context(), dir, &out); err != nil {
		t.Fatalf("second removal: %v", err)
	}
}

func TestValidateNodePlaceSettingsAndFixedNotice(t *testing.T) {
	for _, tc := range []struct {
		text, want string
	}{
		{"", "PAPERBOAT_REGION_NAME is missing"},
		{"PAPERBOAT_REGION_NAME=Mumbai\n", "PAPERBOAT_REGION_ID is missing"},
		{"PAPERBOAT_REGION_NAME=Mumbai\nPAPERBOAT_REGION_ID=mumbai\n", "PAPERBOAT_NODE_ID is missing"},
		{"PAPERBOAT_REGION_NAME=Mumbai\nPAPERBOAT_REGION_ID=mumbai\nPAPERBOAT_NODE_ID=other-1\n", "PAPERBOAT_NODE_ID"},
		{"PAPERBOAT_REGION_NAME=Mumbai\nPAPERBOAT_REGION_ID=mumbai\nPAPERBOAT_NODE_ID=mumbai-1\n", ""},
	} {
		file, err := settings.Parse(tc.text)
		if err != nil {
			t.Fatal(err)
		}
		err = validateNodePlaceSettings(file, true)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%q: got %v, want %q", tc.text, err, tc.want)
		}
	}

	dir := filepath.Join(t.TempDir(), "state")
	m := &containers.Machine{Node: &containers.NodeSetup{Region: "mumbai", EndpointHost: "mumbai-1.example.test"}}
	if got := nodePlaceFixedNotice(dir, m, "mumbai", "mumbai-2"); got != "" {
		t.Fatalf("notice before node is ready: %q", got)
	}
	if err := selfhost.Initialize(dir, selfhost.Config{Name: "203.0.113.7", EndpointHost: "mumbai-1.example.test", Listen: "127.0.0.1:7277",
		TunnelDomain: "tunnel.example.test", RuntimeDomain: "runtime.example.test",
		Components: []selfhost.Component{{Capability: "relay", TCPPort: 31445, QUICPort: 31446, Region: "mumbai", FailureDomain: "203.0.113.7"}}}); err != nil {
		t.Fatal(err)
	}
	if got := nodePlaceFixedNotice(dir, m, "mumbai", "mumbai-2"); got != "" {
		t.Fatalf("notice before runtime is ready: %q", got)
	}
	statePath := filepath.Join(dir, "selfhost.json")
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	state["runtime_ready"] = true
	if raw, err = json.Marshal(state); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := nodePlaceFixedNotice(dir, m, "mumbai", "mumbai-1"); got != "" {
		t.Errorf("notice for matching IDs: %q", got)
	}
	if got := nodePlaceFixedNotice(dir, m, "mumbai", "mumbai-2"); !strings.Contains(got, "fixed once the node exists") || !strings.Contains(got, "mumbai-1") {
		t.Errorf("changed node ID notice: %q", got)
	}
	if got := nodePlaceFixedNotice(dir, m, "eu", "eu-1"); !strings.Contains(got, "fixed once the node exists") || !strings.Contains(got, "mumbai") {
		t.Errorf("changed region ID notice: %q", got)
	}
}
