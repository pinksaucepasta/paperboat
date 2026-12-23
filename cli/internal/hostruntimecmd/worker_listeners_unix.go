//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
)

// hostdListeners are the sockets one hostd generation serves. Only two outlive a generation: the worker's loopback
// runtime listener and the fixed handover socket (socket + ".handover"); both pass to the next generation over the
// handover socket, so an update or reinstall never leaves the runtime address unbound. lifecycle is this
// generation's own socket (HostdPrivateSocket): its worker and this host child are its only clients.
type hostdListeners struct {
	socket    string
	runtime   *os.File
	lifecycle *net.UnixListener
	handover  *net.UnixListener
	committed []*os.File
}

// HostdPrivateSocket is the lifecycle socket of the hostd generation running in this process.
func HostdPrivateSocket(socket string) string { return socket + "." + strconv.Itoa(os.Getpid()) }

// dialHandover takes the runtime listener from the generation serving the handover socket. Nothing answering there
// means there is no running generation, and this one binds fresh sockets.
func (l *hostdListeners) dialHandover(ctx context.Context, token []byte) (*hostdproto.Handover, error) {
	handover, files, err := hostdproto.DialHandover(ctx, hostdproto.HandoverPath(l.socket), os.Geteuid(), token, 1)
	if errors.Is(err, hostdproto.ErrNoHandover) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	l.runtime = files[0]
	return handover, nil
}

// announceInherited has the host keep the address of the listener a running generation handed over.
func (l *hostdListeners) announceInherited() error {
	if l.runtime == nil {
		return nil
	}
	listener, err := net.FileListener(l.runtime)
	if err != nil {
		return runtimeFailure("the inherited runtime listener is not a listening socket", err)
	}
	return errors.Join(os.Setenv(hostruntime.ListenAddressEnv, listener.Addr().String()), listener.Close())
}

// bindRuntime binds the loopback listener the worker inherits, or checks the inherited one is bound to the runtime
// address.
func (l *hostdListeners) bindRuntime(host hostdHost) error {
	addresser, ok := host.(interface{ RuntimeAddress() string })
	if !ok {
		return nil
	}
	address := addresser.RuntimeAddress()
	if !hostruntime.LoopbackAddress(address) {
		return runtimeFailure("hostd runtime address is not a loopback address")
	}
	if l.runtime != nil {
		listener, err := net.FileListener(l.runtime)
		if err != nil {
			return runtimeFailure("the inherited runtime listener is not a listening socket", err)
		}
		bound := listener.Addr().String()
		if err := listener.Close(); err != nil {
			return runtimeFailure("the inherited runtime listener check could not finish", err)
		}
		if bound != address {
			return runtimeFailure("the inherited runtime listener is bound to " + bound + ", not " + address)
		}
		return nil
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return runtimeFailure("hostd could not bind the runtime address "+address, err)
	}
	l.runtime, err = listenerFile(listener.(*net.TCPListener))
	return errors.Join(err, listener.Close())
}

// bind binds this generation's lifecycle socket and, without a handover, the handover socket too. A fresh start
// also removes private sockets left by generations that died without exiting.
func (l *hostdListeners) bind(server *hostdproto.Server, fresh bool) (err error) {
	if fresh {
		removeStalePrivateSockets(l.socket)
	}
	if l.lifecycle, err = server.Listen(HostdPrivateSocket(l.socket)); err != nil || !fresh {
		return err
	}
	l.handover, err = server.Listen(hostdproto.HandoverPath(l.socket))
	return err
}

// removeStalePrivateSockets removes the private sockets (and their .workloads) nobody answers on: a generation
// still draining after a handover keeps its own.
func removeStalePrivateSockets(socket string) {
	matches, _ := filepath.Glob(socket + ".[0-9]*")
	for _, match := range matches {
		info, err := os.Lstat(match)
		if err != nil || info.Mode()&os.ModeSocket == 0 {
			continue
		}
		connection, err := net.DialTimeout("unix", match, 200*time.Millisecond)
		if err == nil {
			_ = connection.Close()
			continue
		}
		if errors.Is(err, syscall.ECONNREFUSED) {
			_ = os.Remove(match)
		}
	}
}

