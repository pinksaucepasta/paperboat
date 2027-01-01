//go:build linux

package appcore

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/diskspace"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
)

// Receiving files on the device. A device never listens: a send to it is held on the sender's machine, and while a
// session is open the device asks the server what waits for it and collects each delivery from the holding machine
// with the laptop Inbox's own downloader (inbox.Run: resumable, digest-checked, written to a temp file in the Inbox and
// renamed into place, a folder unpacked and renamed into place whole, names cleaned as on the laptop). A nudge lists at once (accountEvents).

const (
	deliveryPoll          = 20 * time.Second
	deliveryPollMax       = 2 * time.Minute // backoff after failed lists
	wakeRetry             = time.Second     // doubles from here
	maxActiveCollections  = 2
	receiveStopBudget     = 10 * time.Second
	collectionStartBudget = time.Minute
	// A delivery with nothing ready for this long gives its collector back (a send that never uploads must not hold
	// one until it expires) and rests before the device looks again; the host lists a file only once it is uploaded.
	collectionIdle = 2 * time.Minute
	deliveryRest   = 2 * time.Minute
	freeReserve    = 64 << 20 // bytes the device keeps free after a received file
)

// availableSpace is the free space where the Inbox writes (a var only so tests can fill the disk).
var availableSpace = diskspace.Available

// receiver is one session's collection loop. busy reports a collection in progress (inbox.list's receiving).
type receiver struct {
	cancel context.CancelFunc
	done   chan struct{}
	active atomic.Int32
	look   chan chan struct{} // push.wake: list now, and close this once what waits is being collected
	now    chan struct{}      // one token (nudge): list now
	moving atomic.Int32       // collections the holding machine has answered (arriving)
}

func (c *Core) startReceiving(s *session) *receiver {
	ctx, cancel := context.WithCancel(c.lifetime)
	r := &receiver{cancel: cancel, done: make(chan struct{}), look: make(chan chan struct{}), now: make(chan struct{}, 1)}
	go func() {
		defer close(r.done)
		c.receiveLoop(ctx, r, func(ctx context.Context) ([]api.AppDelivery, error) { return c.listDeliveries(ctx, s) },
			func(ctx context.Context, d api.AppDelivery, p *deliveryProgress) bool {
				return c.collect(ctx, s, r, d, p)
			})
	}()
	return r
}

// stop ends the loop and waits for running collections, so nothing writes into the Inbox after sign-out removes it.
func (r *receiver) stop() {
	if r == nil {
		return
	}
	r.cancel()
	select {
	case <-r.done:
	case <-time.After(receiveStopBudget):
	}
}

// nudge lists what waits now: the account wait said something moved, or the app's presence changed. A nil r is fine.
func (r *receiver) nudge() {
	if r == nil {
		return
	}
	select {
	case r.now <- struct{}{}:
	default:
	}
}

// arriving is whether files are on their way in. A collection that cannot reach its machine does not count.
func (r *receiver) arriving() bool { return r != nil && r.moving.Load() > 0 }

// arrives counts a collection that began, until the returned func; the phone reads online meanwhile.
func (c *Core) arrives(r *receiver) func() {
	if r == nil {
		return func() {}
	}
	r.moving.Add(1)
	c.presenceChanged()
	return func() {
		r.moving.Add(-1)
		c.presenceChanged()
	}
}

func (r *receiver) busy() bool { return r != nil && r.active.Load() > 0 }

func (c *Core) receiving() bool {
	c.mu.Lock()
	s := c.session
	c.mu.Unlock()
	return s != nil && s.receiver.busy()
}

