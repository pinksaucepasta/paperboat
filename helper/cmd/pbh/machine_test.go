package main

import (
	"encoding/pem"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// The admin panel gets the settings without a secret in them.
func TestTheShownSettingsHaveNoSecret(t *testing.T) {
	file, err := settings.Parse(strings.Join([]string{"PAPERBOAT_PARTS=server,node", "PAPERBOAT_DATABASE_DSN=postgres://u:hidden-1@db/x", "PAPERBOAT_WORKOS_API_KEY_FILE=/hidden-2",
		"PAPERBOAT_DNS_PROVIDER=acme", "PAPERBOAT_DNS_API_TOKEN=hidden-3", "PAPERBOAT_BACKUP_TO_PASSWORD=hidden-4", "PAPERBOAT_REGISTRY_TOKEN=hidden-5",
		"PAPERBOAT_HTTPS_PROXY=http://u:hidden-6@proxy.example.test", "PAPERBOAT_HTTP_PROXY=http://proxy.example.test", "PAPERBOAT_TYPO=hidden-7"}, "\n"))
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
	if len(values) != 10 || values["PAPERBOAT_DNS_PROVIDER"] != "acme" || values["PAPERBOAT_HTTP_PROXY"] == "" || values["PAPERBOAT_PARTS"] != "server,node" {
		t.Errorf("shown %v", values)
	}
}

func TestAMachineWithoutTheServer(t *testing.T) {
	dir := stateDir(t)
	for text, want := range map[string]string{
		"PAPERBOAT_PARTS=node\n":    "PAPERBOAT_SERVER_URL is missing",
		"PAPERBOAT_PARTS=admin\n":   "PAPERBOAT_SERVER_URL is missing",
		"PAPERBOAT_PARTS=storage\n": "the storage only runs on the server's machine",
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
	if _, err := containers.JoinInstallation(t.Context(), dir, containers.Machine{ServerURL: server.url, ControlCA: server.ca}, "pbm_1", "a", "203.0.113.7", "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := joinedMachine(dir, strings.ToUpper(server.url)+"/", []installation.Part{installation.Node}); err != nil {
		t.Fatal(err)
	}
	if _, err := joinedMachine(dir, server.url, []installation.Part{installation.Watcher}); err == nil {
		t.Error("a dropped part was accepted")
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
	if _, err := containers.JoinInstallation(t.Context(), dir, containers.Machine{ServerURL: page.url, ControlCA: page.ca}, "pbm_1", "a", "203.0.113.7", "1"); err != nil {
		t.Fatal(err)
	}
	if m, err := joinedMachine(dir, page.url, []installation.Part{installation.Watcher}); err != nil || len(m.Taking) != 1 || m.Taking[0] != installation.Console {
		t.Errorf("a page cannot be taken away: %+v %v", m, err)
	}
}

// A line whose parts cannot run here changes nothing.
func TestALineWithAPartThatCannotRunChangesNothing(t *testing.T) {
	server := newMainServer(t, `["storage"]`)
	path := filepath.Join(t.TempDir(), "etc", "paperboat.env")
	before := settingsPath
	settingsPath = path
	t.Cleanup(func() { settingsPath = before })
	fs := newJoinTestFlags(server.ca)
	err := installMachine(t.Context(), fs, t.TempDir(), server.url, "pbm_1", containers.Images{}, false, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "the storage only runs on the server's machine") {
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

func newJoinTestFlags(ca string) *flag.FlagSet {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.String("control-ca", ca, "")
	fs.String("endpoint-host", "", "")
	return fs
}
