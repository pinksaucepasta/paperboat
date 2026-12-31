// Package resolver turns an enrolled machine into the information needed to
// connect through Paperboat's terminal transport.
package resolver

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

var ErrTerminalInputQueueFull = errors.New("terminal input queue is full")

type TerminalInput struct {
	Sequence uint64
	Data     []byte
}

// TerminalInputQueue is shared by all transport attempts for one terminal. It
// keeps input the host has not answered yet, so a reattach can deliver each
// keystroke exactly once: the host refuses a sequence it has passed and
// answers a repeat of its last one from its journal.
type TerminalInputQueue struct {
	mu      sync.Mutex
	next    uint64
	limit   int
	pending map[uint64]TerminalInput
	taken   uint64        // the last sequence a link was given to send: nothing is added to it or an earlier one
	room    chan struct{} // closed when an answer frees space; nil while nobody waits
	owner   TerminalInputSender
}

// TerminalInputSender is the link that sends the queue's input: the one that reconciled last.
type TerminalInputSender interface {
	// SendPending sends, in order, queued input this link has not sent yet, and returns the last sequence sent.
	SendPending() (uint64, error)
}

func NewTerminalInputQueue(limit int) *TerminalInputQueue {
	if limit < 1 {
		limit = 256
	}
	return &TerminalInputQueue{limit: limit, pending: make(map[uint64]TerminalInput)}
}

func (q *TerminalInputQueue) Enqueue(data []byte) (uint64, error) {
	if q == nil || len(data) == 0 {
		return 0, ErrTerminalInputQueueFull
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.pending) >= q.limit {
		return 0, ErrTerminalInputQueueFull
	}
	q.next++
	if q.next == 0 {
		return 0, ErrTerminalInputQueueFull
	}
	q.pending[q.next] = TerminalInput{Sequence: q.next, Data: append([]byte(nil), data...)}
	return q.next, nil
}

// EnqueueWait is Enqueue that waits for the host to answer earlier input when the queue is full, so fast typing backs
// up instead of ending the terminal. It returns ErrTerminalInputQueueFull only when done closes first.
func (q *TerminalInputQueue) EnqueueWait(done <-chan struct{}, data []byte) (uint64, error) {
	for {
		sequence, err := q.Enqueue(data)
		if err == nil || q == nil || len(data) == 0 {
			return sequence, err
		}
		q.mu.Lock()
		if len(q.pending) < q.limit {
			q.mu.Unlock()
			continue
		}
		if q.room == nil {
			q.room = make(chan struct{})
		}
		room := q.room
		q.mu.Unlock()
		select {
		case <-room:
		case <-done:
			return 0, ErrTerminalInputQueueFull
		}
	}
}

// freedLocked wakes writers waiting for space. q.mu is held.
func (q *TerminalInputQueue) freedLocked() {
	if q.room != nil {
		close(q.room)
		q.room = nil
	}
}

