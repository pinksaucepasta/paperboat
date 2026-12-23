package execprocess

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/envinject"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

var (
	ErrInvalid = errors.New("invalid exec request")
	// ErrWorkingDirectory is an invalid request whose working directory does not exist or lies outside the machine's workspace
	// root. It matches ErrInvalid, and is its own identity so the user can be told which rule refused (X-17).
	ErrWorkingDirectory error = workingDirectoryError{}
	ErrConflict               = errors.New("exec operation id conflict")
	ErrCapacity               = errors.New("exec capacity reached")
	// ErrMessageTooLarge: one remote message (a stdin write, a start request) exceeds MaxMessageBytes. Not a capacity
	// condition: shrink the message.
	ErrMessageTooLarge   = errors.New("exec message exceeds the bridge limit")
	ErrNotFound          = errors.New("exec operation not found")
	ErrReplayUnavailable = errors.New("exec event replay unavailable")
	// ErrInputGap: a stdin chunk starts after the bytes the execution has received, so a sender that lost bytes in a
	// cut connection resent from too late. The execution is not given input out of order.
	ErrInputGap          = errors.New("exec stdin resent from a later offset than the execution received")
	ErrUpdateInProgress  = errors.New("exec admission is fenced for update")
	ErrUpdateUnavailable = errors.New("exec update admission unavailable")
)

const (
	StateAuthorized State = "authorized"
	StateStarting   State = "starting"
	StateRunning    State = "running"
	StateExited     State = "exited"
	StateSignaled   State = "signaled"
	StateCanceled   State = "canceled"
	StateFailed     State = "failed"

	maximumProcessEnvironmentEntries    = 272
	maximumProcessEnvironmentEntryBytes = 128 + 1 + 32_767
	maximumProcessEnvironmentBytes      = 320 << 10
)

type State string

type Request struct {
	OperationID string            `json:"operation_id"`
	Argv        []string          `json:"argv"`
	CWD         string            `json:"cwd"`
	Environment map[string]string `json:"environment,omitempty"`
	Timeout     time.Duration     `json:"timeout,omitempty"`
	PTY         bool              `json:"pty"`
	Dimensions  pty.Dimensions    `json:"dimensions,omitempty"`
}

type Result struct {
	Code     int       `json:"code"`
	Signal   string    `json:"signal,omitempty"`
	ExitedAt time.Time `json:"exited_at"`
}

type Snapshot struct {
	OperationID  string     `json:"operation_id"`
	State        State      `json:"state"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	Result       *Result    `json:"result,omitempty"`
	ErrorCode    string     `json:"error_code,omitempty"`
	NextSequence uint64     `json:"next_sequence"`
	// Recording is set while the owner records the command (pb exec --json reports it).
	Recording *recordings.State `json:"recording,omitempty"`
}

type Event struct {
	Sequence       uint64  `json:"sequence"`
	Stream         string  `json:"stream"`
	StreamSequence uint64  `json:"stream_sequence,omitempty"`
	Data           []byte  `json:"data,omitempty"`
	State          State   `json:"state,omitempty"`
	Result         *Result `json:"result,omitempty"`
	ErrorCode      string  `json:"error_code,omitempty"`
}

type Config struct {
	WorkspaceRoot      string
	BaseEnvironment    []string
	ManagedEnvironment func(context.Context) ([]string, error)
	MaximumActive      int
	MaximumOperations  int
	ReplayBytes        int
	ChunkBytes         int
	CancelGrace        time.Duration
	Clock              func() time.Time
	Store              *store.Store
	Retention          time.Duration
	// DetachedLinger is how long a command with no attached client keeps
	// running; it outlasts the client's reattach window (pb exec: ~30 s).
	DetachedLinger time.Duration
	// Recordings records the commands started with recordings.WithRequest; nil records none.
	Recordings *recordings.Service
}

type Manager struct {
	config            Config
	mu                sync.Mutex
	operations        map[string]*Execution
	order             []string
	active            int
	updateTransaction string
	changed           chan struct{}
}

type Execution struct {
	launchEnvironment []string
	manager           *Manager
	request           Request
	hash              [sha256.Size]byte

	// inputMu orders stdin and counts the bytes the process has received: a sender that reattaches after a cut
	// connection resends from its journal and the prefix already received is dropped (WriteAt).
	inputMu     sync.Mutex
	inputBytes  uint64
	inputClosed bool

	mu              sync.Mutex
	state           State
	startedAt       *time.Time
	result          *Result
	errorCode       string
	events          []Event
	streamSequences map[string]uint64
	eventBytes      int
	earliest        uint64
	next            uint64
	wake            chan struct{}
	done            chan struct{}
	doneOnce        sync.Once
	process         process
	cancelRequested bool
	waitErr         error
	readers         map[uint64]uint64
	nextReader      uint64
	linger          *time.Timer
	// delivered is the first sequence no reader has taken yet: output before it has reached a
	// client at least once and may be dropped from the replay buffer; output at or after it has not
	// and is never dropped, so the producer waits instead.
	delivered uint64
	// abort is closed when the execution is being canceled or has finished; a producer waiting for
	// a reader gives up then.
	abort     chan struct{}
	abortOnce sync.Once
	// recording is set before the process starts and only then; nil when the command is not recorded.
	recording atomic.Pointer[recordings.ExecRecording]
}

type Reader struct {
	execution *Execution
	id        uint64
	mu        sync.Mutex
	next      uint64
	closed    bool
}

type process interface {
	Start(context.Context) error
	Write([]byte) (int, error)
	CloseInput() error
	Signal(pty.Signal) error
	Resize(pty.Dimensions) error
	Wait(context.Context) (Result, error)
	Terminate(context.Context, time.Duration) (Result, error)
}

type persistenceFailure struct{ cause error }

func (*persistenceFailure) Error() string           { return "exec operation result persistence failed" }
func (e *persistenceFailure) Unwrap() error         { return e.cause }
func (*persistenceFailure) DiagnosticStage() string { return "lifecycle" }
func (*persistenceFailure) DiagnosticCode() string  { return "exec_persistence_failed" }

type commandExitFailure struct{}

func (commandExitFailure) Error() string { return "user command exited unsuccessfully" }

var environmentKey = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]*$`)

