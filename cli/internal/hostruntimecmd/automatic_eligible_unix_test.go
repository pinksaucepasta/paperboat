//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// The identity server only has to exist for updateEligible to ask it; it never routes a snapshot here.
type eligibleSnapshotSource struct{}

func (eligibleSnapshotSource) Snapshot(context.Context) (localapi.Snapshot, error) {
	return localapi.Snapshot{}, nil
}

// Main 15fc66e584 TestAutomaticUpdateEligibleOnlyForARunningSignedInMachine
// (updated/automatic_eligible_unix_test.go): the automatic updater acts only on a running, enabled,
// signed-in machine (user decision 2026-12-07); a stopped, signed-out, revoked or never-paired, or
// service-disabled machine is left alone. The tip folds main's probe states into paperboatd's
// updateEligible (paperboatd.go:757): host child ready, service not disabled, and the host child's
// identity signed in with a machine ID. There is no degraded/offline-from-server state on that
// identity, so main's ready/degraded/offline true cases are the one true case here: a ready host
// child reporting a signed-in machine.
func TestAutomaticUpdateEligibleOnlyForARunningSignedInMachine(t *testing.T) {
	t.Setenv(localtestroot.EnvName, shorttemp.Dir(t))
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(statedir.WorkSocket()), 0o700); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	identity := localapi.LocalIdentity{MachineID: "machine-1", SignedIn: true}
	var identityErr error
	asked, disabled := 0, false
	d := newPaperboatd(&fakePlatform{root: true},
		statedir.Install{LoginUser: "alice", UID: os.Geteuid(), GID: os.Getegid(), Home: "/home/alice"}, io.Discard, io.Discard)
	d.serviceDisabled = func(context.Context) bool { mu.Lock(); defer mu.Unlock(); return disabled }
	host := newFakeHost()
	close(host.ready)
	d.host = host

	listening := make(chan struct{})
	server, err := localapi.NewServer(localapi.ServerConfig{
		SocketPath: statedir.WorkSocket(), OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Timeout: time.Second,
		Source: eligibleSnapshotSource{},
		Identity: func(context.Context) (localapi.LocalIdentity, error) {
			mu.Lock()
			defer mu.Unlock()
			asked++
			return identity, identityErr
		},
		Listening: func() { close(listening) },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-listening:
	case runErr := <-done:
		t.Fatalf("identity server stopped: %v", runErr)
	case <-time.After(5 * time.Second):
		t.Fatal("identity server did not listen")
	}

	set := func(id localapi.LocalIdentity, idErr error, dis bool) {
		mu.Lock()
		identity, identityErr, disabled = id, idErr, dis
		mu.Unlock()
	}
	check := func(name string, want bool) {
		t.Helper()
		if got := d.updateEligible(context.Background()); got != want {
			t.Errorf("%s: eligible=%v, want %v", name, got, want)
		}
	}

	check("ready, enabled, signed-in machine", true)

	set(localapi.LocalIdentity{MachineID: "machine-1"}, nil, false) // signed out or revoked
	check("signed out", false)
	set(localapi.LocalIdentity{SignedIn: true}, nil, false) // never paired: no machine ID yet
	check("signed in without a machine ID", false)
	set(localapi.LocalIdentity{}, errors.New("no state"), false)
	check("identity unavailable", false)

	set(localapi.LocalIdentity{MachineID: "machine-1", SignedIn: true}, nil, true)
	mu.Lock()
	before := asked
	mu.Unlock()
	check("service disabled by the owner", false)
	mu.Lock()
	if asked != before {
		t.Errorf("service disabled: host child asked %d times, want 0", asked-before)
	}
	mu.Unlock()

	set(localapi.LocalIdentity{MachineID: "machine-1", SignedIn: true}, nil, false)
	d.mu.Lock()
	d.host = nil
	d.mu.Unlock()
	check("no running host child", false)
	d.mu.Lock()
	d.host = newFakeHost() // present but its ready line never came
	d.mu.Unlock()
	check("host child not ready", false)
}
