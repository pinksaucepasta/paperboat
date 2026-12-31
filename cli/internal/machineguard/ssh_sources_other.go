//go:build linux || windows

package machineguard

import (
	"context"
	"errors"
	"net"
)

var errNoSSHSources = errors.New("managed SSH needs no source from the guard here: this system binds all of 127/8")

var (
	bindSSHSource   = func() (net.Listener, int, error) { return nil, 0, errNoSSHSources }
	applySSHSources = func(context.Context, string) error { return errNoSSHSources }
)