const persistencePrefix = "exec:"

func NewPersistent(ctx context.Context, config Config) (*Manager, error) {
	if ctx == nil {
		return nil, ErrInvalid
	}
	if config.MaximumActive == 0 {
		config.MaximumActive = 32
	}
	if config.MaximumOperations == 0 {
		config.MaximumOperations = 1024
	}
	if config.ReplayBytes == 0 {
		config.ReplayBytes = 1 << 20
	}
	if config.ChunkBytes == 0 {
		// One pipe read becomes one framed message through the host's processes (session owner, hostd, worker) and the
		// tunnel. Measured on a quiet pair at 0 ms: 32 KiB gave 10.9 MB/s, 128 KiB 16, 192 KiB 16.3, and the largest
		// terminal frame (256 KiB) only 5.5: 128 KiB keeps a wide margin below that cliff.
		config.ChunkBytes = 128 << 10
	}
	if config.CancelGrace == 0 {
		config.CancelGrace = 2 * time.Second
	}
	if config.Retention == 0 {
		config.Retention = time.Hour
	}
	if config.DetachedLinger == 0 {
		config.DetachedLinger = time.Minute
	}
	if config.Clock == nil {
		config.Clock = func() time.Time { return time.Now().UTC() }
	}
	root, err := filepath.EvalSymlinks(config.WorkspaceRoot)
	if err != nil || !filepath.IsAbs(root) || config.MaximumActive < 1 || config.MaximumActive > 1024 || config.MaximumOperations < config.MaximumActive || config.MaximumOperations > 1<<20 || config.ReplayBytes < 64<<10 || config.ReplayBytes > 64<<20 || config.ChunkBytes < 1024 || config.ChunkBytes > 1<<20 || config.CancelGrace < 0 || config.CancelGrace > time.Minute || config.DetachedLinger < 0 || config.DetachedLinger > time.Hour || config.Retention <= 0 || config.Retention > 7*24*time.Hour || !validBaseEnvironment(config.BaseEnvironment) {
		return nil, ErrInvalid
	}
	config.WorkspaceRoot = filepath.Clean(root)
	config.BaseEnvironment = append([]string(nil), config.BaseEnvironment...)
	manager := &Manager{config: config, operations: make(map[string]*Execution), changed: make(chan struct{})}
	if config.Store != nil {
		if err := manager.load(ctx); err != nil {
			return nil, err
		}
	}
	return manager, nil
}

