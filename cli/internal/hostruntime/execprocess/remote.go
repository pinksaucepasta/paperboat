package execprocess

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
	"io"
	"sync"
	"time"
)

// RemoteCall carries one framed message (EncodeMessage) to the owner of an execution and returns its framed answer.
type RemoteCall func(context.Context, string, []byte) ([]byte, error)
type RemoteManager struct {
	call RemoteCall
	mu   sync.Mutex
	last error
}
type remoteRequest struct {
	ManagedEnvironment []string
	TransactionID      string
	OperationID        string
	Request            *Request
	Record             *recordings.StartRequest // start: recordings.WithRequest's request, beside the Request
	From               uint64
	Data               []byte `json:"-"` // the frame payload
	Offset             uint64 // stdin byte offset of Data (write_at) or of the end of stdin (close_input_at)
	Signal             pty.Signal
	Dimensions         pty.Dimensions
	ReaderID           uint64
	Ack                uint64
}
type remoteResponse struct {
	Snapshot  Snapshot
	Replay    bool
	Event     Event
	ReaderID  uint64
	Written   int
	Snapshots []Snapshot
	More      bool // a list page: more snapshots follow from From + len(Snapshots)
}

// listPageSnapshots bounds one list answer (~0.5 KiB each), so a host with many owners and many active commands never
// outgrows MaxMessageBytes: ActiveSnapshots reads pages until More is false.
const listPageSnapshots = 2048

// frame encodes the answer; an event's data travels as the payload, not inside the JSON header.
func (r remoteResponse) frame() ([]byte, error) {
	payload := r.Event.Data
	r.Event.Data = nil
	return EncodeMessage(r, payload)
}

func NewRemoteManager(call RemoteCall) (*RemoteManager, error) {
	if call == nil {
		return nil, ErrInvalid
	}
	return &RemoteManager{call: call}, nil
}
func (m *RemoteManager) LastError() error { m.mu.Lock(); defer m.mu.Unlock(); return m.last }
func (m *RemoteManager) invoke(ctx context.Context, op string, request remoteRequest) (remoteResponse, error) {
	var out remoteResponse
	body, err := EncodeMessage(request, request.Data)
	if err == nil {
		body, err = m.call(ctx, op, body)
	}
	if err == nil {
		var payload []byte
		if payload, err = decodeMessage(body, &out, false); err == nil && len(payload) > 0 {
			out.Event.Data = payload
		}
	}
	m.mu.Lock()
	m.last = err
	m.mu.Unlock()
	return out, err
}

// remoteCallBound limits the calls that carry no caller context (the Service and ExecutionService methods take none):
// a hostd that stops answering fails them after this long instead of hanging the command that asked. Calls that wait
// by design (wait, next, reader_next) and calls with the caller's own context keep that context.
var remoteCallBound = 30 * time.Second

func (m *RemoteManager) invokeBounded(op string, request remoteRequest) (remoteResponse, error) {
	ctx, cancel := context.WithTimeout(context.Background(), remoteCallBound)
	defer cancel()
	return m.invoke(ctx, op, request)
}

func (m *RemoteManager) Start(ctx context.Context, request Request) (ExecutionService, bool, error) {
	out, err := m.invoke(ctx, "start", remoteRequest{Request: &request, ManagedEnvironment: LaunchEnvironment(ctx), Record: recordings.RequestFrom(ctx)})
	if err != nil {
		return nil, false, err
	}
	return &remoteExecution{manager: m, id: out.Snapshot.OperationID, snapshot: out.Snapshot}, out.Replay, nil
}
func (m *RemoteManager) Get(id string) (ExecutionService, error) {
	out, err := m.invokeBounded("get", remoteRequest{OperationID: id})
	if err != nil {
		return nil, err
	}
	return &remoteExecution{manager: m, id: id, snapshot: out.Snapshot}, nil
}
func (m *RemoteManager) ActiveSnapshots() []Snapshot {
	var all []Snapshot
	for {
		out, err := m.invokeBounded("list", remoteRequest{From: uint64(len(all))})
		if err != nil {
			return all
		}
		all = append(all, out.Snapshots...)
		if !out.More || len(out.Snapshots) == 0 {
			return all
		}
	}
}

// ListPage returns the page of snapshots starting at from, and whether more follow: the one paging rule of the "list"
// operation, shared by every server of it.
func ListPage(all []Snapshot, from uint64) ([]Snapshot, bool) {
	start := int(min(from, uint64(len(all))))
	end := min(start+listPageSnapshots, len(all))
	return all[start:end], end < len(all)
}

func (m *RemoteManager) BeginUpdate(ctx context.Context, transactionID string) error {
	_, err := m.invoke(ctx, "begin_update", remoteRequest{TransactionID: transactionID})
	return err
}

func (m *RemoteManager) EndUpdate(transactionID string) error {
	_, err := m.invokeBounded("end_update", remoteRequest{TransactionID: transactionID})
	return err
}

type remoteExecution struct {
	manager  *RemoteManager
	id       string
	mu       sync.Mutex
	snapshot Snapshot
}

