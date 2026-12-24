package main

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/relay/selfhost"
)

// joinServer answers POST /v1/selfhost/join: where the server goes, and to an address the refusals in order, then success.
type joinServer struct {
	*httptest.Server
	refusals []string // codes
	asked    []map[string]string
	added    func()
	node     map[string]string // for a node for everyone
}

func newJoinServer(t *testing.T) *joinServer {
	s := &joinServer{added: func() {}}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		if r.URL.Path != "/v1/selfhost/join" || json.NewDecoder(r.Body).Decode(&in) != nil || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		s.asked = append(s.asked, in)
		if len(s.refusals) > 0 && (in["address"] != "" || s.refusals[0] == "join_expired") {
			code := s.refusals[0]
			s.refusals = s.refusals[1:]
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": "say " + code + "."}})
			return
		}
		if in["address"] != "" {
			s.added()
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"region": "europe", "name": "Frankfurt", "node": s.node}})
	}))
	t.Cleanup(s.Close)
	return s
}

func joinFlags(t *testing.T, s *joinServer, args ...string) *flag.FlagSet {
	t.Helper()
	dir := t.TempDir()
	ca, token := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "join")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(token, []byte("pbj_token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	for _, name := range []string{"endpoint-host", "claim-listen", "control-ca"} {
		fs.String(name, "", "")
	}
	addJoinFlags(fs)
	if err := fs.Parse(append([]string{"--api", s.URL, "--join-file", token, "--control-ca", ca}, args...)); err != nil {
		t.Fatal(err)
	}
	return fs
}

func joinerFor(t *testing.T, fs *flag.FlagSet) *containers.Joiner {
	t.Helper()
	joiner, err := joinerFromFlags(fs)
	if err != nil || joiner == nil {
		t.Fatalf("joiner %v, %v", joiner, err)
	}
	return joiner
}