func (m *Manager) Start(ctx context.Context, request Request) (ExecutionService, bool, error) {
	if ctx == nil {
		return nil, false, ErrInvalid
	}
	request, hash, err := m.validate(request)
	if err != nil {
		return nil, false, err
	}
	m.mu.Lock()
	if existing := m.operations[request.OperationID]; existing != nil {
		if existing.hash != hash {
			m.mu.Unlock()
			return nil, false, ErrConflict
		}
		m.mu.Unlock()
		return existing, true, nil
	}
	if m.updateTransaction != "" {
		m.mu.Unlock()
		return nil, false, ErrUpdateInProgress
	}
	if m.active >= m.config.MaximumActive {
		m.mu.Unlock()
		return nil, false, ErrCapacity
	}
	for len(m.operations) >= m.config.MaximumOperations && len(m.order) > 0 {
		oldest := m.order[0]
		m.order = m.order[1:]
		delete(m.operations, oldest)
	}
	if len(m.operations) >= m.config.MaximumOperations {
		m.mu.Unlock()
		return nil, false, ErrCapacity
	}
	if m.config.Store != nil {
		record, inserted, reserveErr := m.config.Store.ReserveOperation(ctx, persistencePrefix+request.OperationID, hash[:], m.config.Clock().Add(m.config.Retention))
		if reserveErr != nil {
			m.mu.Unlock()
			return nil, false, reserveErr
		}
		if !inserted {
			if !bytes.Equal(record.RequestHash, hash[:]) {
				m.mu.Unlock()
				return nil, false, ErrConflict
			}
			recovered, recoverErr := m.executionFromRecord(ctx, record)
			if recoverErr != nil {
				m.mu.Unlock()
				return nil, false, recoverErr
			}
			m.operations[request.OperationID] = recovered
			m.order = append(m.order, request.OperationID)
			m.mu.Unlock()
			return recovered, true, nil
		}
	}
	execution := &Execution{launchEnvironment: LaunchEnvironment(ctx), manager: m, request: request, hash: hash, state: StateAuthorized, earliest: 1, next: 1, wake: make(chan struct{}), done: make(chan struct{}), abort: make(chan struct{}), streamSequences: make(map[string]uint64), readers: make(map[uint64]uint64)}
	execution.linger = time.AfterFunc(m.config.DetachedLinger, execution.abandon)
	m.operations[request.OperationID] = execution
	m.active++
	m.mu.Unlock()
	if record := recordings.RequestFrom(ctx); record != nil {
		// A rule recording that cannot start leaves the command unrecorded, as a terminal's; one asked for is never
		// skipped silently.
		if err := execution.startRecording(*record); err != nil && record.Trigger == recordings.TriggerManual {
			code := wire.ErrorUnavailable
			if errors.Is(err, recordings.ErrStorage) {
				code = wire.ErrorStorage
			}
			execution.finish(ctx, StateFailed, Result{ExitedAt: m.config.Clock()}, code)
			return execution, false, nil
		}
	}
	go execution.run(context.WithoutCancel(ctx))
	return execution, false, nil
}

