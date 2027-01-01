//go:build linux

package appcore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/diskspace"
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
		holder.pending = append(holder.pending, filetransfer.Manifest{TransferID: id, BatchID: "fb_1", SourceMachineID: "mch_1", DestinationMachineID: "machine_app", InitiatingUserID: "usr_1", SessionID: "delivery_1", Basename: f.name, Size: int64(len(f.data)), SHA256: hex.EncodeToString(digest[:]), State: "pending"})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	runCtx, stopRun := context.WithCancel(ctx)
	counted := newCollection(holder, c, api.AppDelivery{MachineID: "mch_1", FileCount: 2, TotalBytes: 15}, stopRun, &deliveryProgress{})
	in, err := inbox.New(inbox.Config{Client: counted, MachineID: "machine_app", SessionID: "delivery_1", Path: c.inboxDir(), PollSeconds: 1})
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

// hold puts one file on the fake holding machine and returns its transfer id.
func (h *fakeHolder) hold(name, data string) string {
	id := "transfer_" + uuid.NewString()
	digest := sha256.Sum256([]byte(data))
	h.files[id] = []byte(data)
	h.pending = append(h.pending, filetransfer.Manifest{TransferID: id, BatchID: "fb_1", SourceMachineID: "mch_1", DestinationMachineID: "machine_app", InitiatingUserID: "usr_1", SessionID: "delivery_1", Basename: name, Size: int64(len(data)), SHA256: hex.EncodeToString(digest[:]), State: "pending"})
	return id
}

// runCollection collects d from holder into the Inbox and reports whether the run ended by itself.
func runCollection(t *testing.T, c *Core, holder *fakeHolder, d api.AppDelivery, prepare func(*collection)) *collection {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	runCtx, stopRun := context.WithCancel(ctx)
	defer stopRun()
	counted := newCollection(holder, c, d, stopRun, &deliveryProgress{})
	if prepare != nil {
		prepare(counted)
	}
	in, err := inbox.New(inbox.Config{Client: counted, MachineID: "machine_app", SessionID: "delivery_1", Path: c.inboxDir(), PollSeconds: 1})
	if err != nil {
		t.Fatal(err)
	}
	_ = in.Run(runCtx)
	if ctx.Err() != nil {
		t.Fatal("the collection did not end by itself")
	}
	return counted
}

// A holding machine run by someone else serves only what the sender declared to the server: no extra files, no
// extra bytes.
func TestCollectionTakesOnlyTheDeclaredFilesAndBytes(t *testing.T) {
	c, _ := sendCore(t)
	holder := &fakeHolder{files: map[string][]byte{}, receipts: map[string]string{}}
	first := holder.hold("first.txt", "12345")
	holder.hold("big.bin", "1234567890")
	last := holder.hold("last.txt", "123")
	holder.hold("extra.txt", "1")
	runCollection(t, c, holder, api.AppDelivery{MachineID: "mch_1", FileCount: 2, TotalBytes: 8}, nil)
	if holder.receipts[first] != "stored" || holder.receipts[last] != "stored" || len(holder.receipts) != 2 {
		t.Fatalf("receipts = %v; want only the two declared files", holder.receipts)
	}
	for _, name := range []string{"big.bin", "extra.txt"} {
		if _, err := os.Stat(filepath.Join(c.inboxDir(), name)); !os.IsNotExist(err) {
			t.Fatalf("%s beyond the declared delivery reached the Inbox: %v", name, err)
		}
	}
}

// Each file is checked against the device's free space before it is downloaded; the sender learns from the receipt.
func TestCollectionRefusesAFileWithoutRoom(t *testing.T) {
	c, p := sendCore(t)
	t.Cleanup(func() { availableSpace = diskspace.Available })
	availableSpace = func(string) (uint64, error) { return freeReserve + 4, nil }
	holder := &fakeHolder{files: map[string][]byte{}, receipts: map[string]string{}}
	id := holder.hold("video.mp4", "more than four bytes")
	runCollection(t, c, holder, api.AppDelivery{MachineID: "mch_1", FileCount: 1, TotalBytes: 100}, nil)
	if holder.receipts[id] != "storage_unavailable" {
		t.Fatalf("receipt = %q; want storage_unavailable", holder.receipts[id])
	}
	if _, err := os.Stat(filepath.Join(c.inboxDir(), "video.mp4")); !os.IsNotExist(err) {
		t.Fatalf("a file without room was saved: %v", err)
	}
	failed := false
	for len(p.events) > 0 {
		if event := <-p.events; event["type"] == "transfer" && event["state"] == "failed" && event["incoming"] == true {
			failed = true
		}
	}
	if !failed {
		t.Fatal("no failed transfer event for the refused file")
	}
}

