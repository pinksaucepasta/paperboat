package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/shared/admission"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	// BrowserUploadWindow is how many bytes a browser may send that the machine has not written yet.
	BrowserUploadWindow = 16 << 20
	// maxBrowserUploads bounds the uploads streaming into this machine at once, and with them their windows' memory.
	maxBrowserUploads = 8
	// browserUploadReport is how many bytes arrive or are written between two reports to the browser.
	browserUploadReport = 64 << 10
	// maxPendingUploadFrames bounds the bookkeeping of a browser that fills its window with tiny frames.
	maxPendingUploadFrames = 4096

	// Events of an upload's stream (cmd/browserterminal-wasm reads them).
	eventUploadProgress = "file_upload_progress"
	eventUploadEnd      = "file_upload_end"
)

// browserUploadIdle ends an upload whose browser went quiet (a frozen page), so it does not keep one of the machine's
// few transfer slots; what arrived is kept and the browser resumes. browserUploadCheck is how often its access is checked.
var browserUploadIdle, browserUploadCheck = 30 * time.Second, time.Second

type browserUploadEvent struct {
	Event      string `json:"event"`
	TransferID string `json:"transfer_id"`
	// Received and Written are offsets in the file: what arrived here, and what was taken from the window to be written.
	Received int64 `json:"received"`
	Written  int64 `json:"written"`
	// Error ends the upload before the file's end (eventUploadEnd only).
	Error string `json:"error,omitempty"`
}

// browserUpload is one file streaming from a browser: its input frames fill a bounded buffer that one filetransfer append
// reads, so neither side waits for an answer per piece. As the stream's OutputStream it reports progress and the end.
type browserUpload struct {
	dispatcher    *Dispatcher
	authorization Authorization
	id            string
	size          int64
	cancel        context.CancelFunc
	done          chan struct{} // closed when the append returned
	arrived       chan struct{} // holds one token when bytes arrived
	report        chan struct{} // holds one token when a report is due

	mu                                  sync.Mutex
	pending                             [][]byte
	received, taken, reported, returned int64 // offsets: arrived, read by the append, last reported received and taken
	err                                 error
}

// openBrowserUpload opens the stream of an accepted "stream" request; the other file requests have none.
func (d *Dispatcher) openBrowserUpload(ctx context.Context, authorization Authorization, payload json.RawMessage) (OutputStream, bool, error) {
	var request browserFileTransferRequest
	if !authorization.BrowserTerminal || decodeStrict(payload, &request) != nil || request.Action != "stream" || request.Offset == nil {
		return nil, false, nil
	}
	if err := d.browserTransferLive(authorization); err != nil {
		return nil, false, err
	}
	transfer, err := d.config.FileTransfers.Get(ctx, request.TransferID)
	if err != nil {
		return nil, false, err
	}
	if !browserTransferOwned(authorization, transfer) {
		return nil, false, ErrCredentialPolicy
	}
	lease, err := admission.Admit(ctx, time.Time{}, authorization.RevokedSignal)
	if err != nil {
		return nil, false, err
	}
	if d.browserUploads.Add(1) > maxBrowserUploads {
		d.browserUploads.Add(-1)
		lease.Close()
		return nil, false, &filetransfer.Error{Code: filetransfer.ResourceLimit}
	}
	uploadCtx, cancel := context.WithCancel(lease.Context())
	offset := *request.Offset
	upload := &browserUpload{dispatcher: d, authorization: authorization, id: transfer.ID, size: transfer.Size, cancel: cancel,
		done: make(chan struct{}), arrived: make(chan struct{}, 1), report: make(chan struct{}, 1),
		received: offset, taken: offset, reported: offset, returned: offset}
	go func() {
		defer safego.Report()
		defer d.browserUploads.Add(-1)
		defer lease.Close()
		defer cancel()
		defer close(upload.done)
		err := upload.append(uploadCtx, offset)
		upload.mu.Lock()
		upload.err, upload.pending = errors.Join(upload.err, err), nil
		upload.mu.Unlock()
	}()
	return upload, true, nil
}

// append writes the file from offset to its end, a segment at a time.
func (u *browserUpload) append(ctx context.Context, offset int64) error {
	for offset < u.size {
		body := io.LimitReader(uploadReader{u, ctx}, min(u.size-offset, protocol.FileTransferSegmentBytes))
		transfer, err := u.dispatcher.config.FileTransfers.AppendSegment(ctx, u.id, offset, body)
		if err != nil {
			return err
		}
		if transfer.CommittedOffset <= offset {
			return io.ErrUnexpectedEOF
		}
		offset = transfer.CommittedOffset
	}
	return nil
}