// BeginUpdate fences new operations and waits for every already admitted exec
// to finish naturally. A canceled wait releases the fence so a failed update
// attempt cannot strand exec admission.
func (m *Manager) BeginUpdate(ctx context.Context, transactionID string) error {
	if m == nil || ctx == nil || !validUpdateTransactionID(transactionID) {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	if m.updateTransaction != "" {
		if m.updateTransaction == transactionID && m.active == 0 {
			m.mu.Unlock()
			return nil
		}
		m.mu.Unlock()
		return ErrUpdateInProgress
	}
	m.updateTransaction = transactionID
	m.mu.Unlock()

	releaseFence := func() {
		m.mu.Lock()
		if m.updateTransaction == transactionID {
			m.updateTransaction = ""
		}
		m.mu.Unlock()
	}
	if err := m.WaitIdle(ctx); err != nil {
		releaseFence()
		return err
	}
	if err := ctx.Err(); err != nil {
		releaseFence()
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		if m.updateTransaction == transactionID {
			m.updateTransaction = ""
		}
		return err
	}
	if m.updateTransaction != transactionID || m.active != 0 {
		return ErrUpdateInProgress
	}
	return nil
}

// EndUpdate reopens exec admission after the matching update transaction.
func (m *Manager) EndUpdate(transactionID string) error {
	if m == nil || !validUpdateTransactionID(transactionID) {
		return ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.updateTransaction == "" {
		return nil
	}
	if m.updateTransaction != transactionID {
		return ErrUpdateInProgress
	}
	m.updateTransaction = ""
	return nil
}

// WaitIdle waits until all currently admitted operations finish. Callers that
// need a durable admission fence should use BeginUpdate instead.
func (m *Manager) WaitIdle(ctx context.Context) error {
	if m == nil || ctx == nil {
		return ErrInvalid
	}
	for {
		m.mu.Lock()
		if m.active == 0 {
			m.mu.Unlock()
			return nil
		}
		changed := m.changed
		m.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (m *Manager) signalChangedLocked() {
	close(m.changed)
	m.changed = make(chan struct{})
}

func (m *Manager) Get(operationID string) (ExecutionService, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	execution := m.operations[operationID]
	if execution == nil {
		return nil, ErrNotFound
	}
	return execution, nil
}

// ActiveSnapshots returns the identity-bearing executions which must survive
// a coordination-worker replacement. Completed retained history is excluded.
func (m *Manager) ActiveSnapshots() []Snapshot {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	executions := make([]*Execution, 0, len(m.operations))
	for _, execution := range m.operations {
		executions = append(executions, execution)
	}
	m.mu.Unlock()
	result := make([]Snapshot, 0, len(executions))
	for _, execution := range executions {
		snapshot := execution.Snapshot()
		if !terminalState(snapshot.State) {
			result = append(result, snapshot)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].OperationID < result[j].OperationID })
	return result
}

func (m *Manager) validate(request Request) (Request, [sha256.Size]byte, error) {
	if !validID(request.OperationID) || len(request.Argv) == 0 || len(request.Argv) > 64 || request.Timeout < 0 || request.Timeout > 24*time.Hour || request.PTY && (request.Dimensions.Columns == 0 || request.Dimensions.Rows == 0) || !request.PTY && request.Dimensions != (pty.Dimensions{}) {
		return Request{}, [sha256.Size]byte{}, ErrInvalid
	}
	total := 0
	for index, arg := range request.Argv {
		total += len(arg)
		if index == 0 && arg == "" || len(arg) > 4096 || total > 64<<10 || strings.ContainsRune(arg, '\x00') {
			return Request{}, [sha256.Size]byte{}, ErrInvalid
		}
	}
	cwd, err := filepath.EvalSymlinks(request.CWD)
	if err != nil || !filepath.IsAbs(cwd) || !within(m.config.WorkspaceRoot, cwd) {
		return Request{}, [sha256.Size]byte{}, ErrWorkingDirectory
	}
	request.CWD = filepath.Clean(cwd)
	if len(request.Environment) > 128 {
		return Request{}, [sha256.Size]byte{}, ErrInvalid
	}
	envTotal := 0
	envNames := make(map[string]struct{}, len(request.Environment))
	for key, value := range request.Environment {
		envTotal += len(key) + len(value)
		if !environmentKey.MatchString(key) || len(value) > 4096 || envTotal > 64<<10 || strings.ContainsRune(value, '\x00') {
			return Request{}, [sha256.Size]byte{}, ErrInvalid
		}
		folded := envinject.FoldName(key)
		if _, duplicate := envNames[folded]; duplicate {
			return Request{}, [sha256.Size]byte{}, ErrInvalid
		}
		envNames[folded] = struct{}{}
	}
	canonical, err := json.Marshal(request)
	if err != nil {
		return Request{}, [sha256.Size]byte{}, ErrInvalid
	}
	return request, sha256.Sum256(canonical), nil
}

func (e *Execution) Write(data []byte) (int, error) {
	return e.WriteContext(context.Background(), data)
}

// WriteAt gives the process the part of data at and after the bytes it already received: data starts at
// stdin byte offset. A chunk entirely received before is a no-op; one that starts later than the received count is
// ErrInputGap.
func (e *Execution) WriteAt(ctx context.Context, offset uint64, data []byte) error {
	e.inputMu.Lock()
	defer e.inputMu.Unlock()
	if offset > e.inputBytes {
		return ErrInputGap
	}
	skip := e.inputBytes - offset
	if skip >= uint64(len(data)) {
		return nil
	}
	_, err := e.writeLocked(ctx, data[skip:])
	return err
}

// CloseInputAt closes stdin once all bytes before offset were received; closing again is a no-op.
func (e *Execution) CloseInputAt(offset uint64) error {
	e.inputMu.Lock()
	defer e.inputMu.Unlock()
	if offset > e.inputBytes {
		return ErrInputGap
	}
	return e.closeInputLocked()
}

func (e *Execution) closeInputLocked() error {
	if e.inputClosed {
		return nil
	}
	e.mu.Lock()
	process := e.process
	e.mu.Unlock()
	if process == nil {
		return ErrInvalid
	}
	if err := process.CloseInput(); err != nil {
		return err
	}
	e.inputClosed = true
	return nil
}

func (e *Execution) WriteContext(ctx context.Context, data []byte) (int, error) {
	e.inputMu.Lock()
	defer e.inputMu.Unlock()
	return e.writeLocked(ctx, data)
}
func (e *Execution) writeLocked(ctx context.Context, data []byte) (int, error) {
	n, err := e.writeProcess(ctx, data)
	e.inputBytes += uint64(max(n, 0))
	return n, err
}
func (e *Execution) writeProcess(ctx context.Context, data []byte) (int, error) {
	e.mu.Lock()
	process := e.process
	e.mu.Unlock()
	if process == nil {
		return 0, ErrInvalid
	}
	if writer, ok := process.(interface {
		WriteContext(context.Context, []byte) (int, error)
	}); ok {
		return writer.WriteContext(ctx, data)
	}
	return process.Write(data)
}
func (e *Execution) CloseInput() error {
	e.inputMu.Lock()
	defer e.inputMu.Unlock()
	return e.closeInputLocked()
}
func (e *Execution) Signal(signal pty.Signal) error {
	e.mu.Lock()
	process := e.process
	e.mu.Unlock()
	if process == nil {
		return ErrInvalid
	}
	return process.Signal(signal)
}
func (e *Execution) Resize(dimensions pty.Dimensions) error {
	e.mu.Lock()
	process := e.process
	isPTY := e.request.PTY
	e.mu.Unlock()
	if process == nil || !isPTY {
		return ErrInvalid
	}
	if err := process.Resize(dimensions); err != nil {
		return err
	}
	if r := e.recording.Load(); r != nil {
		r.Resize(time.Now(), dimensions.Columns, dimensions.Rows)
	}
	return nil
}

func (e *Execution) Cancel(ctx context.Context) error {
	e.mu.Lock()
	process := e.process
	terminal := terminalState(e.state)
	if !terminal {
		e.cancelRequested = true
	}
	e.mu.Unlock()
	if terminal {
		return nil
	}
	e.stopOutput()
	if process == nil {
		return nil
	}
	result, err := process.Terminate(ctx, e.manager.config.CancelGrace)
	if err == nil {
		e.finish(ctx, StateCanceled, result, "exec_canceled")
	}
	return err
}

func (e *Execution) run(parent context.Context) {
	e.transition(StateStarting, nil, "")
	ctx := parent
	var cancel context.CancelFunc
	if e.request.Timeout > 0 {
		ctx, cancel = context.WithTimeout(parent, e.request.Timeout)
		defer cancel()
	}
	baseEnvironment := mergedEnvironmentLists(e.manager.config.BaseEnvironment, e.launchEnvironment)
	if provider := e.manager.config.ManagedEnvironment; provider != nil {
		managed, environmentErr := provider(ctx)
		if environmentErr != nil || !validBaseEnvironment(managed) {
			if ctx.Err() != nil || errors.Is(environmentErr, context.Canceled) {
				code := "exec_canceled"
				if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(environmentErr, context.DeadlineExceeded) {
					code = "exec_timeout"
				}
				e.finish(parent, StateCanceled, Result{ExitedAt: e.manager.config.Clock()}, code)
				return
			}
			failure := environmentErr
			if failure == nil {
				failure = ErrInvalid
			}
			reportExecutionFailure(parent, "command", "exec_operation_failed", failure)
			e.finish(parent, StateFailed, Result{ExitedAt: e.manager.config.Clock()}, "environment_unavailable")
			return
		}
		baseEnvironment = mergedEnvironmentLists(baseEnvironment, managed)
	}
	if !validBaseEnvironment(mergedEnvironment(baseEnvironment, e.request.Environment)) {
		reportExecutionFailure(parent, "command", "exec_operation_failed", ErrInvalid)
		e.finish(parent, StateFailed, Result{ExitedAt: e.manager.config.Clock()}, "environment_unavailable")
		return
	}
	process, err := newProcess(processConfig{Request: e.request, WorkspaceRoot: e.manager.config.WorkspaceRoot, BaseEnvironment: baseEnvironment, ChunkBytes: e.manager.config.ChunkBytes, Output: e.output})
	if err != nil {
		reportExecutionFailure(parent, "command", "exec_operation_failed", err)
		e.finish(parent, StateFailed, Result{ExitedAt: e.manager.config.Clock()}, "exec_start_failed")
		return
	}
	if e.canceled() || ctx.Err() != nil {
		code := "exec_canceled"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			code = "exec_timeout"
		}
		e.finish(parent, StateCanceled, Result{ExitedAt: e.manager.config.Clock()}, code)
		return
	}
	if err := process.Start(ctx); err != nil {
		if e.canceled() || ctx.Err() != nil {
			code := "exec_canceled"
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				code = "exec_timeout"
			}
			e.finish(parent, StateCanceled, Result{ExitedAt: e.manager.config.Clock()}, code)
			return
		}
		if errors.Is(err, ErrInvalid) || errors.Is(err, pty.ErrInvalidCommand) {
			reportExecutionAttempt(parent, "command", "exec_operation_failed", err)
		} else {
			reportExecutionFailure(parent, "command", "exec_operation_failed", err)
		}
		e.finish(parent, StateFailed, Result{ExitedAt: e.manager.config.Clock()}, "exec_start_failed")
		return
	}
	e.mu.Lock()
	e.process = process
	canceled := e.cancelRequested
	e.mu.Unlock()
	if canceled {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), e.manager.config.CancelGrace+5*time.Second)
		result, terminateErr := process.Terminate(cleanupCtx, e.manager.config.CancelGrace)
		cleanupCancel()
		if terminateErr != nil {
			reportExecutionFailure(parent, "lifecycle", "exec_operation_failed", terminateErr)
			e.finish(parent, StateFailed, Result{ExitedAt: e.manager.config.Clock()}, "exec_cancel_failed")
		} else {
			e.finish(parent, StateCanceled, result, "exec_canceled")
		}
		return
	}
	now := e.manager.config.Clock()
	e.mu.Lock()
	e.startedAt = &now
	e.mu.Unlock()
	e.transition(StateRunning, nil, "")
	result, err := process.Wait(ctx)
	state, code := StateExited, ""
	if ctx.Err() != nil {
		e.stopOutput()
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), e.manager.config.CancelGrace+5*time.Second)
		var terminateErr error
		result, terminateErr = process.Terminate(cleanupCtx, e.manager.config.CancelGrace)
		cleanupCancel()
		if terminateErr != nil {
			state, code = StateFailed, "exec_cancel_failed"
			reportExecutionFailure(parent, "lifecycle", "exec_operation_failed", terminateErr)
		} else {
			state, code = StateCanceled, "exec_timeout"
		}
	} else if e.canceled() {
		state, code = StateCanceled, "exec_canceled"
	} else if err != nil {
		state, code = StateFailed, "exec_wait_failed"
		reportExecutionFailure(parent, "command", "exec_operation_failed", err)
	} else if result.Signal != "" {
		state = StateSignaled
	}
	if err == nil && result.Code != 0 {
		reportExecutionAttempt(parent, "command", "exec_operation_failed", commandExitFailure{})
	}
	e.finish(parent, state, result, code)
}

