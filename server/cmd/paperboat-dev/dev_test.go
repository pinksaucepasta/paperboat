package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/proxyprotocol"
)

func TestTakenPorts(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	number := listener.Addr().(*net.TCPAddr).Port
	p := port{"tcp", "127.0.0.1", number, "server"}
	if err := refuseTaken([]port{p}); err == nil || !strings.Contains(err.Error(), "the server needs it") {
		t.Fatalf("a taken port: %v", err)
	}
	_ = listener.Close()
	if err := refuseTaken([]port{p}); err != nil {
		t.Fatalf("a free port: %v", err)
	}
}

// What the kernel lists where a normal user may not try ports 80 and 443: an installed pb's 127.100.0.1 is not in the way.
func TestListedPorts(t *testing.T) {
	directory := t.TempDir() + "/"
	const head = "  sl  local_address rem_address   st\n"
	for name, text := range map[string]string{
		"tcp":  head + "   0: 0100647F:01BB 00000000:0000 0A\n   1: 010011AC:0050 0200A8C0:C001 01\n",
		"tcp6": head + "   0: 00000000000000000000000000000000:1C68 00000000000000000000000000000000:0000 0A\n",
		"udp":  head + "   0: 010011AC:01BB 00000000:0000 07\n",
	} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		port
		want bool
	}{
		{port{"tcp", "172.17.0.1", 443, ""}, false},
		{port{"tcp", "127.100.0.1", 443, ""}, true},
		{port{"tcp", "172.17.0.1", 80, ""}, false}, // a connection, not a listener
		{port{"tcp", "172.17.0.1", 7272, ""}, true},
		{port{"udp", "172.17.0.1", 443, ""}, true},
		{port{"udp", "192.168.0.2", 443, ""}, false},
	} {
		if got := listed(directory, c.port); got != c.want {
			t.Errorf("%s %s:%d listed = %v, want %v", c.network, c.host, c.number, got, c.want)
		}
	}
}

// A computer without Docker's bridge, or whose bridge is not there, takes its network address instead.
func TestOwnBridge(t *testing.T) {
	for _, gateways := range []string{"", "\n", "fd00::1\n", "8.8.8.8\n", "10.255.254.253\n", "127.0.0.1\n"} {
		if got := ownBridge(gateways); got.IsValid() {
			t.Errorf("ownBridge(%q) = %s", gateways, got)
		}
	}
	own := networkAddress()
	if !own.IsValid() {
		t.Skip("this computer has no private address")
	}
	if got := ownBridge("fd00::1\n10.255.254.253\n" + own.String() + "\n"); got != own {
		t.Errorf("ownBridge = %s, want %s", got, own)
	}
}

func TestProxyHeader(t *testing.T) {
	for _, client := range []string{"192.0.2.7:4711", "[2001:db8::7]:4711"} {
		want := netip.MustParseAddrPort(client)
		header := proxyprotocol.V2(proxyprotocol.Stream, want, netip.MustParseAddrPort("127.0.0.1:443"))
		reader := bufio.NewReader(strings.NewReader(string(header) + "hello"))
		got, err := readProxyHeader(reader)
		rest, _ := reader.ReadString(0)
		if err != nil || got != want || rest != "hello" {
			t.Errorf("%s: read %s, %v, then %q", client, got, err, rest)
		}
	}
}

