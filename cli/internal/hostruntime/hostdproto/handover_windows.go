//go:build windows

package hostdproto

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"time"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// Generation handover on Windows: the steps of handover_unix.go. A pipe cannot carry a socket, so the old generation
// duplicates the runtime listener into the new generation's process with WSADuplicateSocket and sends the protocol
// info it returns; the new one opens the same socket from it (WSASocket with FROM_PROTOCOL_INFO): Winsock's way to
// share a socket between processes (Microsoft "Shared Sockets"; Go's net/file_windows.go dupSocket uses the same pair
// within one process). The socket then never closes across an update, so no connection is refused and none waiting
// in its queue is reset. Unlike Unix, only one process at a time can accept on it: a socket's I/O completion port
// association belongs to the socket, not the handle (Go's net/fd_windows.go dup disassociates before sharing), so
// only acceptance moves at commit and connections wait in the queue meanwhile.
//
// Wire, on one connection to the old generation's handover pipe, whose DACL admits only SYSTEM, Administrators and
// the enrolled owner:
//
//	new -> old: 32-byte installation token
//	old -> new: 'S' + the runtime listener's WSAPROTOCOL_INFOW, duplicated for the pipe client's process
//	new -> old: 'C' once its worker is ready (started, not accepting)
//	old -> new: 'C' once its worker stopped accepting and released the socket (accepted work keeps running)
//	new -> old: 'A' once its worker accepts on the socket; the old generation then drains and exits.
//
// A new generation that fails before its 'C' leaves the old one serving. No 'A' within handoverAckTimeout of the
// old one's 'C': the old one accepts again and keeps serving.

// handoverAckTimeout is a ceiling: the new worker has started every component before its commit and only starts
// accepting after it, which takes milliseconds. It was 5 s while the bind waited for the components that call the
// control plane; a slow control plane then made the old generation take the address back before the new one bound
// it ("address already in use", the install timed out: a Windows test VM, 2026-11-12, staging server).
const handoverAckTimeout = time.Minute

// SharedSocketBytes is the size of the protocol info a shared socket is opened from (WSAPROTOCOL_INFOW).
const SharedSocketBytes = int(unsafe.Sizeof(windows.WSAProtocolInfo{}))

// ShareSocket duplicates a socket (a listener's file) for process pid and returns the protocol info that process
// opens it from (OpenSharedSocket).
func ShareSocket(file *os.File, pid uint32) ([]byte, error) {
	raw, err := file.SyscallConn()
	if err != nil {
		return nil, err
	}
	var info windows.WSAProtocolInfo
	var shareErr error
	if err := raw.Control(func(fd uintptr) { shareErr = windows.WSADuplicateSocket(windows.Handle(fd), pid, &info) }); err != nil {
		return nil, err
	}
	if shareErr != nil {
		return nil, causedFailure{message: "the socket could not be shared with process " + strconv.FormatUint(uint64(pid), 10), cause: shareErr}
	}
	return bytes.Clone(unsafe.Slice((*byte)(unsafe.Pointer(&info)), SharedSocketBytes)), nil
}

// OpenSharedSocket opens the socket another process shared with this one (ShareSocket); the caller owns the handle.
func OpenSharedSocket(shared []byte) (windows.Handle, error) {
	var info windows.WSAProtocolInfo
	if len(shared) != SharedSocketBytes {
		return windows.InvalidHandle, ErrInvalidFrame
	}
	copy(unsafe.Slice((*byte)(unsafe.Pointer(&info)), SharedSocketBytes), shared)
	// FROM_PROTOCOL_INFO (-1) for the family, type and protocol, as Go's net/file_windows.go dupSocket.
	handle, err := windows.WSASocket(-1, -1, -1, &info, 0, windows.WSA_FLAG_OVERLAPPED|windows.WSA_FLAG_NO_HANDLE_INHERIT)
	if err != nil {
		return windows.InvalidHandle, causedFailure{message: "the shared socket could not be opened", cause: err}
	}
	return handle, nil
}

// ReleaseListener stops accepting on a listener whose socket another process accepts on next, and gives up this
// process's I/O completion port association: it belongs to the socket, so until it is released the next process
// cannot accept there (its CreateIoCompletionPort fails). It closes listener; the socket stays open in its other
// holders, so connections wait in its queue.
func ReleaseListener(listener *net.TCPListener) error {
	_ = listener.SetDeadline(time.Now()) // ends the pending accept, which keeps the association busy
	var err error
	retry := time.NewTicker(time.Millisecond) // the serving goroutine's accept holds the listener for a moment
	defer retry.Stop()
	for deadline := time.Now().Add(2 * time.Second); ; <-retry.C {
		// File disassociates the listener before it duplicates it (Go's net/fd_windows.go dup); the duplicate is
		// associated again when it is made, so its Fd releases that too before it closes.
		var file *os.File
		if file, err = listener.File(); err == nil {
			file.Fd()
			err = file.Close()
			break
		}
		if time.Now().After(deadline) {
			err = causedFailure{message: "the listener could not be released for the next process", cause: err}
			break
		}
	}
	return errors.Join(err, listener.Close())
}

// HandoverConfig is the old generation's side: Listener is the handover pipe it serves now, Share duplicates the
// runtime listener for the process id taking over (SharedSocketBytes of protocol info), StopAccepting has its worker
// stop accepting on it and Resume has it accept again.
type HandoverConfig struct {
	Token         []byte
	Listener      func() net.Listener
	Share         func(pid uint32) ([]byte, error)
	StopAccepting func(context.Context) error
	Resume        func(context.Context) error
}