// receiveLoop collects what waits for the device, maxActiveCollections deliveries at a time. One that waits for a free
// collector counts as in progress and starts the moment one is free: Android keeps the app alive only while something is
// in progress, so ten files sent one by one still arrive after the app is closed.
func (c *Core) receiveLoop(ctx context.Context, r *receiver, list func(context.Context) ([]api.AppDelivery, error), collect func(context.Context, api.AppDelivery, *deliveryProgress) bool) {
	waiting := map[string]bool{} // listed, never tried, no collector free
	progress := map[string]*deliveryProgress{}
	defer func() { c.forgetLive(slices.AppendSeq(slices.Collect(maps.Keys(waiting)), maps.Keys(progress))...) }()
	ended := make(chan struct{}, 1)
	var wg sync.WaitGroup
	defer wg.Wait() // before the defer above: no collector writes progress any more
	var mu sync.Mutex
	collecting := map[string]bool{}
	resting := map[string]time.Time{} // idle deliveries and when the device looks at them again
	wait := deliveryPoll
	var looked []chan struct{} // who waits for the next answer of the server
	for {
		deliveries, err := list(ctx)
		if err != nil {
			wait = min(2*wait, deliveryPollMax)
		} else {
			wait = deliveryPoll
		}
		mu.Lock()
		listed := map[string]bool{}
		for _, d := range deliveries {
			listed[d.ID] = true
		}
		for id := range resting {
			if !listed[id] && err == nil {
				delete(resting, id)
			}
		}
		for id, p := range progress {
			if collecting[id] {
				continue
			}
			gone := !listed[id] && err == nil
			if gone {
				delete(progress, id)
			}
			if gone || p.stalledFor(collectionIdle) {
				c.forgetLive(id)
			}
		}
		for id := range waiting {
			if !listed[id] || err != nil { // without the server nothing of it arrives: the next list brings it back
				delete(waiting, id)
				c.forgetLive(id)
			}
		}
		// The ones never tried first: one that keeps failing must not take the collector they wait for.
		slices.SortStableFunc(deliveries, func(a, b api.AppDelivery) int {
			switch triedA, triedB := progress[a.ID] != nil, progress[b.ID] != nil; {
			case triedA == triedB:
				return 0
			case triedA:
				return 1
			}
			return -1
		})
		mu.Unlock()
		for _, d := range deliveries {
			mu.Lock()
			untried := progress[d.ID] == nil
			start := !collecting[d.ID] && len(collecting) < maxActiveCollections && !time.Now().Before(resting[d.ID])
			if start {
				collecting[d.ID] = true
				if untried {
					progress[d.ID] = &deliveryProgress{}
				}
			}
			p := progress[d.ID]
			mu.Unlock()
			if untried { // in progress from here on; a retry only once a file is ready
				c.live.set(d.ID, liveTransfer{size: d.TotalBytes, incoming: true, files: d.FileCount}, c)
			}
			if !start {
				if untried {
					waiting[d.ID] = true
				}
				continue
			}
			delete(waiting, d.ID)
			wg.Add(1)
			r.active.Add(1)
			go func(d api.AppDelivery, p *deliveryProgress) {
				defer wg.Done()
				before := p.receipts
				idle := collect(ctx, d, p)
				r.active.Add(-1)
				mu.Lock()
				if p.receipts > before || p.stalled.IsZero() {
					p.stalled = time.Now()
				}
				// A failed try is tried again, so the delivery stays in progress meanwhile: with nothing in progress
				// Android stops the service and freezes the app before the next try.
				if idle || p.receipts >= d.FileCount || p.stalledFor(collectionIdle) {
					c.forgetLive(d.ID)
				}
				delete(collecting, d.ID)
				if idle {
					resting[d.ID] = time.Now().Add(deliveryRest)
				}
				mu.Unlock()
				if ctx.Err() == nil {
					c.emit("inbox", map[string]any{}) // inbox.list says "receiving" no more only from here on
				}
				select {
				case ended <- struct{}{}:
				default:
				}
			}(d, p)
		}
		if err == nil {
			for _, done := range looked {
				close(done)
			}
			looked = nil
		}
		var next <-chan struct{}
		if len(waiting) > 0 {
			next = ended
		}
		pause := wait
		// Off screen with the VPN on the account wait says when a file waits: listing is only the safety net then.
		if shown, online := c.presence(); err == nil && len(deliveries) == 0 && !shown && online {
			pause = deliveryPollMax
		}
		select {
		case <-ctx.Done():
			return
		case <-next:
		case <-r.now:
		case done := <-r.look:
			looked, wait = append(looked, done), wakeRetry // a phone just woken may need a moment to reach the server
		case <-time.After(pause):
		}
	}
}

