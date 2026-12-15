package mobile

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
)

// Receiving files on the phone. A phone never listens: a send to it is held on the sender's machine, and while a
// session is open the phone asks the server what waits for it and collects each delivery from the holding machine
// with the laptop Inbox's own downloader (inbox.Run: resumable, digest-checked, written to a temp file in the Inbox and
// renamed into place, names cleaned as on the laptop). Listing every 20 s also keeps the phone "online" for senders.

const (
	deliveryPoll          = 20 * time.Second
	deliveryPollMax       = 2 * time.Minute // backoff after failed lists
	maxActiveCollections  = 2
	receiveStopBudget     = 10 * time.Second
	collectionStartBudget = time.Minute
)

// receiver is one session's collection loop. busy reports a collection in progress (inbox.list's receiving).
type receiver struct {
	cancel context.CancelFunc
	done   chan struct{}
	active atomic.Int32
}

func (c *Core) startReceiving(s *session) *receiver {
	ctx, cancel := context.WithCancel(c.lifetime)
	r := &receiver{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		c.receiveLoop(ctx, s, r)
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

func (r *receiver) busy() bool { return r != nil && r.active.Load() > 0 }

func (c *Core) receiving() bool {
	c.mu.Lock()
	s := c.session
	c.mu.Unlock()
	return s != nil && s.receiver.busy()
}

func (c *Core) receiveLoop(ctx context.Context, s *session, r *receiver) {
	var wg sync.WaitGroup
	defer wg.Wait()
	var mu sync.Mutex
	collecting := map[string]bool{}
	wait := deliveryPoll
	for {
		deliveries, err := c.listDeliveries(ctx, s)
		if err != nil {
			wait = min(2*wait, deliveryPollMax)
		} else {
			wait = deliveryPoll
		}
		for _, d := range deliveries {
			mu.Lock()
			start := !collecting[d.ID] && len(collecting) < maxActiveCollections
			if start {
				collecting[d.ID] = true
			}
			mu.Unlock()
			if !start {
				continue
			}
			wg.Add(1)
			r.active.Add(1)
			go func(d api.PhoneDelivery) {
				defer wg.Done()
				defer r.active.Add(-1)
				c.collect(ctx, s, d)
				mu.Lock()
				delete(collecting, d.ID)
				mu.Unlock()
			}(d)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (c *Core) listDeliveries(ctx context.Context, s *session) ([]api.PhoneDelivery, error) {
	client, err := c.client(s)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return client.PhoneDeliveries(ctx)
}

// collect downloads one delivery into the Inbox until every file of it has a receipt or it expires, then tells the
// server it is done. Failures leave it listed, so the next poll tries again.
func (c *Core) collect(parent context.Context, s *session, d api.PhoneDelivery) {
	ctx, cancel := context.WithDeadline(parent, d.ExpiresAt)
	defer cancel()
	phoneID := s.profile.CLIClientSessionID
	grantFor := func(ctx context.Context) (filetransfer.NativeGrant, error) {
		client, err := c.client(s)
		if err != nil {
			return filetransfer.NativeGrant{}, err
		}
		grant, err := client.CollectPhoneDelivery(ctx, d.ID)
		if err != nil {
			return filetransfer.NativeGrant{}, err
		}
		desc := grant.Descriptor
		if grant.DeliveryID != d.ID || desc.SourceMachineID != d.MachineID || desc.DestinationMachineID != phoneID || desc.Auth.Method != "bearer" || desc.Auth.Token == "" {
			return filetransfer.NativeGrant{}, errors.New("the server returned a different delivery")
		}
		info := resolver.ConnectInfo{TargetKind: "machine", MachineID: d.MachineID, MachineGeneration: uint64(max(grant.MachineGeneration, 0)), Terminal: &resolver.TerminalTarget{EnvironmentID: grant.EnvironmentID, Auth: resolver.AuthTarget{Method: "bearer", Token: desc.Auth.Token, ExpiresAt: desc.Auth.ExpiresAt.UTC().Format(time.RFC3339Nano), ResourceID: desc.Auth.AccessSessionID}}}
		opener, err := s.tunnel.PrepareNativeFileTransfer(ctx, info, d.ID)
		if err != nil {
			return filetransfer.NativeGrant{}, err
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
		return
	}
	native, err := filetransfer.NewRenewableNativeClient(initial, grantFor)
	if err != nil {
		_ = initial.Lease.Close()
		return
	}
	defer native.Close()
	runCtx, stopRun := context.WithCancel(ctx)
	defer stopRun()
	counted := &collection{Client: native, core: c, machineID: d.MachineID, want: d.FileCount, finished: stopRun, names: map[string]filetransfer.Manifest{}}
	in, err := inbox.New(inbox.Config{Client: counted, MachineID: phoneID, SessionID: d.ID, Path: c.inboxDir(), PollSeconds: 30})
	if err != nil {
		return
	}
	_ = in.Run(runCtx)
	if counted.complete() && parent.Err() == nil {
		finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(parent), 15*time.Second)
		defer finishCancel()
		if client, err := c.client(s); err == nil {
			_ = client.FinishPhoneDelivery(finishCtx, d.ID)
		}
	}
}

// collection is inbox.Client over the holding machine that reports each file to the app and ends the run once every
// file of the delivery has a receipt.
type collection struct {
	inbox.Client
	core      *Core
	machineID string
	want      int
	finished  context.CancelFunc

	mu       sync.Mutex
	names    map[string]filetransfer.Manifest
	receipts int
}

func (c *collection) Pending(ctx context.Context, sessionID string, waitSeconds int) ([]filetransfer.Manifest, error) {
	manifests, err := c.Client.Pending(ctx, sessionID, waitSeconds)
	c.mu.Lock()
	for _, m := range manifests {
		if len(c.names) < 2*c.want+16 { // bounded by the delivery's own file count
			c.names[m.TransferID] = m
		}
	}
	c.mu.Unlock()
	return manifests, err
}

func (c *collection) Content(ctx context.Context, m filetransfer.Manifest, offset int64) (*http.Response, error) {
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
	m := c.names[id]
	c.receipts++
	done := c.receipts >= c.want
	c.mu.Unlock()
	if code == "stored" {
		c.event(m, "done", m.Size, "")
		c.core.emit("inbox", map[string]any{})
	} else {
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
	return c.receipts >= c.want
}

// event reports one incoming file in the transfer event's shape; incoming marks it as received, not sent.
func (c *collection) event(m filetransfer.Manifest, state string, sent int64, message string) {
	fields := map[string]any{"transferId": m.TransferID, "machineId": c.machineID, "name": m.Basename, "sent": min(sent, m.Size), "size": m.Size, "state": state, "incoming": true}
	if message != "" {
		fields["message"] = message
	}
	c.core.emit("transfer", fields)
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
