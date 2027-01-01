//go:build darwin

package machineguard

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/browsertest"
)

// openBrowserIP is an address for documentation (RFC 5737): no PAC rule and no browser takes it for a local one.
const openBrowserIP = "203.0.113.7"

// The real system setting and a real Chrome that has been open for a while: its page goes through the exit node soon after
// that is turned on, and directly after it is turned off.
func TestOpenBrowserFollowsTheExitNode(t *testing.T) {
	uid, _ := strconv.Atoi(os.Getenv("SUDO_UID"))
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Geteuid() != 0 || uid == 0 {
		t.Skip("setting the proxy needs root on a CI machine")
	}
	if out, err := exec.Command("/sbin/ifconfig", "lo0", "alias", openBrowserIP, "netmask", "255.255.255.255").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("/sbin/ifconfig", "lo0", "-alias", openBrowserIP).Run() })
	site := browsertest.NewSite(t, openBrowserIP)
	on := "function FindProxyForURL(url, host) {\n  return 'PROXY " + site.Proxy(t) + "';\n}\n"

	state := t.TempDir()
	if err := os.Chmod(state, 0o700); err != nil {
		t.Fatal(err)
	}
	conn := &pacConn{}
	g := &guardServer{cfg: Config{StateDir: state}, connections: map[controlConn]string{conn: strconv.Itoa(uid)}}
	stop := g.startLeasePAC(t.Context())
	t.Cleanup(func() {
		stop()
		if err := removeLeaseProxy(context.Background(), state); err != nil {
			t.Error(err)
		}
	})
	register := func(body string) {
		t.Helper()
		g.mu.Lock()
		defer g.mu.Unlock()
		if body == on {
			if err := g.armSwitch(strconv.Itoa(uid), nil); err != nil {
				t.Fatal(err)
			}
		}
		if err := g.setLeasePAC(conn, body); err != nil {
			t.Fatal(err)
		}
	}
	register(directPAC)
	site.OpenChrome(t)
	if _, err := site.WaitNext(browsertest.Tick, browsertest.Direct, 3, time.Minute); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Second) // past Chromium's first look at a PAC it knows (8 s); the next is 32 s later
	for _, step := range []struct{ name, body, way, left string }{
		{"on", on, browsertest.Exit, browsertest.Direct},
		{"off", directPAC, browsertest.Direct, browsertest.Exit},
		{"on again", on, browsertest.Exit, browsertest.Direct},
	} {
		downloads, sockets := site.Started(browsertest.Download, step.way), site.Started(browsertest.Socket, step.way)
		register(step.body)
		took, err := site.WaitNext(browsertest.Tick, step.way, site.Started(browsertest.Tick, step.way), 15*time.Second)
		if err != nil {
			t.Fatalf("exit node %s: %v", step.name, err)
		}
		t.Logf("exit node %s: the open page's next request went the new way after %s", step.name, took.Round(10*time.Millisecond))
		time.Sleep(500 * time.Millisecond) // one that was under way
		before := site.Started(browsertest.Tick, step.left)
		time.Sleep(2 * time.Second)
		if late := site.Started(browsertest.Tick, step.left) - before; late != 0 {
			t.Fatalf("exit node %s: %d requests still went the %s way", step.name, late, step.left)
		}
		if step.name != "on" {
			continue // from here on they run through the exit node, whose streams hostd ends; there is none here
		}
		for what, before := range map[string]int{browsertest.Download: downloads, browsertest.Socket: sockets} {
			if _, err := site.WaitNext(what, step.way, before, 15*time.Second); err != nil { // the page starts it once the former has ended
				t.Fatalf("exit node %s: what was open still runs directly: %v", step.name, err)
			}
		}
	}
}