func TestSourceChanges(t *testing.T) {
	s := &settings{root: t.TempDir()}
	g := &group{modules: []string{"server"}}
	write := func(name, text string) uint64 {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(s.root, "server", "docs"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(s.root, "server", name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		sum, err := s.source(g)
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	before := write("a.go", "one")
	if write("a_test.go", "x") != before || write("docs/a.md", "x") != before {
		t.Error("a test or a document rebuilds the server")
	}
	if write("a.go", "longer") == before || write("a.sql", "x") == before {
		t.Error("a changed file does not rebuild the server")
	}
}

// What a page build writes itself does not make the next one necessary.
func TestSourceWithoutBuilt(t *testing.T) {
	s := &settings{root: t.TempDir()}
	g := &group{modules: []string{"console", "bun.lock"}}
	public := filepath.Join(s.root, "console", "public")
	if err := errors.Join(os.MkdirAll(public, 0o700), os.WriteFile(filepath.Join(s.root, "bun.lock"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	before, err := s.source(g)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(public, "wasm_exec.js"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if after, err := s.source(g); err != nil || after != before {
		t.Errorf("a built file changes the source: %v", err)
	}
	if err := os.WriteFile(filepath.Join(s.root, "bun.lock"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if after, err := s.source(g); err != nil || after == before {
		t.Errorf("a changed package does not change the source: %v", err)
	}
}

func TestOneRunsAtATime(t *testing.T) {
	dir := t.TempDir()
	for _, c := range [][2]string{{"dev", "start"}, {"start", "dev"}, {"start", "dev-reset"}, {"dev", "dev"}} {
		lock, err := hold(t.Context(), dir, c[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hold(t.Context(), dir, c[1]); err == nil || !strings.Contains(err.Error(), "make "+c[0]+" is running") {
			t.Errorf("make %s beside make %s: %v", c[1], c[0], err)
		}
		_ = lock.Close()
	}
}

func TestPublicAddress(t *testing.T) {
	for text, want := range map[string]bool{"203.0.113.7": true, "10.0.0.76": false, "100.100.1.1": false, "127.0.0.1": false, "169.254.1.1": false, "2001:db8::1": false} {
		if got := publicAddress(netip.MustParseAddr(text)); got != want {
			t.Errorf("publicAddress(%s) = %v, want %v", text, got, want)
		}
	}
}

// A connection that says our word is this computer, one that says something else, or nothing, another; no connection says nothing.
func TestWhoAnswersAtThePublicAddress(t *testing.T) {
	for _, c := range []struct {
		name, reply    string
		closed         bool
		answered, same bool
	}{{"this computer", "the word", false, true, true}, {"another", "SSH-2.0-x", false, true, false}, {"another that says nothing", "", false, true, false}, {"nobody", "", true, false, false}} {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		if c.closed {
			_ = listener.Close()
		} else {
			go func() {
				if conn, err := listener.Accept(); err == nil {
					_, _ = io.WriteString(conn, c.reply)
					_ = conn.Close()
				}
			}()
		}
		if answered, same := says(t.Context(), listener.Addr().String(), "the word"); answered != c.answered || same != c.same {
			t.Errorf("%s: answered %v, same %v", c.name, answered, same)
		}
		_ = listener.Close()
	}
}

// The rules lead the public address to this computer for its own connections and its containers', and removing takes away what a
// killed run left twice and nothing of anybody else.
func TestTheWayIsUndone(t *testing.T) {
	bin, state := t.TempDir(), filepath.Join(t.TempDir(), "rules")
	const fake = `#!/bin/sh
shift 4 # -w 10 -t nat
what=$1 chain=$2; shift 2
line="$chain $*"
touch "$RULES"
case $what in
-I) echo "$line" >>"$RULES" ;;
-C) grep -qxF -e "$line" "$RULES" ;;
-D) n=$(grep -nxF -e "$line" "$RULES" | head -n1 | cut -d: -f1); sed -i.old "${n}d" "$RULES" ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "iptables"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(script string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "sh", "-c", script)
		cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "RULES=" + state}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		raw, _ := os.ReadFile(state)
		return string(raw)
	}
	public, own := netip.MustParseAddr("203.0.113.7"), netip.MustParseAddr("10.0.0.76")
	const foreign = "OUTPUT -d 203.0.113.7/32 -j DNAT --to-destination 10.0.0.9\n"
	if err := os.WriteFile(state, []byte(foreign), 0o600); err != nil {
		t.Fatal(err)
	}
	got := run(wayScript(public, own, true))
	for _, chain := range []string{"OUTPUT", "PREROUTING"} {
		if !strings.Contains(got, chain+" -d 203.0.113.7/32 -m comment --comment paperboat-dev -j DNAT --to-destination 10.0.0.76\n") {
			t.Errorf("no rule in %s:\n%s", chain, got)
		}
	}
	run(wayScript(public, own, true))
	if got := run(wayScript(public, own, false)); got != foreign {
		t.Errorf("left behind:\n%s", got)
	}
}

func TestTheNodeBehindAPublicAddress(t *testing.T) {
	s := &settings{address: netip.MustParseAddr("203.0.113.7"), behind: netip.MustParseAddr("10.0.0.76")}
	if !s.public() || s.nodeListen() == s.address.String() {
		t.Errorf("public %v, listens on %q", s.public(), s.nodeListen())
	}
	for _, address := range []string{"192.168.0.2", "100.101.102.103", "127.0.0.1"} { // a home network, a tailnet, this computer
		if (&settings{address: netip.MustParseAddr(address)}).public() {
			t.Errorf("%s counts as public", address)
		}
	}
}

func TestDevelopersOnly(t *testing.T) {
	for path, want := range map[string]bool{
		"/__nextjs_launch-editor": true, "/__nextjs_attach-nodejs-inspector": true, "//__nextjs_source-map": true, "/_next/mcp": true,
		"/": false, "/_next/webpack-hmr": false, "/_next/static/chunks/a.js": false, "/v1/machines": false,
	} {
		if got := developersOnly(path); got != want {
			t.Errorf("developersOnly(%q) = %v, want %v", path, got, want)
		}
	}
}

// Nobody but the owner gets an account in the error tracker, which the internet may reach.
func TestTrackerSignUp(t *testing.T) {
	for path, want := range map[string]bool{"/_allauth/browser/v1/auth/signup": true, "/_allauth/browser/v1/auth/provider/signup": true,
		"/_allauth/browser/v1/auth/login": false, "/api/1/envelope/": false, "/signup": false} {
		if got := trackerSignUp(path); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
}

// What the admin panel lists under Servers is what runs here.
func TestPartsHere(t *testing.T) {
	all := &settings{docker: true}
	if got := strings.Join(all.partsHere(), " "); got != "server console admin watcher database storage tracker" {
		t.Error(got)
	}
	bare := &settings{database: "postgres://elsewhere"}
	if got := strings.Join(bare.partsHere(), " "); got != "server console admin watcher" {
		t.Error(got)
	}
}

// The log has every line with its part's name; the terminal gets a part's last lines once, when it ended.
func TestPartsWriteToTheLog(t *testing.T) {
	dir := t.TempDir()
	if err := openLog(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = record.file.Close(); record.file = nil })
	part := &output{name: "node"}
	for i := range lastLines + 1 {
		fmt.Fprintf(part, "line %d\nhalf", i)
		fmt.Fprint(part, " a line\n")
	}
	raw, err := os.ReadFile(logPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), "node     | half a line\n"); got != lastLines+1 {
		t.Fatalf("%d whole lines in the log:\n%s", got, raw)
	}
	if end := part.end(); strings.Count(end, "\n") != lastLines || !strings.HasSuffix(end, "half a line") || part.end() != "" {
		t.Fatalf("the last lines: %q", end)
	}

	record.size = maxLog + 1
	fmt.Fprintln(part, "new")
	if raw, err = os.ReadFile(logPath(dir)); err != nil || string(raw) != "node     | new\n" {
		t.Fatalf("a full log does not start anew: %v, %q", err, raw)
	}
}

// Updates, Errors, Servers and Machines read their version from these programs: one word for all.
func TestOneVersionWord(t *testing.T) {
	for _, g := range (&settings{root: t.TempDir(), domain: localDomain}).groups() {
		for _, p := range g.programs {
			if p.module != "helper" && p.file != "paperboat-dev-node" && !strings.Contains(p.flags, "ersion="+devVersion) {
				t.Errorf("%s is built without the version %s", p.file, devVersion)
			}
		}
	}
}

// The install command of the console, pb and recipes works without a release: curl and PowerShell get a script that names this
// server, the script gets pb for its platform, and everything else goes on to the server.
func TestInstallCommand(t *testing.T) {
	pb := filepath.Join(t.TempDir(), "pb")
	if err := os.WriteFile(pb, []byte("a program"), 0o600); err != nil {
		t.Fatal(err)
	}
	asked := ""
	i := &installer{address: "https://api.example.test", binary: func(goos, goarch string) (string, error) { asked = goos + "/" + goarch; return pb, nil }}
	get := func(path, agent string) (string, bool) {
		r, w := httptest.NewRequest(http.MethodGet, path, nil), httptest.NewRecorder()
		r.Header.Set("User-Agent", agent)
		served := i.serve(w, r)
		return w.Body.String(), served
	}
	for agent, want := range map[string]string{"curl/8.5.0": "server='https://api.example.test'", "Mozilla/5.0 (Windows NT 10.0) WindowsPowerShell/5.1": "$server = 'https://api.example.test'"} {
		if got, _ := get("/", agent); !strings.Contains(got, want) || strings.Contains(got, "{{") {
			t.Errorf("%s got %q", agent, got)
		}
	}
	if got, _ := get("/pb-linux-arm64", "curl/8.5.0"); got != "a program" || asked != "linux/arm64" {
		t.Errorf("pb is %q for %s", got, asked)
	}
	for _, path := range []string{"/", "/v1/machines", "/pb-plan9-amd64", "/pb-linux-amd64/../x"} {
		if _, served := get(path, "Mozilla/5.0"); served {
			t.Errorf("%s does not reach the server", path)
		}
	}
}
