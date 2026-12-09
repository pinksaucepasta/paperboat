//go:build darwin || linux

package availability

import (
	"context"
	"errors"
	"net"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostservice"
)

// NewHostClient on Unix asks paperboatd over the channel it gave the host child (hostservice.DialSupervisor); there
// is no host-service socket. The path argument is unused on Unix (Windows names its pipe).
func NewHostClient(_ string, timeout time.Duration) (*HostClient, error) {
	if timeout <= 0 {
		return nil, ErrInvalid
	}
	return &HostClient{timeout: timeout}, nil
}

// dialSupervisor is a variable so tests hand over their own connection.
var dialSupervisor = func() (net.Conn, error) { return hostservice.DialSupervisor() }

func dialAvailabilityHostService(ctx context.Context, _ string, _ time.Duration) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return dialSupervisor()
}

// closeAvailabilityHostServiceWrite tells the service the request is complete. A service that answered and closed
// before this runs has nothing left to hear: macOS then reports ENOTCONN from shutdown, while the buffered
// response is still readable, so it is not a failure.
func closeAvailabilityHostServiceWrite(connection net.Conn) error {
	err := connection.(interface{ CloseWrite() error }).CloseWrite()
	if errors.Is(err, syscall.ENOTCONN) {
		return nil
	}
	return err
}
