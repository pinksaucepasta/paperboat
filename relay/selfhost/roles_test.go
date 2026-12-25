package selfhost

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Turning a role off stops only what changes: the edge is gone before the relay starts again with public 443, and turning it
// on again hands 443 back. The same answer twice changes nothing.
func TestRolesStartAndStopComponents(t *testing.T) {
	dir, _, _, server := testInstallation(t, true)
	server.Close()
	if changed, err := SetRoles(dir, false, true); err != nil || changed {
		t.Fatalf("roles before the claim: changed %v, %v", changed, err)
	}
	s, err := load(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Config.Listen = "127.0.0.1:0" // Serve binds it; nothing here dials it
	claim := testClaim(true)
	s.Claim = &claim
	if err := applyClaim(t.Context(), dir, &s); err != nil {
		t.Fatal(err)
	}
	events := filepath.Join(t.TempDir(), "events")
	script := filepath.Join(t.TempDir(), "component.sh")
	if err := os.WriteFile(script, []byte(`echo "start $1" >> "`+events+`"
sleep 60 &
child=$!
trap 'kill "$child"; echo "stop $1" >> "`+events+`"; exit 0' TERM INT
wait "$child"
`), 0600); err != nil {
		t.Fatal(err)
	}
	read := func() []string {
		data, _ := os.ReadFile(events)
		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}
	expect := func(after int, want ...string) int {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for len(read()) < after+len(want) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if got := read()[min(after, len(read())):]; !slices.Equal(got, want) {
			t.Fatalf("components did %q, want %q", got, want)
		}
		return after + len(want)
	}
	relayArgs := func() string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "relay", "runtime.args"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	ctx, cancel := context.WithCancel(t.Context())
	roles, done := make(chan struct{}), make(chan error, 1)
	var output bytes.Buffer
	go func() { done <- RunWithLauncher(ctx, dir, shellRuntimeLauncher{script}, &output, roles, nil) }()
	set := func(tunnels, relay bool) {
		t.Helper()
		if changed, err := SetRoles(dir, tunnels, relay); err != nil || !changed {
			t.Fatalf("SetRoles(%v, %v): changed %v, %v", tunnels, relay, changed, err)
		}
		roles <- struct{}{}
	}
	deadline := time.Now().Add(10 * time.Second)
	for len(read()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := read(); len(got) != 2 || !slices.Contains(got, "start relay") || !slices.Contains(got, "start tunnel") {
		t.Fatalf("first start: %q", got)
	}
	if args := relayArgs(); !strings.Contains(args, "-tunnel-listen") || strings.Contains(args, "-public-wss-listen") {
		t.Fatalf("relay beside an edge: %s", args)
	}

	set(false, true)
	deadline = time.Now().Add(10 * time.Second)
	for len(read()) < 5 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := read(); len(got) != 5 || got[4] != "start relay" || !slices.Contains(got[2:4], "stop tunnel") {
		t.Fatalf("tunnels off: %q, want the edge gone before the relay starts", got)
	}
	if args := relayArgs(); strings.Contains(args, "-tunnel-listen") || !strings.Contains(args, `"[::]:443"`) && !strings.Contains(args, `"127.0.0.1:443"`) {
		t.Fatalf("relay without an edge does not take public 443: %s", args)
	}
	if dirs, err := ComponentDirectories(dir); err != nil || len(dirs) != 1 || filepath.Base(dirs[0]) != "relay" {
		t.Fatalf("running components: %v, %v", dirs, err)
	}
	if changed, err := SetRoles(dir, false, true); err != nil || changed {
		t.Fatalf("the same roles again: changed %v, %v", changed, err)
	}

	set(false, false)
	expect(5, "stop relay")
	set(true, false)
	expect(6, "start tunnel")
	set(true, true)
	expect(7, "start relay") // the edge keeps running

	// A renewed usage key restarts the edge and leaves the relay alone; the claim repeated with it is the same claim.
	if err := PrepareUsageKey(dir); err != nil {
		t.Fatal(err)
	}
	id, next, err := UsageKey(dir)
	if err != nil || id != "usage-native" || next == "" {
		t.Fatalf("prepared key: %q %q, %v", id, next, err)
	}
	if err := UseUsageKey(dir, "usage-2", "another key"); err == nil {
		t.Fatal("an answer for another key was taken")
	}
	if err := UseUsageKey(dir, "usage-2", next); err != nil {
		t.Fatal(err)
	}
	roles <- struct{}{}
	expect(8, "stop tunnel", "start tunnel")
	if s, err = load(dir); err != nil {
		t.Fatal(err)
	}
	claim.Components[1].UsageKeyID = "usage-2"
	if public, err := usagePublicKey(s.UsagePrivateKey); err != nil || public != next || s.NextUsagePrivateKey != "" || s.ClaimHash != claimHash(claim) {
		t.Fatalf("the state kept the old key: %v", err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
