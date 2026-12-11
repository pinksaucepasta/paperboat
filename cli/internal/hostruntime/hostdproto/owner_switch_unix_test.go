//go:build linux || darwin

package hostdproto

import (
	"context"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestOwnerStopAndStartFlipThePersistedFlagOnceAndSignalAfterTheAnswer(t *testing.T) {
	config := testSocketConfig(t)
	path := filepath.Join(t.TempDir(), OwnerStoppedFile)
	changed := make(chan struct{}, 4)
	config.Owner = &OwnerSwitch{Path: path, Changed: func() { changed <- struct{}{} }}
	_, cancel, done := startSocketServer(t, config)
	defer stopSocketServer(t, cancel, done)
	client := testSocketClient(t, config)
	ctx := context.Background()

	if stopped, err := controlOwner(ctx, client, OwnerState); err != nil || stopped {
		t.Fatalf("fresh state = %v, %v; want serving", stopped, err)
	}
	// The serving hostd answers "serving" until it exits; the flag is what the restarted hostd reads.
	if stopped, err := controlOwner(ctx, client, OwnerStop); err != nil || stopped || !OwnerStoppedAt(path) {
		t.Fatalf("stop = %v, %v (flag %v)", stopped, err, OwnerStoppedAt(path))
	}
	expectChanged(t, changed)
	if _, err := controlOwner(ctx, client, OwnerStop); err != nil {
		t.Fatal(err)
	}
	expectNoChange(t, changed) // repeated stop: hostd must not restart again
	if stopped, err := controlOwner(ctx, client, OwnerStart); err != nil || stopped || OwnerStoppedAt(path) {
		t.Fatalf("start = %v, %v (flag %v)", stopped, err, OwnerStoppedAt(path))
	}
	expectChanged(t, changed)
}

func TestParkedHostdReportsStoppedUntilItExitsAndServingHostdServing(t *testing.T) {
	serving := &OwnerSwitch{Path: filepath.Join(t.TempDir(), OwnerStoppedFile)}
	if response, _, err := answerOwner(WorkerControlRequest{Operation: OwnerStop}, serving); err != nil || *response.(*WorkerControlResponse).OwnerStopped {
		t.Fatalf("serving hostd after owner_stop: %v, %v; a status read before it exits must not say stopped", response, err)
	}
	path := filepath.Join(t.TempDir(), OwnerStoppedFile)
	owner := &OwnerSwitch{Path: path, Parked: true}
	if _, err := owner.set(true); err != nil {
		t.Fatal(err)
	}
	response, after, err := answerOwner(WorkerControlRequest{Operation: OwnerStart}, owner)
	if err != nil || after != nil {
		t.Fatal(err)
	}
	if OwnerStoppedAt(path) || !*response.(*WorkerControlResponse).OwnerStopped {
		t.Fatal("parked hostd must clear the flag but keep reporting stopped until the serving hostd answers")
	}
}

func TestAnotherLocalUserCannotStopOrStartTheMachine(t *testing.T) {
	config := testSocketConfig(t)
	path := filepath.Join(t.TempDir(), OwnerStoppedFile)
	config.Owner = &OwnerSwitch{Path: path, Changed: func() { t.Error("another user's request changed the owner state") }}
	config.peerUID = func(*net.UnixConn) (int, error) { return config.UID + 1, nil }
	_, cancel, done := startSocketServer(t, config)
	defer stopSocketServer(t, cancel, done)
	client := testSocketClient(t, config)
	if _, err := controlOwner(context.Background(), client, OwnerStop); err == nil {
		t.Fatal("another user's owner_stop succeeded")
	}
	if OwnerStoppedAt(path) {
		t.Fatal("another user's owner_stop set the flag")
	}
	if _, err := owner(config).set(true); err != nil {
		t.Fatal(err)
	}
	if _, err := controlOwner(context.Background(), client, OwnerStart); err == nil || !OwnerStoppedAt(path) {
		t.Fatalf("another user's owner_start: err=%v, still stopped=%v", err, OwnerStoppedAt(path))
	}
}

func TestOwnerOperationsWithoutTheInstallationTokenAreRefused(t *testing.T) {
	config := testSocketConfig(t)
	path := filepath.Join(t.TempDir(), OwnerStoppedFile)
	config.Owner = &OwnerSwitch{Path: path}
	_, cancel, done := startSocketServer(t, config)
	defer stopSocketServer(t, cancel, done)
	wrong := append([]byte(nil), config.Token...)
	wrong[0] ^= 0xff
	client, err := NewClient(config.SocketPath, wrong, time.Second, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := controlOwner(context.Background(), client, OwnerStop); err == nil || OwnerStoppedAt(path) {
		t.Fatalf("owner_stop with a wrong token: err=%v flag=%v", err, OwnerStoppedAt(path))
	}
}

func owner(config SocketConfig) *OwnerSwitch { return config.Owner }

func expectChanged(t *testing.T, changed <-chan struct{}) {
	t.Helper()
	select {
	case <-changed:
	case <-time.After(2 * time.Second):
		t.Fatal("owner change was not signalled")
	}
}

func expectNoChange(t *testing.T, changed <-chan struct{}) {
	t.Helper()
	select {
	case <-changed:
		t.Fatal("unchanged owner state signalled a restart")
	case <-time.After(50 * time.Millisecond):
	}
}

// controlOwner is the test-side client for owner operations over the live ControlWorker path.
func controlOwner(ctx context.Context, client WorkerControlClient, operation string) (bool, error) {
	if !isOwnerOperation(operation) {
		return false, ErrInvalidFrame
	}
	response, err := ControlWorker(ctx, client, WorkerControlRequest{Operation: operation})
	if err != nil {
		return false, err
	}
	if response.OwnerStopped == nil {
		return false, ErrInvalidFrame
	}
	return *response.OwnerStopped, nil
}
