package machineguard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
)

type pacConn struct{ controlConn }

func leasePACPath() string { return strings.TrimPrefix(newLeasePACURL(), leasePACOrigin) }

const userPAC = "function FindProxyForURL(url, host) {\n  return 'PROXY 127.0.0.1:1';\n}\n"

func TestLeasePACIsPerUserAndDirectForOthers(t *testing.T) {
	alice, bob := &pacConn{}, &pacConn{}
	g := &guardServer{connections: map[controlConn]string{alice: "501", bob: "502"}}
	if err := g.setLeasePAC(alice, userPAC); err != nil {
		t.Fatal(err)
	}
	if got := g.leasePACFor(501); got != userPAC {
		t.Fatalf("uid 501 PAC = %q", got)
	}
	if got := g.leasePACFor(502); got != directPAC {
		t.Fatalf("uid 502 without a PAC must get DIRECT, got %q", got)
	}
	if err := g.setLeasePAC(alice, ""); err != nil || g.leasePACFor(501) != directPAC {
		t.Fatalf("empty body must withdraw the PAC: %v", err)
	}
}

func TestLeasePACRejectsInvalidBodies(t *testing.T) {
	g := &guardServer{}
	for _, body := range []string{"not a pac", "FindProxyForURL\x00", strings.Repeat("x", maxLeasePACBody) + "FindProxyForURL"} {
		if err := g.setLeasePAC(&pacConn{}, body); err == nil {
			t.Fatalf("accepted %d byte body", len(body))
		}
	}
}

func TestLeasePACHandlerServesAttributedUserOnly(t *testing.T) {
	conn := &pacConn{}
	g := &guardServer{connections: map[controlConn]string{conn: "501"}}
	if err := g.setLeasePAC(conn, userPAC); err != nil {
		t.Fatal(err)
	}
	get := func(method, path string, uid uint32, ownerErr error) (int, string) {
		h := g.leasePACHandler(func(*http.Request) (uint32, error) { return uid, ownerErr })
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		body, _ := io.ReadAll(rec.Body)
		return rec.Code, string(body)
	}
	if code, body := get("GET", leasePACPath(), 501, nil); code != 200 || body != userPAC {
		t.Fatalf("attributed user: %d %q", code, body)
	}
	if code, body := get("GET", leasePACPath(), 0, errors.New("unattributed")); code != 200 || body != directPAC {
		t.Fatalf("unattributed caller must get DIRECT: %d %q", code, body)
	}
	if code, _ := get("POST", leasePACPath(), 501, nil); code != 404 {
		t.Fatalf("POST: %d", code)
	}
	if code, _ := get("GET", "/other.pac", 501, nil); code != 404 {
		t.Fatalf("another path: %d", code)
	}
}

// refusing is body as it is served while its hostd is away: another user could take that hostd's port.
func refusing(body string) string {
	guard := fmt.Sprintf("127.0.0.1:%d'", LeasePACPort)
	return strings.NewReplacer("127.0.0.1:1'", guard, "127.0.0.1:2'", guard).Replace(body)
}

// A user's PAC outlives a guard restart and a hostd that went away, until that hostd's user withdraws it. Without the
// hostd it sends the browser to the guard, which refuses.
func TestLeasePACIsKeptUntilWithdrawn(t *testing.T) {
	dir := t.TempDir()
	old, next := &pacConn{}, &pacConn{}
	g := &guardServer{cfg: Config{StateDir: dir}, connections: map[controlConn]string{old: "501", next: "501"}}
	if err := g.setLeasePAC(old, userPAC); err != nil {
		t.Fatal(err)
	}
	g.dropLeasePAC(old) // its connection ended
	if got := g.leasePACFor(501); got == userPAC || got != refusing(userPAC) || g.leasePACFor(502) != directPAC {
		t.Fatalf("after hostd went away: %q", got)
	}
	restarted := &guardServer{cfg: Config{StateDir: dir}}
	if got := restarted.leasePACFor(501); got != refusing(userPAC) {
		t.Fatalf("after a guard restart: %q", got)
	}
	// A handover: the new hostd registers, then the old one withdraws.
	newer := strings.Replace(userPAC, ":1'", ":2'", 1)
	if err := errors.Join(g.setLeasePAC(old, userPAC), g.setLeasePAC(next, newer), g.setLeasePAC(old, "")); err != nil {
		t.Fatal(err)
	}
	if got := restarted.leasePACFor(501); got != refusing(newer) {
		t.Fatalf("the hostd that left took its successor's PAC along: %q", got)
	}
	if err := g.setLeasePAC(next, ""); err != nil || restarted.leasePACFor(501) != directPAC {
		t.Fatalf("withdrawn PAC still served: %v", err)
	}
}

