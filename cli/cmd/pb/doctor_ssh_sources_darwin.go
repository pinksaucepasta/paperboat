//go:build darwin

package main

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"time"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// Only macOS needs the machine guard for the managed SSH source addresses; Linux and Windows bind all of 127/8. The check
// connects through the guard as a session does, to a listener of its own instead of sshd.
func doctorSSHSourceProbes() []doctorpkg.Probe {
	return []doctorpkg.Probe{{Code: "managed_ssh_sources", Run: func(ctx context.Context) doctorpkg.Check {
		sources := &machineguard.SSHSources{}
		defer sources.Close()
		if !sources.Available(ctx) {
			return doctorSSHSourcesCheck(false, nil)
		}
		return doctorSSHSourcesCheck(true, trySSHSource(ctx, sources))
	}}}
}

func trySSHSource(ctx context.Context, sources *machineguard.SSHSources) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return err
	}
	defer listener.Close()
	want := wire.LoopbackSources()[0]
	connect, err := sources.Socket(ctx, want, uint16(listener.Addr().(*net.TCPAddr).Port))
	if err != nil {
		return err
	}
	conn, err := connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = listener.SetDeadline(time.Now().Add(2 * time.Second))
	accepted, err := listener.AcceptTCP()
	if err != nil {
		return err
	}
	defer accepted.Close()
	if got := accepted.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap(); got != want {
		return fmt.Errorf("a connection that should arrive from %s arrived from %s", want, netip.Addr(got))
	}
	return nil
}
