package containers

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// statefulDocker is a docker on PATH that keeps containers as files: `run -d` creates one with its owner and spec
// labels, `stop` and `rm` change it, `container ls` and `inspect` read it. Every call is logged.
func statefulDocker(t *testing.T) (log, state string) {
	t.Helper()
	bin, state := t.TempDir(), t.TempDir()
	log = filepath.Join(bin, "calls")
	script := `#!/bin/sh
echo "$@" >> "$FIXTURE_LOG"
st="$FIXTURE_STATE"
last() { for a in "$@"; do l=$a; done; echo "$l"; }
after() { key=$1; shift; prev=; for a in "$@"; do [ "$prev" = "$key" ] && { echo "$a"; return; }; prev=$a; done; }
label() { key=$1; shift; prev=; for a in "$@"; do if [ "$prev" = --label ]; then case "$a" in "$key="*) echo "${a#$key=}"; return;; esac; fi; prev=$a; done; }
case "$1" in
run)
  if [ "$2" = --rm ]; then
    case "$*" in *--pre-deploy*) exit "${MIGRATE_PRE_EXIT:-0}" ;; esac
    exit "${MIGRATE_EXIT:-0}"
  fi
  echo "$(label io.paperboat.pbh-owner "$@") $(label io.paperboat.pbh-spec "$@")" > "$st/$(after --name "$@").run" ;;
container)
  n=$(echo "$*" | sed -n 's|.*name=^/\([^$]*\)\$.*|\1|p')
  if [ -e "$st/$n.run" ] || [ -e "$st/$n.stopped" ]; then echo "$n"; fi ;;
inspect)
  n=$(last "$@")
  if [ -e "$st/$n.run" ]; then f="$st/$n.run"; r=true; elif [ -e "$st/$n.stopped" ]; then f="$st/$n.stopped"; r=false; else exit 1; fi
  read o s i < "$f"
  printf '{"owner":"%s","running":%s,"image_id":"x","image":"%s","spec":"%s"}\n' "$o" "$r" "$i" "$s" ;;
stop) n=$(last "$@"); [ -e "$st/$n.run" ] && mv "$st/$n.run" "$st/$n.stopped" ;;
start) n=$(last "$@"); mv "$st/$n.stopped" "$st/$n.run" ;;
rm) n=$(last "$@"); rm -f "$st/$n.run" "$st/$n.stopped" ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FIXTURE_LOG", log)
	t.Setenv("FIXTURE_STATE", state)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	previous, releases, tick, drain, conns := journalSocket, ReleasesRoot, upgradeTick, ServerDrainTimeout, openConnections
	journalSocket, ReleasesRoot, upgradeTick, ServerDrainTimeout = filepath.Join(bin, "no-journal"), t.TempDir(), 20*time.Millisecond, time.Second
	openConnections = func(string) (int, error) { return 0, nil }
	if err := os.Mkdir(filepath.Join(ReleasesRoot, "current"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		journalSocket, ReleasesRoot, upgradeTick, ServerDrainTimeout, openConnections = previous, releases, tick, drain, conns
	})
	return log, state
}

// fakeSlots answers /readyz and /metrics for each slot. Once failing is set, the new (b) slot's 5xx count grows by one
// on every read, so a hold sees it rise whenever its baseline was taken.
func fakeSlots(t *testing.T, failing *atomic.Int64) {
	t.Helper()
	servers := map[string]*httptest.Server{}
	var errorsSoFar atomic.Int64
	for slot := range serverSlots {
		servers[serverSlots[slot]] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/metrics" {
				io.WriteString(w, `{"data":{"status":"ready"}}`)
				return
			}
			n := int64(0)
			if slot == "b" && failing.Load() > 0 {
				n = errorsSoFar.Add(1)
			}
			fmt.Fprintf(w, `{"data":{"typed":[{"name":"paperboat_server_http_requests_total","labels":[{"name":"status_class","value":"2xx"}],"value":40},`+
				`{"name":"paperboat_server_http_requests_total","labels":[{"name":"status_class","value":"5xx"}],"value":%d}]}}`, n)
		}))
		t.Cleanup(servers[serverSlots[slot]].Close)
	}
	previous := serverURL
	serverURL = func(address, path string) string { return servers[address].URL + path }
	t.Cleanup(func() { serverURL = previous })
}

// servingOldServer makes slot a's server and the proxy run as a previous service left them; the server carries the
// spec of an older configuration.
func servingOldServer(t *testing.T, state, dir string, c ServerConfig) {
	owner := installationOwner(dir)
	if err := os.WriteFile(filepath.Join(state, slotContainer(owner, "a")+".run"), []byte(owner+" old-spec\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	proxy := argsSpec(proxyArgs(dir, c, owner, false))
	if err := os.WriteFile(filepath.Join(state, serverContainer(owner, "proxy")+".run"), []byte(owner+" "+proxy+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func serveUntil(t *testing.T, dir string, done func(ServerStatus) bool) ServerStatus {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() { result <- ServeServer(ctx, dir, io.Discard) }()
	defer func() {
		cancel()
		if err := <-result; err != nil {
			t.Errorf("ServeServer = %v", err)
		}
	}()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if status, err := ReadServerStatus(dir); err == nil && done(status) {
			return status
		}
		time.Sleep(20 * time.Millisecond)
	}
	status, _ := ReadServerStatus(dir)
	t.Fatalf("the service never reached the expected state; last status %+v", status)
	return status
}

func upgradeSetup(t *testing.T, steps []int) (log, state, dir string, c ServerConfig) {
	log, state = statefulDocker(t)
	dir, c = t.TempDir(), testServerConfig()
	if err := SaveServerConfig(dir, c); err != nil {
		t.Fatal(err)
	}
	if err := WriteUpgradeRequest(dir, UpgradeRequest{Hold: time.Second, Steps: steps}); err != nil {
		t.Fatal(err)
	}
	servingOldServer(t, state, dir, c)
	return log, state, dir, c
}

func lineIndex(t *testing.T, lines []string, what string, match func(string) bool) int {
	t.Helper()
	i := indexOf(lines, match)
	if i < 0 {
		t.Fatalf("no %s in %q", what, lines)
	}
	return i
}

// The whole order the user's design fixes: pre-deployment migrations, the new server beside the old one, every
// traffic step as a proxy reload (never a restart), the old server retired, and only then the post-deployment
// migrations.
func TestServerUpgradeRollsOutBesideTheServingServerAndMigratesPostDeployLast(t *testing.T) {
	log, state, dir, c := upgradeSetup(t, []int{5, 50})
	var errors5xx atomic.Int64
	fakeSlots(t, &errors5xx)
	status := serveUntil(t, dir, func(s ServerStatus) bool { return s.State == "ready" || s.State == "failed" })
	if status.State != "ready" || status.RestorePoint.IsZero() {
		t.Fatalf("status %+v, want ready with a restore point", status)
	}
	owner, lines := installationOwner(dir), calls(t, log)
	pre := lineIndex(t, lines, "pre-deploy migration", func(l string) bool {
		return strings.HasPrefix(l, "run --rm") && strings.HasSuffix(l, "migrate --pre-deploy")
	})
	start := lineIndex(t, lines, "new server start", func(l string) bool {
		return strings.HasPrefix(l, "run -d") && strings.Contains(l, "--name "+slotContainer(owner, "b")) && strings.Contains(l, "PAPERBOAT_HTTP_ADDRESS="+serverSlots["b"])
	})
	handover := lineIndex(t, lines, "worker handover", func(l string) bool { return l == "kill --signal=SIGUSR1 "+slotContainer(owner, "a") })
	stop := lineIndex(t, lines, "old server stop", func(l string) bool {
		return strings.HasPrefix(l, "stop") && strings.HasSuffix(l, slotContainer(owner, "a"))
	})
	post := lineIndex(t, lines, "post-deploy migration", func(l string) bool {
		return strings.HasPrefix(l, "run --rm") && strings.HasSuffix(l, "paperboat-server migrate")
	})
	if !(pre < start && start < handover && handover < stop && stop < post) {
		t.Fatalf("out of order: pre %d, start %d, handover %d, stop %d, post %d: %q", pre, start, handover, stop, post, lines)
	}
	reloads := 0
	for _, l := range lines {
		if strings.Contains(l, "caddy reload") {
			reloads++
		}
		if strings.HasPrefix(l, "stop") && strings.Contains(l, serverContainer(owner, "proxy")) {
			t.Fatalf("the proxy was restarted: %q", l)
		}
	}
	if reloads < 4 { // adopt, 5%, 50%, 100%
		t.Fatalf("%d proxy reloads, want one per traffic step: %q", reloads, lines)
	}
	if ServingSlot(dir) != "b" {
		t.Fatalf("serving slot %s, want b", ServingSlot(dir))
	}
	if _, err := os.Stat(filepath.Join(state, slotContainer(owner, "a")+".run")); !os.IsNotExist(err) {
		t.Fatal("the previous server still runs")
	}
	if file, _ := os.ReadFile(caddyfilePath(dir)); string(file) != caddyfile(c, serverRoute{Serving: serverSlots["b"]}) {
		t.Fatalf("the proxy does not route every request to the new server:\n%s", file)
	}
}

// With the same image only the settings changed: the new server gets everybody as soon as it is ready, and whoever waits for that does
// not wait for the connections that are still open to the old one. The service ends those.
func TestASettingsChangeMakesNobodyWait(t *testing.T) {
	log, state, dir, c := upgradeSetup(t, nil)
	if err := WriteUpgradeRequest(dir, DefaultUpgrade); err != nil { // minutes, if they counted
		t.Fatal(err)
	}
	owner := installationOwner(dir)
	old := filepath.Join(state, slotContainer(owner, "a")+".run")
	if err := os.WriteFile(old, []byte(owner+" old-spec "+c.Images.Server+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var open atomic.Int64
	open.Store(1)
	ServerDrainTimeout = time.Hour
	openConnections = func(string) (int, error) { return int(open.Load()), nil }
	var errors5xx atomic.Int64
	fakeSlots(t, &errors5xx)
	var waited bool
	serveUntil(t, dir, func(s ServerStatus) bool {
		if s.State != "ready" {
			return false
		}
		if !waited {
			waited = true
			if ServingSlot(dir) != "b" || !fileExists(old) {
				t.Errorf("ready with slot %s serving, the old server runs: %v", ServingSlot(dir), fileExists(old))
			}
			open.Store(0)
		}
		return !fileExists(old)
	})
	lines := calls(t, log)
	lineIndex(t, lines, "worker handover", func(l string) bool { return l == "kill --signal=SIGUSR1 "+slotContainer(owner, "a") })
	if file, _ := os.ReadFile(caddyfilePath(dir)); string(file) != caddyfile(c, serverRoute{Serving: serverSlots["b"]}) {
		t.Fatalf("the proxy does not route every request to the new server:\n%s", file)
	}
}

// A 5xx from the new server during a step's hold sends every request back to the old server and stops the new one;
// no post-deployment migration has run, so the old server is safe on the schema.
func TestServerUpgradeRollsBackOnAnyServerErrorDuringAHold(t *testing.T) {
	log, state, dir, c := upgradeSetup(t, []int{5, 50})
	var errors5xx atomic.Int64
	fakeSlots(t, &errors5xx)
	go func() {
		for i := 0; i < 1000; i++ {
			if s, err := ReadServerStatus(dir); err == nil && s.State == "upgrading" && strings.HasPrefix(s.Detail, "5%") {
				errors5xx.Store(1)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	status := serveUntil(t, dir, func(s ServerStatus) bool { return s.State == "ready" || s.State == "failed" })
	if status.State != "failed" || !strings.Contains(status.Detail, "5xx") || status.ServerImage != c.Images.Server {
		t.Fatalf("status %+v, want failed on a 5xx", status)
	}
	owner, lines := installationOwner(dir), calls(t, log)
	if i := indexOf(lines, func(l string) bool {
		return strings.HasPrefix(l, "run --rm") && strings.HasSuffix(l, "paperboat-server migrate")
	}); i >= 0 {
		t.Fatalf("a post-deployment migration ran on a rolled-back upgrade: %q", lines[i])
	}
	if i := indexOf(lines, func(l string) bool { return strings.Contains(l, "SIGUSR1") }); i >= 0 {
		t.Fatalf("the serving server was retired: %q", lines[i])
	}
	if ServingSlot(dir) != "a" {
		t.Fatal("the serving slot moved")
	}
	if _, err := os.Stat(filepath.Join(state, slotContainer(owner, "b")+".run")); !os.IsNotExist(err) {
		t.Fatal("the new server still runs")
	}
	if file, _ := os.ReadFile(caddyfilePath(dir)); string(file) != caddyfile(c, serverRoute{Serving: serverSlots["a"]}) {
		t.Fatalf("requests were not sent back to the serving server:\n%s", file)
	}
}

func TestServerUpgradeStopsOnAbort(t *testing.T) {
	_, _, dir, _ := upgradeSetup(t, []int{5})
	var errors5xx atomic.Int64
	fakeSlots(t, &errors5xx)
	go func() {
		for i := 0; i < 1000; i++ {
			if s, err := ReadServerStatus(dir); err == nil && s.State == "upgrading" && strings.HasPrefix(s.Detail, "5%") {
				_ = RequestUpgradeAbort(dir)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	status := serveUntil(t, dir, func(s ServerStatus) bool { return s.State == "ready" || s.State == "failed" })
	if status.State != "failed" || !strings.Contains(status.Detail, "abort") || ServingSlot(dir) != "a" {
		t.Fatalf("status %+v slot %s, want failed by the abort on slot a", status, ServingSlot(dir))
	}
}

// An abort sent while install hands the upgrade to the service (release.py's red check can come that early) is not
// lost: no new server starts and no request reaches one.
func TestServerUpgradeAbortBeforeItStartsKeepsEveryRequestOnTheServingServer(t *testing.T) {
	log, _, dir, _ := upgradeSetup(t, []int{5})
	var errors5xx atomic.Int64
	fakeSlots(t, &errors5xx)
	if err := RequestUpgradeAbort(dir); err != nil {
		t.Fatal(err)
	}
	status := serveUntil(t, dir, func(s ServerStatus) bool { return s.State == "ready" || s.State == "failed" })
	if status.State != "failed" || !strings.Contains(status.Detail, "abort") || ServingSlot(dir) != "a" {
		t.Fatalf("status %+v slot %s, want failed by the abort on slot a", status, ServingSlot(dir))
	}
	if i := indexOf(calls(t, log), func(l string) bool { return strings.HasPrefix(l, "run -d") && strings.Contains(l, "-server-b") }); i >= 0 {
		t.Fatal("the new server started after an abort")
	}
}

// A restart of the service (pbh's own update) keeps the server that serves with this configuration: no migration
// before it, no new server, a proxy reload instead of a restart.
func TestServerServiceRestartAdoptsTheServingServer(t *testing.T) {
	log, state := statefulDocker(t)
	dir, c := t.TempDir(), testServerConfig()
	if err := SaveServerConfig(dir, c); err != nil {
		t.Fatal(err)
	}
	servingOldServer(t, state, dir, c)
	owner := installationOwner(dir)
	current := (&serverRuntime{dir: dir, c: c, owner: owner}).spec(LiveServerInputs(dir))
	if err := os.WriteFile(filepath.Join(state, slotContainer(owner, "a")+".run"), []byte(owner+" "+current+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var errors5xx atomic.Int64
	fakeSlots(t, &errors5xx)
	serveUntil(t, dir, func(s ServerStatus) bool { return s.State == "ready" })
	for _, l := range calls(t, log) {
		if strings.HasPrefix(l, "run -d") || strings.HasPrefix(l, "stop") || strings.Contains(l, "--pre-deploy") {
			t.Fatalf("an adopting restart did %q", l)
		}
	}
	if _, err := os.Stat(filepath.Join(state, slotContainer(owner, "a")+".run")); err != nil {
		t.Fatal("a requested stop of the service stopped the serving server")
	}
}

// The probe device's header reaches the new server while it is healthy, else the serving one; everyone else is
// placed 95/5 and kept by a cookie. Without an upgrade there is one upstream and no rule.
func TestServerRouteSendsNextHeaderToTheNewServerAndSharesTheRest(t *testing.T) {
	publishTestReleases(t) // so there are two sites
	c := testServerConfig()
	file := caddyfile(c, serverRoute{Serving: serverSlots["a"], Candidate: serverSlots["b"], Share: 5, Key: "k1"})
	for _, want := range []string{
		"@next header Paperboat-Route next",
		"reverse_proxy 127.0.0.1:8081 127.0.0.1:8080 {\n\t\t\tlb_policy first\n\t\t\thealth_uri /readyz",
		"reverse_proxy 127.0.0.1:8080 127.0.0.1:8081 {\n\t\t\tlb_policy cookie pb_server k1 {\n\t\t\t\tfallback weighted_round_robin 95 5\n\t\t\t}\n\t\t\thealth_uri /readyz",
		"admin " + proxyAdmin,
	} {
		if !strings.Contains(file, want) {
			t.Errorf("Caddyfile lacks %q:\n%s", want, file)
		}
	}
	if strings.Count(file, "@next header") != 2 || strings.Count(file, "stream_close_delay 10m") != 4 {
		t.Errorf("both sites must route the same way:\n%s", file)
	}
	if plain := caddyfile(c, serverRoute{Serving: serverSlots["b"]}); strings.Contains(plain, "@next") || strings.Contains(plain, "lb_policy") || strings.Contains(plain, "8080") {
		t.Errorf("a route without an upgrade:\n%s", plain)
	}
}

func TestEstablishedOnPortCountsOnlyEstablishedConnectionsToThatPort(t *testing.T) {
	table := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1 1 0000000000000000 100 0 0 10 0
   1: 0100007F:1F90 0100007F:D431 01 00000000:00000000 00:00000000 00000000     0        0 2 1 0000000000000000 20 4 30 10 -1
   2: 0100007F:1F91 0100007F:D432 01 00000000:00000000 00:00000000 00000000     0        0 3 1 0000000000000000 20 4 30 10 -1
   3: 0100007F:D431 0100007F:1F90 01 00000000:00000000 00:00000000 00000000     0        0 4 1 0000000000000000 20 4 30 10 -1
`
	if n := establishedOnPort([]byte(table), 8080); n != 1 {
		t.Fatalf("established to 8080 = %d, want 1 (the listener and the client side do not count)", n)
	}
}