func (e *remoteExecution) Snapshot() Snapshot {
	out, err := e.invokeBounded("get", remoteRequest{})
	e.mu.Lock()
	defer e.mu.Unlock()
	if err == nil {
		e.snapshot = out.Snapshot
	}
	return e.snapshot
}
func (e *remoteExecution) invoke(ctx context.Context, op string, r remoteRequest) (remoteResponse, error) {
	r.OperationID = e.id
	return e.manager.invoke(ctx, op, r)
}
func (e *remoteExecution) invokeBounded(op string, r remoteRequest) (remoteResponse, error) {
	r.OperationID = e.id
	return e.manager.invokeBounded(op, r)
}
func (e *remoteExecution) Wait(ctx context.Context) (Snapshot, error) {
	out, err := e.invoke(ctx, "wait", remoteRequest{})
	if err == nil {
		e.mu.Lock()
		e.snapshot = out.Snapshot
		e.mu.Unlock()
	}
	return out.Snapshot, err
}
func (e *remoteExecution) WaitStarted(ctx context.Context) (Snapshot, error) {
	out, err := e.invoke(ctx, "wait_started", remoteRequest{})
	return out.Snapshot, err
}
func (e *remoteExecution) Next(ctx context.Context, from uint64) (Event, error) {
	out, err := e.invoke(ctx, "next", remoteRequest{From: from})
	return out.Event, err
}
func (e *remoteExecution) OpenReader(from uint64) (ReaderService, error) {
	out, err := e.invokeBounded("reader_open", remoteRequest{From: from})
	if err != nil {
		return nil, err
	}
	return &remoteReader{execution: e, id: out.ReaderID}, nil
}

// Write is deliberately not bounded like the other context-free calls: it is the flow-controlled stdin path and returns
// only when the process has taken the bytes, which can legitimately take long. Callers that need a bound use
// WriteContext.
func (e *remoteExecution) Write(data []byte) (int, error) {
	return e.WriteContext(context.Background(), data)
}

// WriteContext forwards input with the caller's bound. RemoteServer's write
// accepts only executions with WriteContext, so without it a server that serves
// a forwarded execution (hostd routing to session owners) refused all stdin.
func (e *remoteExecution) WriteContext(ctx context.Context, data []byte) (int, error) {
	out, err := e.invoke(ctx, "write", remoteRequest{Data: data})
	return out.Written, err
}
func (e *remoteExecution) WriteAt(ctx context.Context, offset uint64, data []byte) error {
	_, err := e.invoke(ctx, "write_at", remoteRequest{Data: data, Offset: offset})
	return err
}
func (e *remoteExecution) CloseInputAt(offset uint64) error {
	_, err := e.invokeBounded("close_input_at", remoteRequest{Offset: offset})
	return err
}
func (e *remoteExecution) CloseInput() error {
	_, err := e.invokeBounded("close_input", remoteRequest{})
	return err
}
func (e *remoteExecution) Signal(signal pty.Signal) error {
	_, err := e.invokeBounded("signal", remoteRequest{Signal: signal})
	return err
}
func (e *remoteExecution) Resize(d pty.Dimensions) error {
	_, err := e.invokeBounded("resize", remoteRequest{Dimensions: d})
	return err
}
func (e *remoteExecution) Cancel(ctx context.Context) error {
	_, err := e.invoke(ctx, "cancel", remoteRequest{})
	return err
}

type remoteReader struct {
	execution *remoteExecution
	id        uint64
	mu        sync.Mutex
	ack       uint64
	closed    bool
}

func (r *remoteReader) Next(ctx context.Context) (Event, func(), error) {
	r.mu.Lock()
	ack := r.ack
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return Event{}, nil, io.EOF
	}
	out, err := r.execution.invoke(ctx, "reader_next", remoteRequest{ReaderID: r.id, Ack: ack})
	if err != nil {
		return Event{}, nil, err
	}
	var once sync.Once
	return out.Event, func() {
		once.Do(func() {
			r.mu.Lock()
			if out.Event.Sequence+1 > r.ack {
				r.ack = out.Event.Sequence + 1
			}
			r.mu.Unlock()
			// The ack rides the next reader_next (or reader_close) instead of a call of its own: a chunk costs one round
			// trip per hop, not two. The owner releases the event, and its replay bytes, when that call arrives.
		})
	}, nil
}
func (r *remoteReader) Close() error {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	_, err := r.execution.invokeBounded("reader_close", remoteRequest{ReaderID: r.id})
	return err
}

type RemoteServer struct {
	Manager        Service
	MaximumReaders int
	mu             sync.Mutex
	next           uint64
	readers        map[uint64]*remoteReaderOwner
}
type remoteReaderOwner struct {
	cancel        context.CancelFunc
	readerContext context.Context
	operationID   string
	reader        ReaderService
	mu            sync.Mutex
	event         *Event
	release       func()
	ack           uint64
	closed        bool
}

