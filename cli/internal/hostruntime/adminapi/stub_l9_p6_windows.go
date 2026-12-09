//go:build windows

package adminapi

import "net"

// ListenPipe is P4's admin pipe (FIRST_PIPE_INSTANCE, client token check). Stub; removed at integration.
func ListenPipe() (net.Listener, error) { return nil, ErrUnavailable }