func (e *Execution) output(stream string, data []byte) {
	if len(data) == 0 {
		return
	}
	if r := e.recording.Load(); r != nil {
		r.Output(time.Now(), data) // never blocks, so the recording sees output before back-pressure holds it
	}
	e.mu.Lock()
	sequence := e.streamSequences[stream]
	e.streamSequences[stream] += uint64(len(data))
	e.appendLocked(Event{Stream: stream, StreamSequence: sequence, Data: append([]byte(nil), data...)})
	// Output nobody has taken yet is never dropped: when the buffer is full of it, the process waits
	// (as a pipe writer does) until a client reads. The wait ends when the command ends: a command with no
	// attached client is abandoned after DetachedLinger (which cancels it and releases this wait through stopOutput),
	// and one that outlives its timeout is canceled the same way.
	for e.eventBytes > e.manager.config.ReplayBytes && len(e.events) > 1 && e.earliest >= e.evictBoundaryLocked() {
		wake := e.wake
		e.mu.Unlock()
		select {
		case <-wake:
		case <-e.abort:
			return
		}
		e.mu.Lock()
		e.evictLocked()
	}
	e.mu.Unlock()
}

// stopOutput releases any producer waiting for a reader; the execution is ending.
func (e *Execution) stopOutput() { e.abortOnce.Do(func() { close(e.abort) }) }

