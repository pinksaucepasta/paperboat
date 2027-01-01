//go:build darwin || linux

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/fsnotify/fsnotify"
	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
)

func signalled(t *testing.T, signals <-chan struct{}, within time.Duration) bool {
	t.Helper()
	select {
	case _, open := <-signals:
		return open
	case <-time.After(within):
		return false
	}
}

// Regenerating the keys (one file after another, each within the quiet period) is one signal, quiet after the last change;
// files that are not host public keys signal nothing. On the test's own clock: a runner that stalls between two writes
// makes two bursts of one.
func TestHostKeyWatchSignalsOncePerBurstOfKeyChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		events, signals := make(chan fsnotify.Event), make(chan struct{}, 1)
		go signalKeyBursts(ctx, "/keys", sshHostKeyQuiet, events, nil, signals)
		defer cancel()
		change := func(name string, op fsnotify.Op) { events <- fsnotify.Event{Name: "/keys/" + name, Op: op} }
		change("sshd_config", fsnotify.Write)
		change("ssh_host_rsa_key", fsnotify.Write)
		if signalled(t, signals, time.Hour) {
			t.Fatal("a file that is not a host public key signalled")
		}
		for range 2 {
			for _, name := range []string{"ssh_host_rsa_key.pub", "ssh_host_ecdsa_key.pub", "ssh_host_ed25519_key.pub"} {
				time.Sleep(sshHostKeyQuiet - time.Millisecond)
				change(name, fsnotify.Remove)
				change(name, fsnotify.Create)
			}
			last := time.Now()
			if !signalled(t, signals, time.Hour) || time.Since(last) != sshHostKeyQuiet {
				t.Fatalf("the burst signalled %v after its last change, want %v", time.Since(last), sshHostKeyQuiet)
			}
			if signalled(t, signals, time.Hour) {
				t.Fatal("one burst signalled twice")
			}
		}
	})
}

// On the real file system: a key file written and one removed each signal.
func TestHostKeyWatchSeesWrittenAndRemovedKeys(t *testing.T) {
	key := filepath.Join(t.TempDir(), "ssh_host_ed25519_key.pub")
	for _, change := range []func() error{
		func() error { return os.WriteFile(key, []byte("key"), 0o644) },
		func() error { return os.Remove(key) },
	} {
		signals, err := watchHostKeyFiles(t.Context(), filepath.Dir(key), 10*time.Millisecond) // a new one: no signal of the change before
		if err != nil {
			t.Fatal(err)
		}
		if err := change(); err != nil {
			t.Fatal(err)
		}
		if !signalled(t, signals, 10*time.Second) {
			t.Fatal("a changed key did not signal")
		}
	}
}

// A directory that cannot be watched is an error (the reconciler then polls); the watch ending closes the channel.
func TestHostKeyWatchFailsOnAMissingDirectoryAndClosesWhenItEnds(t *testing.T) {
	if _, err := watchHostKeyFiles(t.Context(), filepath.Join(t.TempDir(), "missing"), time.Second); err == nil {
		t.Fatal("a missing directory was watched")
	}
	ctx, cancel := context.WithCancel(t.Context())
	signals, err := watchHostKeyFiles(ctx, t.TempDir(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case _, open := <-signals:
		if open {
			t.Fatal("a signal came with no change")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the channel stayed open after the context ended")
	}
}

// With a watch open the host reads the key files only when the watch signals: a regenerated set is accepted by
// the server at the signal although the interval is an hour, and the idle host does not read at every wake-up.
func TestChangedHostKeysAreReportedAtTheWatchSignal(t *testing.T) {
	hub, err := machineevents.NewWithWaiter(func(ctx context.Context, known map[machineevents.Topic]int64) (map[machineevents.Topic]int64, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	events := hub.Subscribe(machineevents.TopicMachineAccess)
	if err := hub.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer hub.Shutdown(context.Background())
	key := managedSSHTestPublicKey(t)
	client := &rotatingManagedSSHClient{keys: [][]string{{key}}}
	var mu sync.Mutex
	onDisk := []string{"ssh-ed25519 AAAA original"}
	reads := 0
	read := func() ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		return onDisk, nil
	}
	changes := make(chan struct{}, 1)
	service := &managedSSHKeyReconciler{caSets: testManagedSSHCASets(t), client: client, identity: &refreshingManagedSSHIdentity{}, registration: runtimeidentity.Registration{MachineID: "machine_1", InstallationGeneration: 4}, workerGeneration: 9, publicKeys: onDisk, readPublicKeys: read, watchHostKeys: func(context.Context) (<-chan struct{}, error) { return changes, nil }, home: managedSSHRuntimeTestHome(t), ownerUID: uint32(os.Getuid()), interval: 20 * time.Millisecond, timeout: time.Second, events: events}
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer service.Shutdown(context.Background())
	time.Sleep(200 * time.Millisecond) // ten wake-ups
	mu.Lock()
	idleReads := reads
	onDisk = []string{"ssh-ed25519 BBBB regenerated"}
	mu.Unlock()
	if idleReads != 0 {
		t.Fatalf("the idle host read the key files %d times with a watch open", idleReads)
	}
	changes <- struct{}{}
	deadline := time.Now().Add(2 * time.Second)
	for {
		client.mu.Lock()
		got := false
		for _, keys := range client.observed {
			got = got || keys == "ssh-ed25519 BBBB regenerated"
		}
		client.mu.Unlock()
		if got {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the regenerated host keys were not reported at the watch signal")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