func (s *RemoteServer) ResetReaders() error {
	s.mu.Lock()
	readers := s.readers
	s.readers = make(map[uint64]*remoteReaderOwner)
	s.mu.Unlock()
	var result error
	for _, r := range readers {
		r.cancel()
		r.mu.Lock()
		r.closed = true
		if r.release != nil {
			r.release()
		}
		result = errors.Join(result, r.reader.Close())
		r.mu.Unlock()
	}
	return result
}
func (s *RemoteServer) Call(ctx context.Context, op string, body []byte) ([]byte, error) {
	var request remoteRequest
	payload, err := decodeMessage(body, &request, true)
	if err != nil {
		return nil, err
	}
	request.Data = payload
	var out remoteResponse
	if op == "begin_update" || op == "end_update" {
		admission, ok := s.Manager.(UpdateAdmission)
		if !ok {
			return nil, ErrUpdateUnavailable
		}
		if op == "begin_update" {
			if err := admission.BeginUpdate(ctx, request.TransactionID); err != nil {
				return nil, err
			}
		} else if err := admission.EndUpdate(request.TransactionID); err != nil {
			return nil, err
		}
		return out.frame()
	}
	if op == "start" {
		if request.Request == nil {
			return nil, ErrInvalid
		}
		e, replay, err := s.Manager.Start(recordings.WithRequest(WithLaunchEnvironment(ctx, request.ManagedEnvironment), request.Record), *request.Request)
		if err != nil {
			return nil, err
		}
		out.Snapshot, out.Replay = e.Snapshot(), replay
		return out.frame()
	}
	if op == "stop_recording" {
		if err := s.Manager.StopRecording(request.OperationID); err != nil {
			return nil, err
		}
		return out.frame()
	}
	if op == "list" {
		out.Snapshots, out.More = ListPage(s.Manager.ActiveSnapshots(), request.From)
		return out.frame()
	}
	if op == "reader_open" {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.MaximumReaders <= 0 || len(s.readers) >= s.MaximumReaders {
			return nil, ErrCapacity
		}
		e, err := s.Manager.Get(request.OperationID)
		if err != nil {
			return nil, err
		}
		reader, err := e.OpenReader(request.From)
		if err != nil {
			return nil, err
		}
		if s.readers == nil {
			s.readers = make(map[uint64]*remoteReaderOwner)
		}
		s.next++
		if s.next == 0 {
			_ = reader.Close()
			return nil, ErrCapacity
		}
		readerContext, cancel := context.WithCancel(context.Background())
		s.readers[s.next] = &remoteReaderOwner{operationID: request.OperationID, reader: reader, cancel: cancel, readerContext: readerContext}
		out.ReaderID = s.next
		return out.frame()
	}
	if op == "reader_next" || op == "reader_close" {
		s.mu.Lock()
		r := s.readers[request.ReaderID]
		if op == "reader_close" && r != nil && r.operationID == request.OperationID {
			delete(s.readers, request.ReaderID)
		}
		s.mu.Unlock()
		if r == nil {
			if op == "reader_close" {
				return out.frame()
			}
			return nil, ErrNotFound
		}
		if r.operationID != request.OperationID {
			return nil, ErrInvalid
		}
		if op == "reader_close" {
			r.cancel()
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.closed {
			return nil, ErrNotFound
		}
		if request.Ack != 0 && request.Ack > r.ack {
			if r.event == nil || request.Ack != r.event.Sequence+1 {
				return nil, ErrInvalid
			}
			r.release()
			r.ack = request.Ack
			r.release = nil
			r.event = nil
		}
		switch op {
		case "reader_close":
			r.closed = true
			if r.release != nil {
				r.release()
			}
			if err := r.reader.Close(); err != nil {
				return nil, err
			}
		case "reader_next":
			if r.event == nil {
				callContext, cancel := context.WithCancel(ctx)
				stop := context.AfterFunc(r.readerContext, cancel)
				event, release, err := r.reader.Next(callContext)
				stop()
				cancel()
				if err != nil {
					return nil, err
				}
				r.event = &event
				r.release = release
			}
			out.Event = *r.event
		}
		return out.frame()
	}
	e, err := s.Manager.Get(request.OperationID)
	if err != nil {
		return nil, err
	}
	switch op {
	case "get":
		out.Snapshot = e.Snapshot()
	case "wait":
		out.Snapshot, err = e.Wait(ctx)
	case "wait_started":
		out.Snapshot, err = e.WaitStarted(ctx)
	case "next":
		out.Event, err = e.Next(ctx, request.From)
	case "write":
		owner, ok := e.(interface {
			WriteContext(context.Context, []byte) (int, error)
		})
		if !ok {
			return nil, ErrInvalid
		}
		out.Written, err = owner.WriteContext(ctx, request.Data)
	case "write_at":
		err = e.WriteAt(ctx, request.Offset, request.Data)
	case "close_input_at":
		err = e.CloseInputAt(request.Offset)
	case "close_input":
		err = e.CloseInput()
	case "signal":
		err = e.Signal(request.Signal)
	case "resize":
		err = e.Resize(request.Dimensions)
	case "cancel":
		err = e.Cancel(ctx)
	default:
		return nil, ErrInvalid
	}
	if err != nil {
		return nil, err
	}
	return out.frame()
}