// A delivery with nothing ready gives its collector back instead of holding it until the delivery expires.
func TestCollectionGivesUpWhenNothingIsReady(t *testing.T) {
	c, _ := sendCore(t)
	holder := &fakeHolder{files: map[string][]byte{}, receipts: map[string]string{}}
	counted := runCollection(t, c, holder, api.AppDelivery{MachineID: "mch_1", FileCount: 1, TotalBytes: 1}, func(counted *collection) {
		counted.active = time.Now().Add(-collectionIdle)
	})
	if !counted.idle() {
		t.Fatal("an idle delivery was not reported idle, so it would not rest")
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

// A file keeps the size it was first listed with: the holding machine cannot list it small (under the cap) and serve
// it big later.
func TestCollectionRefusesAFileRelistedWithAnotherSize(t *testing.T) {
	c, _ := sendCore(t)
	holder := &fakeHolder{files: map[string][]byte{}, receipts: map[string]string{}}
	id := holder.hold("a.txt", "1")
	counted := newCollection(holder, c, api.AppDelivery{MachineID: "mch_1", FileCount: 1, TotalBytes: 10}, func() {}, &deliveryProgress{})
	first, _ := counted.Pending(context.Background(), "delivery_1", 0)
	if len(first) != 1 {
		t.Fatalf("first listing accepted %d files, want 1", len(first))
	}
	bigger := first[0]
	bigger.Size = 1 << 30
	holder.mu.Lock()
	holder.pending = []filetransfer.Manifest{bigger}
	holder.mu.Unlock()
	if again, _ := counted.Pending(context.Background(), "delivery_1", 0); len(again) != 0 {
		t.Fatalf("%s re-listed at %d bytes was accepted", id, bigger.Size)
	}
}

// A retry sees only the files still held; the delivery is complete once every file has a receipt across runs.
func TestDeliveryCompletesAcrossRetries(t *testing.T) {
	c, _ := sendCore(t)
	d := api.AppDelivery{MachineID: "mch_1", FileCount: 2, TotalBytes: 100}
	p := &deliveryProgress{}
	holder := &fakeHolder{files: map[string][]byte{}, receipts: map[string]string{}}
	one, two := holder.hold("one.txt", "1"), holder.hold("two.txt", "2")
	first := newCollection(holder, c, d, func() {}, p)
	if err := first.Receipt(context.Background(), one, "stored", ""); err != nil {
		t.Fatal(err)
	}
	if first.complete() {
		t.Fatal("complete after one of two files")
	}
	second := newCollection(holder, c, d, func() {}, p) // the retry after the first run went idle
	if err := second.Receipt(context.Background(), two, "stored", ""); err != nil {
		t.Fatal(err)
	}
	if !second.complete() {
		t.Fatalf("both files saved across two runs but the delivery is not complete (%d receipts)", p.receipts)
	}
}

// Android keeps the app alive after it is closed only while something is in progress: neither the moment between two
// files nor a delivery waiting for a free collector may look finished, and a waiting one starts without the next poll.
func TestReceivingLooksFinishedOnlyWhenEverythingArrived(t *testing.T) {
	c, p := sendCore(t)
	var mu sync.Mutex
	left := []api.AppDelivery{{ID: "d1", FileCount: 2, TotalBytes: 10}, {ID: "d2", FileCount: 2, TotalBytes: 10}, {ID: "d3", FileCount: 2, TotalBytes: 10}, {ID: "d4", FileCount: 2, TotalBytes: 10}}
	list := func(context.Context) ([]api.AppDelivery, error) {
		mu.Lock()
		defer mu.Unlock()
		return append([]api.AppDelivery(nil), left...), nil
	}
	finished := make(chan struct{}, 4)
	collect := func(_ context.Context, d api.AppDelivery, _ *deliveryProgress) bool {
		holder := &fakeHolder{files: map[string][]byte{}, receipts: map[string]string{}}
		holder.hold(d.ID+"-a.txt", "hello")
		holder.hold(d.ID+"-b.txt", "world")
		runCollection(t, c, holder, d, nil)
		mu.Lock()
		left = slices.DeleteFunc(left, func(l api.AppDelivery) bool { return l.ID == d.ID })
		mu.Unlock()
		finished <- struct{}{}
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		c.receiveLoop(ctx, &receiver{}, list, collect)
	}()
	for range 4 {
		select {
		case <-finished:
		case <-time.After(deliveryPoll / 2):
			t.Error("a waiting delivery did not start when a collector was free")
		}
	}
	cancel()
	<-stopped
	var active []float64
	for len(p.events) > 0 {
		if e := <-p.events; e["type"] == "transfers" {
			active = append(active, e["active"].(float64))
		}
	}
	if len(active) == 0 || slices.Index(active, 0) != len(active)-1 {
		t.Fatalf("files in progress over time: %v; want 0 only at the end", active)
	}
}

// A collector that failed may not look finished at once: Android stops a woken app as soon as nothing is in progress,
// and the push that woke it is sent once.
func TestReceivingStaysInProgressWhenATryFails(t *testing.T) {
	c, p := sendCore(t)
	var mu sync.Mutex
	left := []api.AppDelivery{{ID: "d1", FileCount: 1, TotalBytes: 5}}
	list := func(context.Context) ([]api.AppDelivery, error) {
		mu.Lock()
		defer mu.Unlock()
		return append([]api.AppDelivery(nil), left...), nil
	}
	tried := make(chan int, 2)
	attempts := 0
	collect := func(_ context.Context, d api.AppDelivery, progress *deliveryProgress) bool {
		mu.Lock()
		defer mu.Unlock()
		if attempts++; attempts == 2 {
			progress.receipts, left = d.FileCount, nil
		}
		tried <- attempts
		return false
	}
	r := &receiver{look: make(chan chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		c.receiveLoop(ctx, r, list, collect)
	}()
	// Android stops the foreground service, and then the process, once nothing is in progress: it must stay so
	// between a failed try and the next one.
	inProgress := func() (active []float64) {
		for len(p.events) > 0 {
			if e := <-p.events; e["type"] == "transfers" {
				active = append(active, e["active"].(float64))
			}
		}
		return active
	}
	<-tried
	time.Sleep(100 * time.Millisecond) // the failed collector is done with
	if active := inProgress(); len(active) == 0 || slices.Contains(active, 0) {
		t.Fatalf("in progress after a failed try: %v", active)
	}
	r.look <- make(chan struct{})
	<-tried
	time.Sleep(100 * time.Millisecond)
	if active := inProgress(); len(active) == 0 || active[len(active)-1] != 0 {
		t.Fatalf("in progress once saved: %v", active)
	}
	cancel()
	<-stopped
}

// The app reads "receiving" from inbox.list: the event that makes it read again comes once no collector runs, or
// "Receiving" stays on screen until a pull to refresh.
func TestInboxIsReadAgainAfterACollectorEnds(t *testing.T) {
	c, p := sendCore(t)
	var mu sync.Mutex
	left := []api.AppDelivery{{ID: "d1", FileCount: 1, TotalBytes: 5}}
	list := func(context.Context) ([]api.AppDelivery, error) {
		mu.Lock()
		defer mu.Unlock()
		return append([]api.AppDelivery(nil), left...), nil
	}
	collect := func(_ context.Context, d api.AppDelivery, progress *deliveryProgress) bool {
		mu.Lock()
		defer mu.Unlock()
		progress.receipts, left = d.FileCount, nil
		return false
	}
	r := &receiver{}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		c.receiveLoop(ctx, r, list, collect)
	}()
	defer func() { cancel(); <-stopped }()
	for timeout := time.After(5 * time.Second); ; {
		select {
		case e := <-p.events:
			if e["type"] != "inbox" {
				continue
			}
			if r.busy() {
				t.Fatal("the app is told to read the Inbox while a collector still runs")
			}
			return
		case <-timeout:
			t.Fatal("nothing tells the app to read the Inbox again")
		}
	}
}