func (c *Core) listDeliveries(ctx context.Context, s *session) ([]api.AppDelivery, error) {
	client, err := c.client(s)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	waiting, err := client.AppDeliveries(ctx)
	if waiting.PushAddressMissing {
		c.askForPushAddress()
	}
	if err == nil {
		c.tellTerminals(ctx, s, client, waiting.Terminals)
	}
	return waiting.Deliveries, err
}

// collect downloads one delivery into the Inbox until every file of it has a receipt or it expires, then tells the
// server it is done. Failures leave it listed, so the next poll tries again. It reports a delivery left idle (nothing
// ready for collectionIdle), which rests before the next try.
func (c *Core) collect(parent context.Context, s *session, r *receiver, d api.AppDelivery, p *deliveryProgress) (idle bool) {
	ctx, cancel := context.WithDeadline(parent, d.ExpiresAt)
	defer cancel()
	appID := s.profile.MachineID
	grantFor := func(ctx context.Context) (filetransfer.NativeGrant, error) {
		client, err := c.client(s)
		if err != nil {
			return filetransfer.NativeGrant{}, err
		}
		grant, err := client.CollectAppDelivery(ctx, d.ID)
		if err != nil {
			return filetransfer.NativeGrant{}, err
		}
		desc := grant.Descriptor
		if grant.DeliveryID != d.ID || desc.SourceMachineID != d.MachineID || desc.DestinationMachineID != appID || desc.Auth.Method != "bearer" || desc.Auth.Token == "" {
			return filetransfer.NativeGrant{}, errors.New("the server returned a different delivery")
		}
		info := resolver.ConnectInfo{TargetKind: "machine", MachineID: d.MachineID, MachineGeneration: uint64(max(grant.MachineGeneration, 0)), Terminal: &resolver.TerminalTarget{EnvironmentID: grant.EnvironmentID, Auth: resolver.AuthTarget{Method: "bearer", Token: desc.Auth.Token, ExpiresAt: desc.Auth.ExpiresAt.UTC().Format(time.RFC3339Nano), ResourceID: desc.Auth.AccessSessionID}}}
		opener, err := s.tunnel.PrepareNativeFileTransfer(ctx, info, d.ID)
		if err != nil {
			return filetransfer.NativeGrant{}, unreachable(s, d.MachineID, d.MachineName, "This phone tries again on its own.", err)
		}
		lease, ok := opener.(interface {
			OpenTransferStream(context.Context) (net.Conn, error)
			Close() error
		})
		if !ok {
			return filetransfer.NativeGrant{}, errors.New("native transfer lease lacks ownership")
		}
		policy := desc.Policy
		return filetransfer.NativeGrant{Endpoint: desc.Endpoint, Auth: filetransfer.Auth{Token: desc.Auth.Token, ExpiresAt: desc.Auth.ExpiresAt}, Binding: filetransfer.Binding{SourceMachineID: desc.SourceMachineID, DestinationMachineID: desc.DestinationMachineID, InitiatingUserID: desc.InitiatingUserID},
			Policy: filetransfer.Policy{Revision: policy.Revision, MaxBatchFiles: policy.MaxBatchFiles, MaxConcurrentTransfers: policy.MaxConcurrentTransfers, RetentionSeconds: policy.RetentionSeconds, DeliveryTimeoutSeconds: policy.DeliveryTimeoutSeconds, MaxPendingSpoolBytes: policy.MaxPendingSpoolBytes}, Lease: lease}, nil
	}
	startCtx, startCancel := context.WithTimeout(ctx, collectionStartBudget)
	initial, err := grantFor(startCtx)
	startCancel()
	if err != nil {
		c.receiveFailed(parent, err)
		return false
	}
	c.receiveFailed(parent, nil)
	defer c.arrives(r)()
	native, err := filetransfer.NewRenewableNativeClient(initial, grantFor)
	if err != nil {
		_ = initial.Lease.Close()
		return false
	}
	defer native.Close()
	runCtx, stopRun := context.WithCancel(ctx)
	defer stopRun()
	counted := newCollection(native, c, d, stopRun, p)
	in, err := inbox.New(inbox.Config{Client: counted, MachineID: appID, SessionID: d.ID, Path: counted.dir, PollSeconds: 30})
	if err != nil {
		return false
	}
	if runErr := in.Run(runCtx); runErr != nil && !counted.complete() && runCtx.Err() == nil {
		c.receiveFailed(parent, connectFailure(s.tunnel.NativeTransport(), d.MachineID, "Receiving files from "+d.MachineName+" stopped", "This phone tries again on its own.", runErr))
	}
	if counted.complete() && parent.Err() == nil {
		finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(parent), 15*time.Second)
		defer finishCancel()
		if client, err := c.client(s); err == nil {
			_ = client.FinishAppDelivery(finishCtx, d.ID)
		}
	}
	return counted.idle()
}

