//go:build darwin || linux

package hostruntimecmd

import (
	"errors"
	"net"
	"os"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
)

// hostdListeners are the sockets hostd serves: its lifecycle socket (the worker and the host child's clients), the
// workloads socket, and the loopback runtime listener the worker inherits.
type hostdListeners struct {
	socket    string
	runtime   *os.File
	lifecycle *net.UnixListener
	workloads *net.UnixListener
}

// bindRuntime binds the loopback listener the worker inherits.
func (l *hostdListeners) bindRuntime(host hostdHost) error {
	addresser, ok := host.(interface{ RuntimeAddress() string })
	if !ok {
		return nil
	}
	address := addresser.RuntimeAddress()
	if !hostruntime.LoopbackAddress(address) {
		return runtimeFailure("hostd runtime address is not a loopback address")
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return runtimeFailure("hostd could not bind the runtime address "+address, err)
	}
	l.runtime, err = listenerFile(listener.(*net.TCPListener))
	return errors.Join(err, listener.Close())
}

// bind binds the lifecycle and workloads sockets.
func (l *hostdListeners) bind(server *hostdproto.Server) (err error) {
	if l.lifecycle, err = server.Listen(l.socket); err != nil {
		return err
	}
	workloads, err := hostdproto.ListenWorkloads(l.socket + ".workloads")
	if err != nil {
		return err
	}
	l.workloads = workloads.(*net.UnixListener)
	return nil
}

func (l *hostdListeners) close() error {
	var result error
	for _, listener := range []*net.UnixListener{l.lifecycle, l.workloads} {
		if listener != nil {
			if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				result = errors.Join(result, err)
			}
		}
	}
	if l.runtime != nil {
		result = errors.Join(result, l.runtime.Close())
	}
	return result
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
