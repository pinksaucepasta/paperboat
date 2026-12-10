//go:build linux || darwin

package localapi

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/liveconnections"
)

// paperboatd's updater waits while the host child is busy: GET /v1/local/busy names an open managed SSH stream (the
// daemon's own or the worker's) and a file transfer, and is idle otherwise.
func TestLocalAPIBusyReportsSSHStreamsAndFileTransfers(t *testing.T) {
	socket := filepath.Join(localAPITestDir(t), "busy.sock")
	workerSSH, hostTransfers := 0, 0
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(),
		Source:            snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }),
		WorkerOpenSSH:     func(context.Context) (int, error) { return workerSSH, nil },
		HostFileTransfers: func(context.Context) (int, error) { return hostTransfers, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = server.Run(ctx) }()
	waitForSocket(t, socket)
	client, err := NewClient(socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	check := func(want LocalBusy) {
		t.Helper()
		got, err := client.Busy(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("busy = %+v, want %+v", got, want)
		}
	}
	if liveconnections.Current().SSH != 0 {
		t.Skip("another test left a tracked SSH stream open")
	}
	check(LocalBusy{})

	workerSSH = 1
	check(LocalBusy{Busy: true, Reason: BusySSHStream})
	workerSSH = 0

	untrack := liveconnections.TrackSSH()
	check(LocalBusy{Busy: true, Reason: BusySSHStream})
	untrack()

	hostTransfers = 2
	check(LocalBusy{Busy: true, Reason: BusyFileTransfer})
	hostTransfers = 0

	server.transfers().Add(1)
	check(LocalBusy{Busy: true, Reason: BusyFileTransfer})
	server.transfers().Add(-1)
	check(LocalBusy{})
}
