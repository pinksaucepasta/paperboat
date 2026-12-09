package adminapi

import (
	"context"
	"errors"
	"net"
)

// Stubs for P4 (admin socket) so P2 compiles; L9 removes this file at integration.

// ListenUnix opens statedir.AdminSocket() (root-owned 0755 RunDir, socket 0666). TODO(l9-p4).
func ListenUnix() (net.Listener, error) { return nil, errors.New("adminapi.ListenUnix: TODO(l9-p4)") }

// Serve answers admin requests on l until ctx ends, checking each caller's role from kernel peer credentials
// before calling sup. TODO(l9-p4).
func Serve(ctx context.Context, l net.Listener, sup Supervisor) error {
	<-ctx.Done()
	return l.Close()
}