func (e *Execution) transition(state State, result *Result, code string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if terminalState(e.state) {
		return
	}
	e.state, e.errorCode = state, code
	if result != nil {
		copy := *result
		e.result = &copy
	}
	e.appendLocked(Event{State: state, Result: result, ErrorCode: code})
}

func (e *Execution) finish(ctx context.Context, state State, result Result, code string) {
	e.stopOutput()
	e.doneOnce.Do(func() {
		e.endRecording(state, result, code)
		var persistenceErr error
		if e.manager.config.Store != nil {
			snapshot := Snapshot{OperationID: e.request.OperationID, State: state, Result: &result, ErrorCode: code, NextSequence: e.next + 1}
			encoded, marshalErr := json.Marshal(snapshot)
			if marshalErr != nil {
				persistenceErr = marshalErr
			} else {
				persistenceErr = e.manager.config.Store.CompleteOperation(context.Background(), store.OperationResult{OperationID: persistencePrefix + e.request.OperationID, RequestHash: e.hash[:], State: "completed", Result: encoded, ErrorCode: code, CompletedAt: e.manager.config.Clock(), ExpiresAt: e.manager.config.Clock().Add(e.manager.config.Retention)})
			}
			if persistenceErr != nil {
				persistenceErr = &persistenceFailure{cause: persistenceErr}
				errorreport.Current().CaptureFailure(ctx, "paperboatd", "exec", "lifecycle", "exec_persistence_failed", persistenceErr)
				code = "persistence_failed"
			}
		}
		e.transition(state, &result, code)
		e.mu.Lock()
		e.waitErr = persistenceErr
		e.mu.Unlock()
		// The slot is released before done closes: a client that starts its next command as soon as Wait returns
		// must not be refused with ErrCapacity.
		e.manager.mu.Lock()
		e.manager.active--
		e.manager.order = append(e.manager.order, e.request.OperationID)
		e.manager.signalChangedLocked()
		e.manager.mu.Unlock()
		close(e.done)
	})
}