func TestUpgradeRequestIsTakenOnceAndValidated(t *testing.T) {
	dir := t.TempDir()
	if r := takeUpgradeRequest(dir); r.Hold != DefaultUpgrade.Hold || len(r.Steps) != len(DefaultUpgrade.Steps) {
		t.Fatalf("without a request: %+v", r)
	}
	if err := WriteUpgradeRequest(dir, UpgradeRequest{Hold: time.Minute, Steps: []int{10, 5}}); err == nil {
		t.Fatal("decreasing steps were accepted")
	}
	if err := WriteUpgradeRequest(dir, UpgradeRequest{Force: true, Hold: time.Minute, Steps: []int{10}}); err != nil {
		t.Fatal(err)
	}
	if r := takeUpgradeRequest(dir); !r.Force || r.Steps[0] != 10 {
		t.Fatalf("stored request: %+v", r)
	}
	if r := takeUpgradeRequest(dir); r.Force {
		t.Fatal("a request was taken twice")
	}
}

// Without room for two servers the old one stops first. It must be the one that serves after every way this can end badly, and the
// post-deployment migrations, which it cannot run beside, must not have run.
func TestShortStopEndsWithAServerThatRuns(t *testing.T) {
	post := func(l string) bool {
		return strings.HasPrefix(l, "run --rm") && strings.HasSuffix(l, "paperboat-server migrate")
	}
	for name, tc := range map[string]struct {
		prepare func(t *testing.T, state, dir string)
		failing int64
		ready   bool
	}{
		"works":            {ready: true},
		"the new one errs": {failing: 1},
		"the switch cannot be written": {prepare: func(t *testing.T, _, dir string) {
			if err := os.MkdirAll(filepath.Join(slotPath(dir), "in the way"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		"pbh died while it was stopped": {prepare: func(t *testing.T, state, dir string) {
			owner := installationOwner(dir)
			old := filepath.Join(state, slotContainer(owner, "a"))
			if err := os.Rename(old+".run", old+".stopped"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(state, slotContainer(owner, "b")+".run"), []byte(owner+" new-spec\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(stoppedPath(dir), []byte("a\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := RemoveUpgradeRequest(dir); err != nil { // the service that died had taken it
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			log, state, dir, _ := upgradeSetup(t, nil)
			if err := WriteUpgradeRequest(dir, UpgradeRequest{Hold: time.Second, Stop: true}); err != nil {
				t.Fatal(err)
			}
			if tc.prepare != nil {
				tc.prepare(t, state, dir)
			}
			var errors5xx atomic.Int64
			errors5xx.Store(tc.failing)
			fakeSlots(t, &errors5xx)
			status := serveUntil(t, dir, func(s ServerStatus) bool { return s.State == "ready" || s.State == "failed" })
			owner, lines := installationOwner(dir), calls(t, log)
			serving, other := "a", "b"
			if tc.ready {
				serving, other = "b", "a"
			}
			if tc.ready != (status.State == "ready") || tc.ready != (indexOf(lines, post) >= 0) {
				t.Fatalf("status %+v, calls %q", status, lines)
			}
			if !fileExists(filepath.Join(state, slotContainer(owner, serving)+".run")) || fileExists(filepath.Join(state, slotContainer(owner, other)+".run")) {
				t.Fatalf("server %s does not run alone: %q", serving, lines)
			}
			if tc.ready && fileExists(stoppedPath(dir)) {
				t.Fatal("the mark of the stopped server is still there")
			}
		})
	}
}
