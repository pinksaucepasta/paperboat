//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// A computer has exactly the managed SSH source addresses its connections ask for: nothing outside the pool, an address
// two connections share until both are gone, and after a failed request what was there before.
func TestSSHSourcesFollowTheConnectionsThatNeedThem(t *testing.T) {
	var applied [][]string
	var refuse error
	previous := applySSHSources
	t.Cleanup(func() { applySSHSources = previous })
	applySSHSources = func(_ context.Context, _ Config, sources map[string]bool) error {
		if refuse != nil {
			return refuse
		}
		applied = append(applied, slices.Sorted(maps.Keys(sources)))
		return nil
	}
	alice, bob := &pacConn{}, &pacConn{}
	g := &guardServer{connections: map[controlConn]string{alice: "501", bob: "502"}, failures: make(chan error, 1)}
	ask := func(conn controlConn, addresses ...string) error {
		_, err := g.handle(t.Context(), conn, g.connections[conn], request{Operation: "ssh_sources", Sources: addresses})
		return err
	}
	expect := func(step string, want ...string) {
		t.Helper()
		if len(applied) != 1 || !slices.Equal(applied[0], want) {
			t.Fatalf("%s: applied %q, want %q once", step, applied, want)
		}
		applied = nil
	}
	const first, second = "127.0.3.200", "127.0.9.200"
	for _, foreign := range []string{"127.0.0.1", "127.0.64.200", "127.0.3.201", "127.100.0.4", "192.0.2.1", ""} {
		if ask(alice, first, foreign) == nil {
			t.Fatalf("%q was accepted", foreign)
		}
	}
	if ask(alice, slices.Repeat([]string{first}, len(wire.LoopbackSources())+1)...) == nil {
		t.Fatal("a request longer than the pool was accepted")
	}
	if applied != nil {
		t.Fatalf("a refused request changed the addresses: %q", applied)
	}
	if err := ask(alice, first); err != nil {
		t.Fatal(err)
	}
	expect("alice", first)
	if err := ask(bob, first, second); err != nil {
		t.Fatal(err)
	}
	expect("bob too", first, second)
	refuse = errors.New("ifconfig failed")
	if err := ask(alice, first, "127.0.5.200"); !errors.Is(err, refuse) {
		t.Fatalf("failed add: %v", err)
	}
	refuse = nil
	g.withdraw(t.Context(), bob)
	expect("bob gone", first)
	g.withdraw(t.Context(), alice)
	expect("both gone")
	g.withdraw(t.Context(), &pacConn{})
	if applied != nil {
		t.Fatalf("a connection without sources changed them: %q", applied)
	}
}