func reportExecutionFailure(ctx context.Context, stage, code string, err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	errorreport.Current().CaptureFailure(ctx, "paperboatd", "exec", stage, code, err)
}

func reportExecutionAttempt(ctx context.Context, stage, code string, err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	errorreport.Current().ObserveFailure(ctx, "paperboatd", "exec", stage, code, err)
}

func (m *Manager) load(ctx context.Context) error {
	records, err := m.config.Store.OperationsWithPrefix(ctx, persistencePrefix, m.config.Clock(), m.config.MaximumOperations)
	if err != nil {
		return err
	}
	for _, record := range records {
		execution, err := m.executionFromRecord(ctx, record)
		if err != nil {
			return err
		}
		m.operations[execution.request.OperationID] = execution
		m.order = append(m.order, execution.request.OperationID)
	}
	return nil
}

func (m *Manager) executionFromRecord(ctx context.Context, record store.OperationResult) (*Execution, error) {
	operationID := strings.TrimPrefix(record.OperationID, persistencePrefix)
	if operationID == record.OperationID || !validID(operationID) || len(record.RequestHash) != sha256.Size {
		return nil, ErrInvalid
	}
	var hash [sha256.Size]byte
	copy(hash[:], record.RequestHash)
	execution := &Execution{manager: m, request: Request{OperationID: operationID}, hash: hash, earliest: 1, next: 1, wake: make(chan struct{}), done: make(chan struct{}), abort: make(chan struct{}), streamSequences: make(map[string]uint64), readers: make(map[uint64]uint64)}
	var snapshot Snapshot
	if record.State == "completed" {
		if json.Unmarshal(record.Result, &snapshot) != nil || snapshot.OperationID != operationID || !terminalState(snapshot.State) || snapshot.Result == nil {
			return nil, ErrInvalid
		}
	} else if record.State == "pending" {
		snapshot = Snapshot{OperationID: operationID, State: StateFailed, Result: &Result{Code: -1, ExitedAt: m.config.Clock()}, ErrorCode: "exec_start_uncertain"}
		encoded, _ := json.Marshal(snapshot)
		if err := m.config.Store.CompleteOperation(ctx, store.OperationResult{OperationID: record.OperationID, RequestHash: record.RequestHash, State: "completed", Result: encoded, ErrorCode: snapshot.ErrorCode, CompletedAt: m.config.Clock(), ExpiresAt: m.config.Clock().Add(m.config.Retention)}); err != nil {
			return nil, err
		}
	} else {
		return nil, ErrInvalid
	}
	if snapshot.NextSequence > 1 {
		execution.earliest = snapshot.NextSequence - 1
		execution.next = execution.earliest
	}
	execution.state, execution.result, execution.errorCode = snapshot.State, snapshot.Result, snapshot.ErrorCode
	execution.appendLocked(Event{State: snapshot.State, Result: snapshot.Result, ErrorCode: snapshot.ErrorCode})
	execution.doneOnce.Do(func() { close(execution.done) })
	return execution, nil
}