// receiveFailed records how the last collection ended for inbox.list: err's sentence with its step and support
// reference, or nothing once a collection connects. A stopped core (parent cancelled) records nothing.
func (c *Core) receiveFailed(parent context.Context, err error) {
	if parent.Err() != nil {
		return
	}
	text := ""
	if err != nil {
		text = c.shown("inbox", err).text()
	} else {
		c.succeeded("inbox")
	}
	c.mu.Lock()
	if parent.Err() != nil { // stopped meanwhile (sign-out cleared it, maybe after its stop budget ran out)
		c.mu.Unlock()
		return
	}
	changed := c.receiveFailure != text
	c.receiveFailure = text
	c.mu.Unlock()
	if changed {
		c.emit("inbox", map[string]any{})
	}
}

// collection is inbox.Client over the holding machine that reports each file to the app and ends the run once every
// file of the delivery has a receipt, or once nothing has been ready for collectionIdle (also a machine gone offline:
// it must not keep a collector, nor the app awake, until the delivery expires). The holding machine may be a
// team host someone else runs: it gets at most the files and bytes the sender declared to the server, and each file
// only while the device has room for it.
type collection struct {
	inbox.Client
	core      *Core
	dir       string
	id        string // the delivery
	machineID string
	want      int
	maxBytes  int64
	finished  context.CancelFunc

	mu       sync.Mutex
	progress *deliveryProgress
	active   time.Time // last file ready or saved
	gaveUp   bool
}

// deliveryProgress is what one delivery has given the device so far. It outlives a collection run: a retry sees only
// the files still held, so the cap and the receipt count must include the ones already saved.
type deliveryProgress struct {
	names    map[string]filetransfer.Manifest // accepted files, as first listed
	bytes    int64                            // their total size
	receipts int
	done     int64     // size of the files with a receipt
	stalled  time.Time // the last try that saved something, or the first that failed
}

// stalledFor reports that tries have saved nothing for d.
func (p *deliveryProgress) stalledFor(d time.Duration) bool {
	return !p.stalled.IsZero() && time.Since(p.stalled) >= d
}

func newCollection(client inbox.Client, core *Core, d api.AppDelivery, finished context.CancelFunc, p *deliveryProgress) *collection {
	if p.names == nil {
		p.names = map[string]filetransfer.Manifest{}
	}
	return &collection{Client: client, core: core, dir: core.inboxDir(), id: d.ID, machineID: d.MachineID, want: d.FileCount, maxBytes: d.TotalBytes,
		finished: finished, progress: p, active: time.Now()}
}

