//go:build !windows

package mobile

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
)

// fakeHolder is the machine holding a delivery: it serves its pending files once and records receipts.
type fakeHolder struct {
	mu       sync.Mutex
	files    map[string][]byte
	pending  []filetransfer.Manifest
	receipts map[string]string
}

func (h *fakeHolder) Pending(ctx context.Context, _ string, _ int) ([]filetransfer.Manifest, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.pending
	h.pending = nil
	if len(out) == 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return out, nil
}

func (h *fakeHolder) Content(_ context.Context, m filetransfer.Manifest, offset int64) (*http.Response, error) {
	h.mu.Lock()
	data := h.files[m.TransferID][offset:]
	h.mu.Unlock()
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data))}, nil
}

func (h *fakeHolder) Receipt(_ context.Context, id, code, _ string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.receipts[id] = code
	return nil
}

func TestCollectionSavesIntoTheInboxReportsEachFileAndEnds(t *testing.T) {
	c, p := sendCore(t)
	holder := &fakeHolder{files: map[string][]byte{}, receipts: map[string]string{}}
	for _, f := range []struct{ name, data string }{{"photo.jpg", "jpeg bytes"}, {"notes.txt", "hello"}} {
		id := "transfer_" + uuid.NewString()
		digest := sha256.Sum256([]byte(f.data))
		holder.files[id] = []byte(f.data)
		holder.pending = append(holder.pending, filetransfer.Manifest{TransferID: id, BatchID: "fb_1", SourceMachineID: "mch_1", DestinationMachineID: "cli_phone", InitiatingUserID: "usr_1", SessionID: "delivery_1", Basename: f.name, Size: int64(len(f.data)), SHA256: hex.EncodeToString(digest[:]), State: "pending"})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	runCtx, stopRun := context.WithCancel(ctx)
	counted := &collection{Client: holder, core: c, machineID: "mch_1", want: 2, finished: stopRun, names: map[string]filetransfer.Manifest{}}
	in, err := inbox.New(inbox.Config{Client: counted, MachineID: "cli_phone", SessionID: "delivery_1", Path: c.inboxDir(), PollSeconds: 1})
	if err != nil {
		t.Fatal(err)
	}
	_ = in.Run(runCtx)
	if ctx.Err() != nil || !counted.complete() {
		t.Fatal("the run did not end after every file of the delivery had a receipt")
	}
	for _, name := range []string{"photo.jpg", "notes.txt"} {
		if _, err := os.Stat(filepath.Join(c.inboxDir(), name)); err != nil {
			t.Fatalf("%s not in the Inbox: %v", name, err)
		}
	}
	for id, code := range holder.receipts {
		if code != "stored" {
			t.Fatalf("receipt %s = %s", id, code)
		}
	}
	listed, err := c.inboxList(nil)
	if err != nil || len(listed.(map[string]any)["files"].([]map[string]any)) != 2 {
		t.Fatalf("inbox.list = %v, %v; want the two files and no temp or journal files", listed, err)
	}
	done, inboxEvents := 0, 0
	for len(p.events) > 0 {
		event := <-p.events
		switch {
		case event["type"] == "transfer" && event["state"] == "done" && event["incoming"] == true && event["machineId"] == "mch_1":
			done++
		case event["type"] == "inbox":
			inboxEvents++
		}
	}
	if done != 2 || inboxEvents != 2 {
		t.Fatalf("events: %d done, %d inbox; want 2 and 2", done, inboxEvents)
	}
}

func TestReceiverStopWaitsAndIsNilSafe(t *testing.T) {
	var none *receiver
	none.stop()
	if none.busy() {
		t.Fatal("a missing receiver is busy")
	}
	r := &receiver{done: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go func() { <-ctx.Done(); close(r.done) }()
	r.stop()
	select {
	case <-r.done:
	default:
		t.Fatal("stop returned before the loop ended")
	}
}