func initialize(t *testing.T, fs *flag.FlagSet, dir, region, name string) {
	t.Helper()
	config, err := stageInstallFiles(dir, fs, selfhost.Config{Name: name, EndpointHost: "203.0.113.10", Listen: "127.0.0.1:38443", Components: []selfhost.Component{
		{Capability: "relay", TCPPort: 7274, QUICPort: 7275, Region: region, FailureDomain: "d"},
		{Capability: "tunnel", TCPPort: 7272, QUICPort: 7273, Region: region, FailureDomain: "d"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := selfhost.Initialize(dir, config); err != nil {
		t.Fatal(err)
	}
}

// The install line decides region, name and both roles. A refused line changes nothing; what an earlier try left is kept when it
// is for the same place and dropped otherwise.
func TestInstallLineDecidesWhereTheServerGoes(t *testing.T) {
	s := newJoinServer(t)
	dir := filepath.Join(t.TempDir(), "state")
	prepare := func(args ...string) (containers.JoinTarget, *flag.FlagSet, error) {
		fs := joinFlags(t, s, args...)
		target, err := prepareJoin(t.Context(), joinerFor(t, fs), fs, dir)
		return target, fs, err
	}
	target, fs, err := prepare("--endpoint-host", "203.0.113.10", "--claim-listen", "[::]:7277")
	if err != nil {
		t.Fatal(err)
	}
	config, err := freshInstallConfig(t.Context(), fs, target)
	if err != nil || installationMode(config) != "both" || config.Name != "Frankfurt" || config.EndpointHost != "203.0.113.10" || config.Components[0].Region != "europe" || config.Components[1].Region != "europe" || !installedFor(config, target) {
		t.Fatalf("installs %+v, %v", config, err)
	}
	if len(s.asked) != 1 || s.asked[0]["token"] != "pbj_token" || s.asked[0]["address"] != "" {
		t.Fatalf("asked %v", s.asked)
	}

	initialize(t, fs, dir, "europe", "Frankfurt")
	key, err := os.ReadFile(filepath.Join(dir, "tls.key"))
	if err != nil {
		t.Fatal(err)
	}
	s.refusals = []string{"join_expired"}
	if _, _, err = prepare(); err == nil || err.Error() != "say join_expired." {
		t.Fatalf("an expired line: %v", err)
	}
	if _, _, err = prepare("--endpoint-host", "203.0.113.10"); err != nil {
		t.Fatal(err)
	}
	if kept, err := os.ReadFile(filepath.Join(dir, "tls.key")); err != nil || !bytes.Equal(kept, key) {
		t.Fatalf("the same line did not keep its identity: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	initialize(t, fs, dir, "asia", "Tokyo")
	if _, _, err = prepare(); err != nil {
		t.Fatal(err)
	}
	if _, err := selfhost.ReadConfig(dir); !os.IsNotExist(err) {
		t.Fatalf("an unfinished install for another region was kept: %v", err)
	}

	fs = joinFlags(t, s)
	if err := fs.Set("api", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := joinerFromFlags(fs); err == nil {
		t.Fatal("a token without --api was taken")
	}
}

// A node for everyone also gets its DNS name and the domains it serves from its line, and is claimed at its own address: nobody finds
// it under its name yet.
func TestTheLineOfANodeForEveryoneNamesIt(t *testing.T) {
	s := newJoinServer(t)
	s.node = map[string]string{"endpoint_host": "europe-1a2b3c4d.nodes.example.test", "tunnel_domain": "tunnel.example.test", "runtime_domain": "runtime.example.test"}
	dir := filepath.Join(t.TempDir(), "state")
	fs := joinFlags(t, s, "--endpoint-host", "203.0.113.10", "--claim-listen", "[::]:7277")
	target, err := prepareJoin(t.Context(), joinerFor(t, fs), fs, dir)
	if err != nil {
		t.Fatal(err)
	}
	config, err := freshInstallConfig(t.Context(), fs, target)
	if err != nil || config.EndpointHost != "europe-1a2b3c4d.nodes.example.test" || config.TunnelDomain != "tunnel.example.test" || config.RuntimeDomain != "runtime.example.test" || !config.BrowserAccess {
		t.Fatalf("installs %+v, %v", config, err)
	}
	if config, err = stageInstallFiles(dir, fs, config); err != nil {
		t.Fatal(err)
	}
	if err = selfhost.Initialize(dir, config); err != nil {
		t.Fatal(err)
	}
	if _, address, _, err := selfhost.CreateCode(dir); err != nil || address != "203.0.113.10:7277" {
		t.Fatalf("claimed at %q, %v", address, err)
	}
	if target, err = prepareJoin(t.Context(), joinerFor(t, fs), fs, dir); err != nil { // the same line again
		t.Fatal(err)
	}
	if kept, err := selfhost.ReadConfig(dir); err != nil || !installedFor(kept, target) {
		t.Fatalf("the same line started over: %v", err)
	}
	if _, err = freshInstallConfig(t.Context(), joinFlags(t, s, "--endpoint-host", "node.example.test"), target); err == nil || !strings.Contains(err.Error(), "IPv4 address") {
		t.Fatalf("a name as the address of a named node: %v", err)
	}
	s.node["runtime_domain"] = "tunnel.example.test"
	if target, err = prepareJoin(t.Context(), joinerFor(t, fs), fs, dir); err != nil {
		t.Fatal(err)
	}
	if _, err = freshInstallConfig(t.Context(), fs, target); err == nil || !strings.Contains(err.Error(), "must not overlap") {
		t.Fatalf("overlapping domains: %v", err)
	}
}

// There is one way to add a machine: without an install line, and with nothing installed, pbh install says where to get one.
func TestInstallWithoutALineAddsNothing(t *testing.T) {
	if err := containers.CheckHost(); err != nil {
		t.Skip("supported installer host required")
	}
	dir := filepath.Join(t.TempDir(), "state")
	err := run(t.Context(), []string{"install", "--no-service", "--state-dir", dir}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "install line") || !strings.Contains(err.Error(), "pbh setup") {
		t.Fatalf("installed without a line: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("it left %s: %v", dir, err)
	}
}

// pbh tries again while its port is closed, says why once, and stops on a refusal that will not pass. The token is not kept.
func TestCompleteJoinTriesUntilThePortIsOpen(t *testing.T) {
	joinRetry = 0
	s := newJoinServer(t)
	dir := filepath.Join(t.TempDir(), "state")
	initialize(t, joinFlags(t, s), dir, "europe", "Frankfurt")
	state := filepath.Join(dir, "selfhost.json")
	s.refusals = []string{"join_unreachable", "join_unreachable"}
	s.added = func() { // the control plane's claim arrived
		raw, _ := os.ReadFile(state)
		if err := os.WriteFile(state, bytes.Replace(raw, []byte(`"runtime_ready": false`), []byte(`"runtime_ready": true`), 1), 0o600); err != nil {
			t.Error(err)
		}
	}
	var out bytes.Buffer
	if err := completeJoin(t.Context(), joinerFor(t, joinFlags(t, s)).Add, dir, "This node is added.", &out); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out.String(), "say join_unreachable."); n != 1 || !strings.Contains(out.String(), "is added") {
		t.Fatalf("said %q", out.String())
	}
	if len(s.asked) != 3 || s.asked[2]["address"] != "203.0.113.10:38443" || !strings.HasPrefix(s.asked[2]["code"], "pbh1.") {
		t.Fatalf("asked %d times", len(s.asked))
	}
	raw, err := os.ReadFile(state)
	if err != nil || strings.Contains(string(raw)+out.String(), "pbj_token") {
		t.Fatalf("the token was kept or printed: %v", err)
	}

	other := filepath.Join(t.TempDir(), "state")
	initialize(t, joinFlags(t, s), other, "europe", "Frankfurt")
	s.refusals = []string{"join_used"}
	if err := completeJoin(t.Context(), joinerFor(t, joinFlags(t, s)).Add, other, "", &out); err == nil || err.Error() != "say join_used." {
		t.Fatalf("a used line: %v", err)
	}
}

// A line that a running node cannot use is refused by check-host, which install.sh runs before it stops the node.
func TestCheckHostAsksWithTheNodesOwnCredential(t *testing.T) {
	var asked []string
	s := &joinServer{Server: httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		asked = append(asked, fmt.Sprint(r.Header.Get("Authorization"), " ", in["check"]))
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":{"code":"join_refused","message":"This machine is a node of a workspace already."}}`)
	}))}
	t.Cleanup(s.Close)
	dir, credential := filepath.Join(t.TempDir(), "state"), strings.Repeat("c", 48)
	fs := joinFlags(t, s)
	initialize(t, fs, dir, "europe", "Frankfurt")
	state := filepath.Join(dir, "selfhost.json")
	raw, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal([]string{"-node-id", "n", "-control-url", s.URL})
	deployment, _ := json.Marshal(map[string]string{"control_url": s.URL, "control_ca_file": fs.Lookup("control-ca").Value.String()})
	if err = os.MkdirAll(filepath.Join(dir, "tunnel"), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string][]byte{state: bytes.Replace(raw, []byte(`"runtime_ready": false`), []byte(`"runtime_ready": true`), 1),
		filepath.Join(dir, "tunnel/runtime.args"): args, filepath.Join(dir, "tunnel/deployment.json"): deployment, filepath.Join(dir, "tunnel/runtime.credential"): []byte(credential)} {
		if err = os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err = checkJoin(t.Context(), joinerFor(t, fs), dir); err == nil || err.Error() != "This machine is a node of a workspace already." {
		t.Fatalf("the line was not refused: %v", err)
	}
	if len(asked) != 1 || asked[0] != "Bearer "+credential+" true" {
		t.Fatalf("asked %v", asked)
	}
}
