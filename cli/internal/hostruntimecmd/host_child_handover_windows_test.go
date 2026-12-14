//go:build windows

package hostruntimecmd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
)

// L15: a Windows hostd generation records its random handover pipe and token for the next host child, which reads
// them back; a damaged record is refused (the next generation then starts fresh).
func TestWindowsHandoverRecord(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := readWindowsHandover(dir); err == nil {
		t.Fatal("no record: want an error")
	}
	pipe := testWindowsPipe(t) + ".handover"
	token, err := writeWindowsHandover(dir, pipe)
	if err != nil {
		t.Fatal(err)
	}
	gotPipe, gotToken, err := readWindowsHandover(dir)
	if err != nil || gotPipe != pipe || hex.EncodeToString(gotToken) != hex.EncodeToString(token) {
		t.Fatalf("read back %q %x %v; want %q %x", gotPipe, gotToken, err, pipe, token)
	}
	for _, damaged := range []string{"", pipe, pipe + "\nzz\n", `\\.\pipe\other` + "\n" + hex.EncodeToString(token) + "\n"} {
		if err := os.WriteFile(filepath.Join(dir, windowsHandoverFile), []byte(damaged), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := readWindowsHandover(dir); err == nil {
			t.Fatalf("damaged record %q accepted", damaged)
		}
	}
}

// A draining generation keeps draining while the record still names its own pipe (the successor has not recorded
// its own yet) or a pipe that is served, and stops once the successor's pipe is gone (paperboatd stopped it).
func TestWindowsDrainingGenerationWatchesItsSuccessor(t *testing.T) {
	defer func(poll time.Duration) { successorPoll = poll }(successorPoll)
	successorPoll = 20 * time.Millisecond
	dir := t.TempDir()
	own := testWindowsPipe(t) + ".handover"
	if _, err := writeWindowsHandover(dir, own); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gone := make(chan struct{})
	go watchWindowsSuccessor(ctx, dir, own, func() { close(gone) })
	select {
	case <-gone:
		t.Fatal("stopped while the record named this generation's own pipe")
	case <-time.After(200 * time.Millisecond):
	}
	successor := testWindowsPipe(t) + ".handover"
	listener, err := winio.ListenPipe(successor, nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			_ = connection.Close()
		}
	}()
	if _, err := writeWindowsHandover(dir, successor); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gone:
		t.Fatal("stopped while the successor served")
	case <-time.After(300 * time.Millisecond):
	}
	_ = listener.Close()
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Fatal("kept draining after the successor's pipe was gone")
	}
}

func testWindowsPipe(t *testing.T) string {
	t.Helper()
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	return `\\.\pipe\paperboat-hostd-test-` + hex.EncodeToString(suffix[:])
}