// ServeHandover answers new generations until one completes the handover, and returns nil then.
func ServeHandover(ctx context.Context, config HandoverConfig) error {
	if len(config.Token) != installationTokenBytes || config.Listener == nil || config.Share == nil || config.StopAccepting == nil || config.Resume == nil {
		return ErrSocketConfig
	}
	for {
		listener := config.Listener()
		stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
		connection, err := listener.Accept()
		stop()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return causedFailure{message: "hostd handover pipe accept failed", cause: err}
		}
		stopped, err := serveHandoverOne(ctx, connection, config)
		_ = connection.Close()
		if err == nil {
			return nil
		}
		if stopped {
			// The new generation took the commit and did not acknowledge: serve again.
			if resumeErr := config.Resume(ctx); resumeErr != nil {
				return causedFailure{message: "hostd could not serve again after a failed handover", cause: errors.Join(err, resumeErr)}
			}
		}
	}
}

func serveHandoverOne(ctx context.Context, connection net.Conn, config HandoverConfig) (stopped bool, _ error) {
	if err := connection.SetDeadline(time.Now().Add(handoverStepTimeout)); err != nil {
		return false, err
	}
	token := make([]byte, installationTokenBytes)
	if _, err := io.ReadFull(connection, token); err != nil {
		return false, err
	}
	if subtle.ConstantTimeCompare(token, config.Token) != 1 {
		return false, ErrUnauthorized
	}
	pid, err := pipeClientProcessID(connection)
	if err != nil {
		return false, err
	}
	shared, err := config.Share(pid)
	if err != nil {
		return false, err
	}
	if len(shared) != SharedSocketBytes {
		return false, ErrSocketConfig
	}
	if err := writeAll(connection, append([]byte{handoverStart}, shared...)); err != nil {
		return false, err
	}
	if err := expectHandoverByte(connection, handoverCommit, handoverCommitTimeout); err != nil {
		return false, err
	}
	if err := config.StopAccepting(ctx); err != nil {
		return true, err
	}
	if err := connection.SetDeadline(time.Now().Add(handoverStepTimeout)); err != nil {
		return true, err
	}
	if err := writeAll(connection, []byte{handoverCommit}); err != nil {
		return true, err
	}
	return true, expectHandoverByte(connection, handoverAck, handoverAckTimeout)
}

// pipeClientProcessID is the process at the other end of an accepted handover pipe connection (go-winio's pipe
// connection exposes its handle).
func pipeClientProcessID(connection net.Conn) (uint32, error) {
	pipe, ok := connection.(interface{ Fd() uintptr })
	if !ok {
		return 0, ErrSocketConfig
	}
	var pid uint32
	if err := windows.GetNamedPipeClientProcessId(windows.Handle(pipe.Fd()), &pid); err != nil {
		return 0, causedFailure{message: "hostd handover pipe client could not be identified", cause: err}
	}
	return pid, nil
}

// Handover is the new generation's side of one handover connection.
type Handover struct{ connection net.Conn }

// DialHandover authenticates to the generation serving path and returns the runtime listener's protocol info,
// duplicated for this process (OpenSharedSocket). ErrNoHandover means no generation serves it.
func DialHandover(ctx context.Context, path string, token []byte) (*Handover, []byte, error) {
	if len(token) != installationTokenBytes || !validPipePath(path) {
		return nil, nil, ErrSocketConfig
	}
	dialCtx, cancel := context.WithTimeout(ctx, handoverStepTimeout)
	defer cancel()
	connection, err := winio.DialPipeContext(dialCtx, path)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return nil, nil, ErrNoHandover
	}
	if err != nil {
		return nil, nil, causedFailure{message: "hostd handover pipe connection failed", cause: err}
	}
	h := &Handover{connection: connection}
	shared, err := h.start(token)
	if err != nil {
		return nil, nil, errors.Join(err, h.Close())
	}
	return h, shared, nil
}

func (h *Handover) start(token []byte) ([]byte, error) {
	if err := h.connection.SetDeadline(time.Now().Add(handoverStepTimeout)); err != nil {
		return nil, err
	}
	if err := writeAll(h.connection, token); err != nil {
		return nil, causedFailure{message: "hostd handover token could not be written", cause: err}
	}
	reply := make([]byte, 1+SharedSocketBytes)
	if _, err := io.ReadFull(h.connection, reply); err != nil {
		return nil, causedFailure{message: "hostd handover listener could not be received", cause: err}
	}
	if reply[0] != handoverStart {
		return nil, ErrInvalidFrame
	}
	return reply[1:], nil
}

// Commit asks the old generation to stop accepting, runs bind once it has (bind has the new worker accept on the
// shared listener, within handoverAckTimeout), and acknowledges. A bind error is returned without the
// acknowledgement, so the old generation serves again.
func (h *Handover) Commit(bind func() error) error {
	if err := h.connection.SetDeadline(time.Now().Add(handoverStepTimeout)); err != nil {
		return err
	}
	if err := writeAll(h.connection, []byte{handoverCommit}); err != nil {
		return causedFailure{message: "hostd handover commit could not be written", cause: err}
	}
	if err := expectHandoverByte(h.connection, handoverCommit, handoverStepTimeout); err != nil {
		return causedFailure{message: "the running hostd generation did not stop accepting", cause: err}
	}
	if err := bind(); err != nil {
		return err
	}
	// The activation may have run longer than the commit's step deadline.
	if err := h.connection.SetDeadline(time.Now().Add(handoverStepTimeout)); err != nil {
		return err
	}
	if err := writeAll(h.connection, []byte{handoverAck}); err != nil {
		return causedFailure{message: "hostd handover acknowledgement could not be written", cause: err}
	}
	return nil
}

func (h *Handover) Close() error { return h.connection.Close() }