// Only a change of what a user is served asks for a new address: hostd registers its PAC again every few seconds, and
// each write makes every browser of the computer read its PAC again.
func TestLeasePACChangeIsAnnouncedOnce(t *testing.T) {
	conn, next := &pacConn{}, &pacConn{}
	g := &guardServer{cfg: Config{StateDir: t.TempDir()}, connections: map[controlConn]string{conn: "501", next: "501"}, pacChanged: make(chan struct{}, 1)}
	other := strings.Replace(userPAC, ":1'", ":2'", 1)
	set := func(name string, conn controlConn, body string, want bool) {
		t.Helper()
		if err := g.setLeasePAC(conn, body); err != nil {
			t.Fatal(err)
		}
		select {
		case <-g.pacChanged:
			if !want {
				t.Fatalf("%s: announced without a change", name)
			}
		default:
			if want {
				t.Fatalf("%s: not announced", name)
			}
		}
	}
	set("first PAC", conn, userPAC, true)
	set("the same again", conn, userPAC, false)
	set("exit node on", conn, other, true)
	set("the next hostd, same PAC", next, other, false)
	set("the old hostd sends an old one", conn, userPAC, false)
	set("the old hostd leaves", conn, "", false)
	g.dropLeasePAC(next) // its connection ended: browsers opened now are refused
	set("hostd is back", next, other, true)
	set("withdrawn", next, "", true)
	set("withdrawn again", next, "", false)
}

// Changes close together are one write, a failed write is repeated, and one the user's own setting refuses is not.
func TestLeasePACAnnouncements(t *testing.T) {
	g := &guardServer{pacChanged: make(chan struct{}, 1)}
	writes := make(chan struct{}, 16)
	results := make(chan error, 16)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.announceLeasePAC(ctx, 20*time.Millisecond, func(context.Context) error { writes <- struct{}{}; return <-results })
	}()
	expect := func(name string, want int) {
		t.Helper()
		for range want {
			select {
			case <-writes:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s: no write", name)
			}
		}
		select {
		case <-writes:
			t.Fatalf("%s: more than %d writes", name, want)
		case <-time.After(200 * time.Millisecond):
		}
	}
	results <- nil
	g.pacChanged <- struct{}{}
	g.pacChanged <- struct{}{} // taken while the first one settles
	expect("two changes", 1)
	results <- errors.New("networksetup failed")
	results <- nil
	g.pacChanged <- struct{}{}
	expect("a failed write", 2)
	results <- privateproxyconfig.ErrConflict
	g.pacChanged <- struct{}{}
	expect("another proxy", 1)
	cancel()
	<-done
}

// Only the PAC of the exit node just turned on switches its readers: not the one before, and not the one after it is off.
func TestAnArmedSwitchIsForOnePAC(t *testing.T) {
	conn := &pacConn{}
	g := &guardServer{connections: map[controlConn]string{conn: "501"}}
	exit := strings.Replace(userPAC, "{", "{ // exit", 1)
	if err := errors.Join(g.setLeasePAC(conn, userPAC), g.armSwitch("501", nil)); err != nil || g.switches["501"].pac != "" {
		t.Fatalf("armed for the PAC before: %+v %v", g.switches, err)
	}
	for range 2 { // hostd registers it again from time to time
		if err := g.setLeasePAC(conn, exit); err != nil || g.switches["501"].pac != exit {
			t.Fatalf("not armed for the exit node's PAC: %+v %v", g.switches, err)
		}
	}
	if err := g.setLeasePAC(conn, userPAC); err != nil || len(g.switches) != 0 {
		t.Fatalf("still armed after the exit node is off: %+v %v", g.switches, err)
	}
	if err := g.armSwitch("501", make([]netip.Prefix, maxKeptNetworks+1)); err == nil {
		t.Fatal("any number of networks is taken")
	}
}