// commit takes the handover socket from the old generation once this one's worker serves, checking it is bound to
// its expected path. The old generation then stops accepting and drains.
func (l *hostdListeners) commit(handover *hostdproto.Handover) error {
	files, err := handover.Commit(1)
	if err != nil {
		return err
	}
	defer closeHandoverFiles(files)
	expected := hostdproto.HandoverPath(l.socket)
	listener, err := net.FileListener(files[0])
	adopted, ok := listener.(*net.UnixListener)
	if err != nil || !ok || adopted.Addr().String() != expected {
		if listener != nil {
			_ = listener.Close()
		}
		return runtimeFailure("the inherited listener for "+expected+" is not that socket", err)
	}
	// Like a freshly bound socket, remove the path on a normal exit.
	adopted.SetUnlinkOnClose(true)
	l.handover = adopted
	return nil
}

func (l *hostdListeners) startFiles() []*os.File {
	if l.runtime == nil {
		return nil
	}
	return []*os.File{l.runtime}
}

// commitFiles is a descriptor of the handover listener, made once and closed with the listeners.
func (l *hostdListeners) commitFiles() []*os.File {
	file, err := listenerFile(l.handover)
	if err != nil {
		return nil // ServeHandover refuses to start a handover without it
	}
	l.committed = []*os.File{file}
	return l.committed
}

// stopAccepting closes this generation's copy of the handover listener without removing the path the next
// generation now serves. Connections already accepted keep running.
func (l *hostdListeners) stopAccepting() {
	l.handover.SetUnlinkOnClose(false)
	_ = l.handover.Close()
}

func (l *hostdListeners) close() error {
	var result error
	for _, listener := range []*net.UnixListener{l.lifecycle, l.handover} {
		if listener != nil {
			if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				result = errors.Join(result, err)
			}
		}
	}
	if l.runtime != nil {
		result = errors.Join(result, l.runtime.Close())
	}
	return errors.Join(result, closeHandoverFiles(l.committed))
}

// watchSuccessor calls gone once nobody answers on the handover socket the next generation took over: paperboatd
// stopped that generation on purpose, and a draining one it cannot see must not keep serving or holding files.
func watchSuccessor(ctx context.Context, path string, gone func()) {
	ticker := time.NewTicker(successorPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		connection, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			_ = connection.Close()
			continue
		}
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			gone()
			return
		}
	}
}

// handoverToken is what generations show each other on the handover socket. Each run's capability token lives only
// in memory, so the shared one is a file in hostd's owner-only state directory; the socket also checks the peer UID.
func handoverToken(stateDir string) ([]byte, error) {
	path := filepath.Join(stateDir, "handover.token")
	if file, err := os.Open(path); err == nil {
		token, readErr := io.ReadAll(io.LimitReader(file, 33))
		_ = file.Close()
		if readErr == nil && len(token) == 32 {
			return token, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, runtimeFailure("hostd could not read its handover token "+path, err)
	}
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		return nil, err
	}
	// A missing or damaged file is replaced whole (rename), and read back so two starts at once agree on one token.
	if err := atomicfile.Write(path, token, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1, Volatile: true}); err != nil {
		return nil, runtimeFailure("hostd could not write its handover token "+path, err)
	}
	written, err := os.ReadFile(path)
	if err != nil || len(written) != 32 {
		return nil, runtimeFailure("hostd could not read back its handover token "+path, err)
	}
	return written, nil
}

// listenerFile duplicates a listener's descriptor without TCPListener.File,
// whose Fd (called by os/exec and SCM_RIGHTS sends) would switch the socket,
// shared with every process holding it, to blocking mode.
func listenerFile(listener syscall.Conn) (*os.File, error) {
	raw, err := listener.SyscallConn()
	if err != nil {
		return nil, err
	}
	duplicate := -1
	var dupErr error
	if err := raw.Control(func(fd uintptr) { duplicate, dupErr = unix.FcntlInt(fd, unix.F_DUPFD_CLOEXEC, 0) }); err != nil {
		return nil, err
	}
	if dupErr != nil {
		return nil, dupErr
	}
	return os.NewFile(uintptr(duplicate), "hostd-listener"), nil
}

func closeHandoverFiles(files []*os.File) error {
	var result error
	for _, file := range files {
		result = errors.Join(result, file.Close())
	}
	return result
}
