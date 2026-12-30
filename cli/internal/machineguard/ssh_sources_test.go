//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type testSSHSocket struct {
	net.Listener
	closed *[]string
	name   string
}

func (s testSSHSocket) Close() error { *s.closed = append(*s.closed, s.name); return nil }

// Each managed SSH connection has one rule for exactly its held port, which goes before the guard lets the port go, also
// when the bridge disappears; nobody ends another connection's, and nothing outside the pool is accepted.
func TestSSHSourceRulesNameOnlyHeldPorts(t *testing.T) {
	var log, closed []string
	var refuse error
	next := 50000
	previousBind, previousApply, previousPolicy, previousRules := bindSSHSource, applySSHSources, policyIntact, applyPolicy
	t.Cleanup(func() {
		bindSSHSource, applySSHSources, policyIntact, applyPolicy = previousBind, previousApply, previousPolicy, previousRules
	})
	policyIntact = func(context.Context, Config, []*guardedLease) (bool, error) { return true, nil }
	bindSSHSource = func() (net.Listener, int, error) {
		next++
		return testSSHSocket{closed: &closed, name: fmt.Sprint(next)}, next, nil
	}
	applySSHSources = func(_ context.Context, rules string) error {
		if refuse != nil {
			return refuse
		}
		log = append(log, fmt.Sprintf("%s|closed %v", strings.TrimSpace(rules), closed))
		return nil
	}
	alice, bob := &pacConn{}, &pacConn{}
	g := &guardServer{failures: make(chan error, 1)}
	var err error
	if g.persisted, err = json.Marshal(g.reserved); err != nil { // nothing to write: Windows refuses an unprivileged state directory
		t.Fatal(err)
	}
	open := func(conn controlConn, address string, port int) error {
		_, err := g.handle(t.Context(), conn, "501", request{Operation: "ssh_source", IP: address, Port: port})
		return err
	}
	last := func(want string) {
		t.Helper()
		if len(log) == 0 || log[len(log)-1] != want {
			t.Fatalf("rules %q, want last %q", log, want)
		}
	}
	for _, address := range []string{"127.0.0.1", "127.0.64.200", "127.0.3.201", "127.100.0.4", "192.0.2.1", ""} {
		if open(alice, address, 22) == nil {
			t.Fatalf("source %q was accepted", address)
		}
	}
	if open(alice, "127.0.3.200", 0) == nil || open(alice, "127.0.3.200", 65536) == nil || len(log) != 0 {
		t.Fatalf("an invalid port was accepted, or changed the rules: %q", log)
	}
	if err := errors.Join(open(alice, "127.0.3.200", 22), open(bob, "127.0.9.200", 2222)); err != nil {
		t.Fatal(err)
	}
	const first = "nat on lo0 inet proto tcp from 127.0.0.1 port 50001 to 127.0.0.1 port 22 -> 127.0.3.200"
	const second = "nat on lo0 inet proto tcp from 127.0.0.1 port 50002 to 127.0.0.1 port 2222 -> 127.0.9.200"
	last(first + "\n" + second + "|closed []")
	release := func(conn controlConn, port int) {
		if _, err := g.handle(t.Context(), conn, "501", request{Operation: "ssh_source_release", Port: port}); err != nil {
			t.Fatal(err)
		}
	}
	release(alice, 50002)
	if len(g.sshSources) != 2 {
		t.Fatal("a connection ended another's source")
	}
	release(alice, 50001)
	last(second + "|closed []") // the rule went while the port was still held
	g.withdraw(t.Context(), bob)
	last("|closed [50001]")
	if len(closed) != 2 || len(g.sshSources) != 0 {
		t.Fatalf("closed %v, left %d", closed, len(g.sshSources))
	}

	// pfctl fails when a rule is added, or removed: PF may have the rule all the same, so the port stays the guard's until
	// the rules were loaded again, which the next policy check does.
	refuse, closed = errors.New("pfctl failed"), nil
	if err := open(alice, "127.0.3.200", 22); !errors.Is(err, refuse) {
		t.Fatalf("failed rule: %v", err)
	}
	held := func(step string, sources int, pending bool, rules string) {
		t.Helper()
		if len(closed) != 0 || len(g.sshSources) != sources || g.policyPending != pending || g.policyConfig().sshRules != rules {
			t.Fatalf("%s: closed %v, %d sources, pending %v, wants rules %q", step, closed, len(g.sshSources), g.policyPending, g.policyConfig().sshRules)
		}
	}
	held("a failed add", 1, true, "")
	var applied []string
	refuse, applyPolicy = nil, func(_ context.Context, cfg Config, _ []*guardedLease) error {
		applied = append(applied, cfg.sshRules)
		return refuse
	}
	if err := g.ensurePolicy(t.Context()); err != nil || !slices.Equal(applied, []string{""}) || len(closed) != 1 || len(g.sshSources) != 0 {
		t.Fatalf("policy check: %v, rules %q, closed %v, left %d", err, applied, closed, len(g.sshSources))
	}
	if err := open(alice, "127.0.3.200", 22); err != nil {
		t.Fatal(err)
	}
	refuse, closed = errors.New("pfctl failed"), nil
	g.withdraw(t.Context(), alice)
	held("a failed removal", 1, true, "")
	refuse = nil
	if err := g.ensurePolicy(t.Context()); err != nil || len(closed) != 1 || len(g.sshSources) != 0 {
		t.Fatalf("policy check: %v, closed %v, left %d", err, closed, len(g.sshSources))
	}
	// A guard that stops loads no managed SSH rule, whatever its bridge still has open.
	if err := open(alice, "127.0.3.200", 22); err != nil {
		t.Fatal(err)
	}
	applied, closed = nil, nil
	if err := g.closeOwned(); err != nil || !slices.Equal(applied, []string{""}) || len(closed) != 1 || len(g.sshSources) != 0 {
		t.Fatalf("stop: %v, rules %q, closed %v, left %d", err, applied, closed, len(g.sshSources))
	}
	if open(alice, "127.0.3.200", 22) == nil || len(g.sshSources) != 0 {
		t.Fatal("a guard that stops gave a source")
	}
	g.closing = false

	for port := range maxHostSSHSources {
		g.sshSources[port+1] = &sshSource{uid: strconv.Itoa(502 + port/maxUserSSHSources)}
	}
	if err := open(alice, "127.0.3.200", 22); !errors.Is(err, ErrListenerRefused) || !strings.Contains(err.Error(), "this computer already has") {
		t.Fatalf("above the computer's limit: %v", err)
	}
	clear(g.sshSources)
	for port := range maxUserSSHSources {
		g.sshSources[port+1] = &sshSource{uid: "501"}
	}
	if err := open(alice, "127.0.3.200", 22); !errors.Is(err, ErrListenerRefused) || !strings.Contains(err.Error(), "could not open a managed SSH connection") {
		t.Fatalf("above the limit: %v", err)
	}
}

// Where the guard gives no sources (Linux, Windows) a request ends before it touches the policy or the journal.
func TestSSHSourceIsRefusedBeforeAnyWork(t *testing.T) {
	previousBind, previousPolicy := bindSSHSource, policyIntact
	t.Cleanup(func() { bindSSHSource, policyIntact = previousBind, previousPolicy })
	refuse := errors.New("no sources here")
	bindSSHSource = func() (net.Listener, int, error) { return nil, 0, refuse }
	policyIntact = func(context.Context, Config, []*guardedLease) (bool, error) {
		t.Error("the policy was checked")
		return true, nil
	}
	g := &guardServer{cfg: Config{StateDir: filepath.Join(t.TempDir(), "missing")}}
	if _, err := g.handle(t.Context(), &pacConn{}, "501", request{Operation: "ssh_source", IP: "127.0.3.200", Port: 22}); !errors.Is(err, refuse) {
		t.Fatalf("got %v", err)
	}
}