func (c *collection) Pending(ctx context.Context, sessionID string, waitSeconds int) ([]filetransfer.Manifest, error) {
	manifests, err := c.Client.Pending(ctx, sessionID, waitSeconds)
	c.mu.Lock()
	defer c.mu.Unlock()
	var accepted []filetransfer.Manifest
	p := c.progress
	for _, m := range manifests {
		if first, known := p.names[m.TransferID]; known {
			if m.Size != first.Size || m.SHA256 != first.SHA256 || m.Directory != first.Directory {
				continue // re-listed as a different file: the cap was checked against the first listing only
			}
		} else {
			if len(p.names) >= c.want || m.Size < 0 || m.Size > c.maxBytes-p.bytes {
				continue // beyond the declared delivery: never downloaded, it expires on the holding machine
			}
			p.names[m.TransferID] = m
			p.bytes += m.Size
		}
		accepted = append(accepted, m)
	}
	if len(accepted) > 0 {
		c.active = time.Now()
		c.showLive("", 0)
	} else if time.Since(c.active) >= collectionIdle {
		c.gaveUp = true
		c.finished()
	}
	return accepted, err
}

func (c *collection) Content(ctx context.Context, m filetransfer.Manifest, offset int64) (*http.Response, error) {
	need := uint64(max(m.Size-offset, 0))
	if m.Directory {
		need += uint64(m.Size) // the tar and the folder unpacked from it, never larger, exist together
	}
	if free, err := availableSpace(c.dir); err != nil || free < need+freeReserve {
		// The receipt tells the sender (storage_unavailable); nothing is written.
		return nil, &filetransfer.Error{Code: "storage_unavailable", Message: "not enough free space on the phone", StatusCode: http.StatusInsufficientStorage}
	}
	response, err := c.Client.Content(ctx, m, offset)
	if err == nil && response != nil && response.Body != nil {
		c.event(m, "sending", offset, "")
		response.Body = &progressBody{ReadCloser: response.Body, report: func(n int64) { c.event(m, "sending", n, "") }, sent: offset}
	}
	return response, err
}

func (c *collection) Receipt(ctx context.Context, id, code, path string) error {
	err := c.Client.Receipt(ctx, id, code, path)
	if err != nil {
		return err
	}
	c.mu.Lock()
	m := c.progress.names[id]
	c.progress.receipts++
	c.progress.done += m.Size
	c.active = time.Now()
	done := c.progress.receipts >= c.want
	c.mu.Unlock()
	switch code {
	case "stored":
		c.event(m, "done", m.Size, "")
		c.core.emit("inbox", map[string]any{})
	case "storage_unavailable":
		c.event(m, "failed", 0, "This phone has no room for a file from this machine. Free some space, then ask for it again.")
	default:
		c.event(m, "failed", 0, "A file from this machine could not be saved on the phone. Ask for it again.")
	}
	if done {
		c.finished()
	}
	return nil
}

func (c *collection) complete() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.progress.receipts >= c.want
}

func (c *collection) idle() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gaveUp && c.progress.receipts < c.want
}

// event reports one incoming file in the transfer event's shape; incoming marks it as received, not sent.
func (c *collection) event(m filetransfer.Manifest, state string, sent int64, message string) {
	fields := map[string]any{"transferId": m.TransferID, "machineId": c.machineID, "name": m.Basename, "sent": min(sent, m.Size), "size": m.Size, "state": state, "incoming": true, "received": true}
	if message != "" {
		fields["message"] = message
	}
	c.core.emit("transfer", fields)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.active = time.Now()
	if state != "sending" {
		sent = 0 // it has its receipt, so it is in progress.done
	}
	c.showLive(m.Basename, min(sent, m.Size))
}

// showLive keeps the delivery in progress as one entry for every file it still brings, from the first one ready until
// its collection ends, so nothing between two files looks finished. c.mu is held.
func (c *collection) showLive(name string, sent int64) {
	left := max(c.want-c.progress.receipts, 1)
	c.core.live.set(c.id, liveTransfer{name, c.progress.done + sent, c.maxBytes, true, left}, c.core)
}

// progressBody counts downloaded bytes and reports them at most every transferEventEvery.
type progressBody struct {
	io.ReadCloser
	report func(int64)
	sent   int64
	last   time.Time
}

func (b *progressBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.sent += int64(n)
	if now := time.Now(); now.Sub(b.last) >= transferEventEvery {
		b.last = now
		b.report(b.sent)
	}
	return n, err
}