// receive takes one input frame. It never waits: the browser holds itself to the window, and one that does not, or that
// leaves a gap, breaks the protocol.
func (u *browserUpload) receive(offset int64, data []byte) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	select {
	case <-u.done:
		return nil // it ended; the end event is on its way, and so are frames sent before the browser knows
	default:
	}
	if offset != u.received || len(u.pending) == maxPendingUploadFrames || u.received+int64(len(data)) > min(u.size, u.taken+BrowserUploadWindow) {
		return &protocol.Error{Code: protocol.InvalidFrame, Cause: errors.New("file upload bytes are out of order or beyond the window")}
	}
	u.pending = append(u.pending, data)
	u.received += int64(len(data))
	wake(u.arrived)
	u.reportDue()
	return nil
}

func (u *browserUpload) reportDue() {
	if u.received-u.reported >= browserUploadReport || u.taken-u.returned >= browserUploadReport || u.received == u.size || u.taken == u.received {
		wake(u.report)
	}
}

func wake(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// uploadReader is the upload's bytes as the append reads them; it waits for the browser, at most browserUploadIdle.
type uploadReader struct {
	*browserUpload
	ctx context.Context
}

func (r uploadReader) Read(target []byte) (int, error) {
	var idle *time.Timer
	for {
		r.mu.Lock()
		if len(r.pending) > 0 {
			n := copy(target, r.pending[0])
			if r.pending[0] = r.pending[0][n:]; len(r.pending[0]) == 0 {
				r.pending[0] = nil
				r.pending = r.pending[1:]
			}
			r.taken += int64(n)
			r.reportDue()
			r.mu.Unlock()
			return n, nil
		}
		r.mu.Unlock()
		if idle == nil {
			idle = time.NewTimer(browserUploadIdle)
			defer idle.Stop()
		}
		select {
		case <-r.arrived:
		case <-r.ctx.Done():
			return 0, r.ctx.Err()
		case <-r.dispatcher.config.FileTransfers.CancellationSignal(r.id):
			return 0, &filetransfer.Error{Code: filetransfer.Canceled}
		case <-idle.C:
			return 0, context.DeadlineExceeded
		}
	}
}

// Next reports progress until the append returned, and checks meanwhile that the browser may still write here.
func (u *browserUpload) Next(ctx context.Context) (protocol.BinaryFrame, error) {
	check := time.NewTicker(browserUploadCheck)
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			return protocol.BinaryFrame{}, ctx.Err()
		case <-u.done:
			return protocol.BinaryFrame{}, &StreamEnd{Payload: u.event(ctx, eventUploadEnd)}
		case <-u.report:
			return protocol.BinaryFrame{}, &StreamEvent{Payload: u.event(ctx, eventUploadProgress)}
		case <-check.C:
			if err := u.dispatcher.browserTransferLive(u.authorization); err != nil {
				u.mu.Lock()
				u.err = err
				u.mu.Unlock()
				u.cancel()
			}
		}
	}
}

func (u *browserUpload) event(ctx context.Context, name string) json.RawMessage {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.reported, u.returned = u.received, u.taken
	event := browserUploadEvent{Event: name, TransferID: u.id, Received: u.received, Written: u.taken}
	if name == eventUploadEnd && u.err != nil {
		event.Error = "not_found_or_forbidden"
		if u.dispatcher.browserTransferLive(u.authorization) == nil {
			event.Error = browserTransferOutcome(ctx, "delivery", nil, u.err).ErrorCode
		}
	}
	payload, _ := json.Marshal(event)
	return payload
}

// Close ends the append and waits for it: it holds the file and a transfer slot.
func (u *browserUpload) Close() error {
	u.cancel()
	<-u.done
	return nil
}

// browserStream checks a "stream" request: the upload continues exactly where the machine's copy ends.
func browserStream(request browserFileTransferRequest, transfer store.FileTransfer) error {
	if transfer.State == "canceled" {
		return &filetransfer.Error{Code: filetransfer.Canceled}
	}
	if transfer.State != "created" && transfer.State != "uploading" {
		return store.ErrConflict
	}
	if *request.Offset != transfer.CommittedOffset || transfer.CommittedOffset >= transfer.Size {
		return &filetransfer.Error{Code: filetransfer.OffsetConflict}
	}
	return nil
}

// browserStreamRequest reports a request that opens an upload's stream.
func browserStreamRequest(frame protocol.Frame) bool {
	var request struct {
		Action string `json:"action"`
	}
	return frame.Capability == "file-transfer.v1" && json.Unmarshal(frame.Payload, &request) == nil && request.Action == "stream"
}

// receive hands the stream's input frames to upload.
func (s *terminalConnectionState) receive(streamID uint32, upload *browserUpload) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if binding := s.streams[streamID]; binding != nil {
		binding.upload = upload
	}
}