func (e *Execution) canceled() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cancelRequested
}

func (e *Execution) appendLocked(event Event) {
	event.Sequence = e.next
	e.next++
	e.events = append(e.events, event)
	e.eventBytes += len(event.Data)
	e.evictLocked()
	e.signalLocked()
}

// evictBoundaryLocked is the first sequence that must stay in the replay buffer: everything before
// it has been read by every attached reader (or, with none attached, by some reader).
func (e *Execution) evictBoundaryLocked() uint64 {
	boundary := e.delivered
	if len(e.readers) > 0 {
		boundary = e.next
		for _, next := range e.readers {
			if next < boundary {
				boundary = next
			}
		}
	}
	return boundary
}

func (e *Execution) evictLocked() {
	boundary := e.evictBoundaryLocked()
	for e.eventBytes > e.manager.config.ReplayBytes && len(e.events) > 1 && e.earliest < boundary {
		e.eventBytes -= len(e.events[0].Data)
		e.events = e.events[1:]
		e.earliest++
	}
}

func (e *Execution) signalLocked() {
	close(e.wake)
	e.wake = make(chan struct{})
}

func validBaseEnvironment(values []string) bool {
	if len(values) > maximumProcessEnvironmentEntries {
		return false
	}
	seen := map[string]bool{}
	total := 0
	for _, entry := range values {
		total += len(entry)
		key, value, ok := strings.Cut(entry, "=")
		folded := envinject.FoldName(key)
		// Base names come from the owner's own environment block, which holds names such as ProgramFiles(x86).
		if !ok || key == "" || strings.ContainsAny(key, "\x00\r\n") || len(entry) > maximumProcessEnvironmentEntryBytes || total > maximumProcessEnvironmentBytes || strings.ContainsRune(value, '\x00') || seen[folded] {
			return false
		}
		seen[folded] = true
	}
	return true
}
func validID(value string) bool {
	if len(value) < 8 || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if r != '-' && r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}
func validUpdateTransactionID(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '_' && r != ':' && r != '-' {
			return false
		}
	}
	return true
}

type workingDirectoryError struct{}

func (workingDirectoryError) Error() string        { return "exec working directory is outside the workspace" }
func (workingDirectoryError) Is(target error) bool { return target == ErrInvalid }

func within(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}
func terminalState(state State) bool {
	return state == StateExited || state == StateSignaled || state == StateCanceled || state == StateFailed
}
func cloneEvent(event Event) Event {
	event.Data = append([]byte(nil), event.Data...)
	if event.Result != nil {
		copy := *event.Result
		event.Result = &copy
	}
	return event
}
func mergedEnvironment(base []string, overrides map[string]string) []string {
	values := map[string]string{}
	canonicalNames := map[string]string{}
	for _, entry := range base {
		key, value, _ := strings.Cut(entry, "=")
		canonicalNames[envinject.FoldName(key)] = key
		values[key] = value
	}
	for key, value := range overrides {
		outputName := key
		if existing := canonicalNames[envinject.FoldName(key)]; existing != "" {
			outputName = existing
		}
		canonicalNames[envinject.FoldName(key)] = outputName
		values[outputName] = value
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, key+"="+values[key])
	}
	return result
}

func mergedEnvironmentLists(base, overrides []string) []string {
	values := make(map[string]string, len(base)+len(overrides))
	canonicalNames := make(map[string]string, len(base)+len(overrides))
	for _, entry := range base {
		key, value, _ := strings.Cut(entry, "=")
		canonicalNames[envinject.FoldName(key)] = key
		values[key] = value
	}
	for _, entry := range overrides {
		key, value, _ := strings.Cut(entry, "=")
		outputName := key
		if existing := canonicalNames[envinject.FoldName(key)]; existing != "" {
			outputName = existing
		}
		canonicalNames[envinject.FoldName(key)] = outputName
		values[outputName] = value
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, key+"="+values[key])
	}
	return result
}

// Shutdown terminates explicit executions only when the native process owner
// stops. Feature worker shutdown never calls this method.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	executions := make([]*Execution, 0, len(m.operations))
	for _, e := range m.operations {
		executions = append(executions, e)
	}
	m.mu.Unlock()
	var result error
	for _, e := range executions {
		result = errors.Join(result, e.Cancel(ctx))
	}
	for _, e := range executions {
		_, err := e.Wait(ctx)
		result = errors.Join(result, err)
	}
	return result
}

func New(config Config) (*Manager, error) {
	return NewPersistent(context.Background(), config)
}
