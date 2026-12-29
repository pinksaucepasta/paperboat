//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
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
	previousBind, previousApply, previousPolicy := bindSSHSource, applySSHSources, policyIntact
	t.Cleanup(func() { bindSSHSource, applySSHSources, policyIntact = previousBind, previousApply, previousPolicy })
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
	refuse = errors.New("pfctl failed")
	if err := open(alice, "127.0.3.200", 22); !errors.Is(err, refuse) || len(g.sshSources) != 2 || len(closed) != 1 {
		t.Fatalf("failed rule: %v, %d sources, closed %v", err, len(g.sshSources), closed)
	}
	refuse, closed = nil, nil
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
	for port := range maxUserSSHSources {
		if g.sshSources == nil {
			g.sshSources = map[int]*sshSource{}
		}
		g.sshSources[port+1] = &sshSource{uid: "501"}
	}
	if err := open(alice, "127.0.3.200", 22); !errors.Is(err, ErrListenerRefused) || !strings.Contains(err.Error(), "could not open a managed SSH connection") {
		t.Fatalf("above the limit: %v", err)
	}
}