// WaitEmpty fences a planned transport move after every submitted key has a
// result from the existing input journal. It never resends an uncertain key.
func (q *TerminalInputQueue) WaitEmpty(ctx context.Context) error {
	for {
		q.mu.Lock()
		if len(q.pending) == 0 {
			q.mu.Unlock()
			return nil
		}
		if q.room == nil {
			q.room = make(chan struct{})
		}
		room := q.room
		q.mu.Unlock()
		select {
		case <-room:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// EnqueueMerged is EnqueueWait that adds data to the last input while no link has taken it, so keys typed while the
// network is away take one place in the queue, up to max bytes, and never make their sender wait. A lone Ctrl-C stays
// alone: the host treats it apart.
func (q *TerminalInputQueue) EnqueueMerged(done <-chan struct{}, data []byte, max int) (uint64, error) {
	q.mu.Lock()
	last, ok := q.pending[q.next]
	if ok && q.next > q.taken && string(last.Data) != "\x03" && string(data) != "\x03" && len(last.Data)+len(data) <= max {
		last.Data = append(last.Data, data...)
		q.pending[q.next] = last
		defer q.mu.Unlock()
		return q.next, nil
	}
	q.mu.Unlock()
	return q.EnqueueWait(done, data)
}

// Complete removes input the host has answered, whatever its status.
func (q *TerminalInputQueue) Complete(sequence uint64) {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.pending, sequence)
	if sequence > q.next {
		q.next = sequence
	}
	q.freedLocked()
}

// Owner is the link that must send input queued now, or fallback before any link reconciled. A link replaced by a newer
// one still takes keys already on their way to it; left to the old link they were never sent and the terminal went deaf.
func (q *TerminalInputQueue) Owner(fallback TerminalInputSender) TerminalInputSender {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.owner == nil {
		return fallback
	}
	return q.owner
}

// After is the pending input past sequence, in order.
func (q *TerminalInputQueue) After(sequence uint64) []TerminalInput {
	q.mu.Lock()
	defer q.mu.Unlock()
	var items []TerminalInput
	for pending, item := range q.pending {
		if pending > sequence {
			items = append(items, item)
		}
	}
	slices.SortFunc(items, func(a, b TerminalInput) int { return cmp.Compare(a.Sequence, b.Sequence) })
	if len(items) > 0 {
		q.taken = max(q.taken, items[len(items)-1].Sequence)
	}
	return items
}

// Reconcile settles pending input against the host's last input sequence after
// a reattach. Entries before it were decided by the host, but their answers
// were lost: they are returned as decided and never sent again. The rest are
// returned in order to send again, before any new input: the one at the host's
// sequence (the host answers it from its journal) and every later one.
// Unconfirmed is input a host that does not know this numbering never answered:
// it may be a different shell, so it is not sent again and the user is told.
func (q *TerminalInputQueue) Reconcile(hostSequence uint64, owner TerminalInputSender) (decided, resend, unconfirmed []TerminalInput) {
	if q == nil {
		return nil, nil, nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	defer q.freedLocked()
	q.owner, q.taken = owner, q.next // what is resent goes as it went
	for sequence, item := range q.pending {
		if sequence < hostSequence {
			decided = append(decided, item)
			delete(q.pending, sequence)
		} else {
			resend = append(resend, item)
		}
	}
	slices.SortFunc(decided, func(a, b TerminalInput) int { return cmp.Compare(a.Sequence, b.Sequence) })
	slices.SortFunc(resend, func(a, b TerminalInput) int { return cmp.Compare(a.Sequence, b.Sequence) })
	first := q.next + 1
	if len(resend) > 0 {
		first = resend[0].Sequence
	}
	if first > hostSequence+1 {
		// The host does not know this numbering (a new attachment); numbering continues from the host's sequence.
		for _, item := range resend {
			delete(q.pending, item.Sequence)
		}
		unconfirmed, resend = resend, nil
		q.next = hostSequence
	} else if hostSequence > q.next {
		q.next = hostSequence
	}
	return decided, resend, unconfirmed
}

// TerminalInputUnconfirmed is the launch notice code for input a reattach could not confirm.
const TerminalInputUnconfirmed = "input_unconfirmed"

// TerminalRecordingFromHere is the launch notice code for a --record attach to a terminal that already ran unrecorded.
const TerminalRecordingFromHere = "recording_from_here"

// ConnectRequest describes what the user asked to connect to.
type ConnectRequest struct {
	Machine string
	// Credential is the current Paperboat client-session access credential.
	Credential config.Credential
	// TerminalSessionID is the immutable server catalog ID. It is required for
	// terminal connections; pb creates a fresh session before resolving.
	TerminalSessionID string
	// ResolvedMachine carries a machine catalog entry the caller has already
	// resolved. When set, the resolver skips its own target lookup round trips
	// and proceeds directly to the connection descriptor.
	ResolvedMachine *ResolvedMachine
	// CreateTerminalSession asks the resolver to create a durable terminal
	// session and issue its connection descriptor in one round trip. It is
	// mutually exclusive with TerminalSessionID.
	CreateTerminalSession *TerminalSessionCreate
	// ControlPlaneUnavailable is the daemon's report that Paperboat is unreachable: a new terminal then opens from the
	// host's rules at once instead of after a request timeout.
	ControlPlaneUnavailable bool
}

// ResolvedMachine is a machine catalog entry the caller resolved before
// requesting a connection descriptor.
type ResolvedMachine struct {
	ID            string
	Name          string
	State         string
	Generation    uint64
	EnvironmentID string // the daemon's snapshot carries it; an offline terminal needs it without asking Paperboat
}

// TerminalSessionCreate describes the durable terminal session the resolver
// should create while issuing the connection descriptor.
type TerminalSessionCreate struct {
	CWD            string
	Name           string
	IdempotencyKey string
	// OfflineSessionID re-opens a session an earlier offline connect made (OfflineTerminalPrefix): only the host holds
	// it, so Paperboat is not asked and the host's create-or-get returns the running session.
	OfflineSessionID string
	// Record: the client starts the shell itself, recorded; the server must not start one first.
	Record bool
}

// ConnectInfo is what the resolver hands back to the tunnel + session layers.
type ConnectInfo struct {
	Workspace string
	// TargetKind is "machine" for the enrolled machine resolved by the catalog.
	TargetKind        string
	MachineID         string
	Machine           string
	MachineState      string
	MachineGeneration uint64
	// Local is true when this resolves to a local development target.
	Local bool
	// Terminal is the helper WebSocket attach descriptor returned by paperboat-server's
	// pre-connect broker.
	Terminal     *TerminalTarget
	FileTransfer *FileTransferTarget
	// TerminalSession describes the durable session the resolver created or
	// selected. It is populated when the resolver created the session as part
	// of a create-and-connect round trip.
	TerminalSession *TerminalSessionInfo
}

// TerminalSessionInfo carries the durable terminal session the resolver
// created or selected.
type TerminalSessionInfo struct {
	ID             string
	Name           string
	EvictedSession *api.TerminalSession
}

// AuthTarget is short-lived, scoped auth material returned by the broker.
type AuthTarget struct {
	Method    string
	Ticket    string
	Token     string
	ExpiresAt string
	Scopes    []string
	// ResourceID is the authoritative machine-access grant shared by the
	// operation credential and signed native network scope.
	ResourceID     string
	UsageSessionID string
	// Offline opens the stream without a credential for the host to admit from its own signed scopes, because Paperboat
	// could not be reached.
	Offline bool
}

// TerminalTarget is the client-safe environment WebSocket endpoint returned
// by the broker. It carries scoped terminal auth, not
// raw machine addresses, SSH credentials, or tunnel control tokens.
type TerminalTarget struct {
	// LoginUser is the OS user an SSH stream will log in as (OpenSSH %r); the host checks it against the machine's
	// Remote Login before sshd does. Empty when unknown.
	LoginUser string
	// Workspace is the team a credential-free (offline/standing-rule) launch asks its ENV layers from; empty means the
	// machine's own. The server checks the actor's exec grant in it before any layer is delivered.
	Workspace     string
	Protocol      string
	EnvironmentID string
	Auth          AuthTarget
	SessionID     string
	SessionName   string // what its person calls the terminal; the host names a recording of it by this
	CWD           string
	// Debug requests connection-scoped runtime diagnostics for the local
	// status bar. It is never sent to the control plane or remote shell.
	Debug bool
	// Env is local-terminal environment forwarded on attach (TERM, COLORTERM,
	// ...) so the remote PTY spawns with the client's terminal capabilities.
	// Applied by the Paperboat host runtime when the PTY (re)starts.
	Env map[string]string
	// Cols/Rows seed the remote PTY size at attach time so retained history
	// replays at the local geometry instead of the server default until the
	// first resize lands.
	Cols uint16
	Rows uint16
	// RestartIfNotRunning is true only for the initial user-requested attach.
	// Transport reconnects must observe an exited session and its final status.
	RestartIfNotRunning bool
	// Record attaches only to a recorded terminal: the host starts the shell recorded, or records a running one from
	// here, or refuses. Like RestartIfNotRunning it is for the first attach, never a redial.
	Record bool
	// ReplayHistory controls whether an attach should emit retained terminal
	// history. Reconnects suppress it because the local session already has it.
	ReplayHistory bool
	AfterSequence int
	SequenceSink  func(int)
	// OutputSink, if set, is told of every read: its length, and the output sequence it ends at (0 when the read is
	// not the session's output or its end is unknown).
	OutputSink    func(n int, end uint64)
	ReplayGapSink func(requested, earliest, latest uint64)
	// LaunchWarningSink receives launch notices from the target, such as
	// "environment_pending". The terminal started regardless.
	LaunchWarningSink func(codes []string)
	// InputAttachmentID is stable across transport reconnects. The host uses it
	// as part of the durable input idempotency key; it is never a transport
	// stream identifier and is safe to reuse after a detached stream is closed.
	InputAttachmentID string
	InputQueue        *TerminalInputQueue
	// InputOwner names one pb connect across redials (see localdaemon input owners); empty elsewhere.
	InputOwner string
	// ResumeSecret is the host's current secret for this attachment, kept by the daemon (never sent to the CLI, never
	// logged). Resume makes the attach use it, with the previous access session, instead of a credential.
	ResumeSecret []byte
	Resume       bool
}

// Shared reports a role-scoped session attachment. Runtime authorization remains
// authoritative; this metadata only selects the client interaction behavior.
func (t *TerminalTarget) Shared() bool {
	return t != nil && len(t.Auth.Scopes) == 1 && (t.Auth.Scopes[0] == "terminal:view" || t.Auth.Scopes[0] == "terminal:control")
}

func (t *TerminalTarget) ViewOnly() bool {
	return t != nil && len(t.Auth.Scopes) == 1 && t.Auth.Scopes[0] == "terminal:view"
}

type FileTransferTarget struct {
	Endpoint             string
	SourceMachineID      string
	DestinationMachineID string
	InitiatingUserID     string
	Auth                 AuthTarget
	Policy               api.FileTransferPolicy
}

// MachineResolver resolves an enrolled machine to connect info.
type MachineResolver interface {
	Resolve(ctx context.Context, req ConnectRequest) (ConnectInfo, error)
}
