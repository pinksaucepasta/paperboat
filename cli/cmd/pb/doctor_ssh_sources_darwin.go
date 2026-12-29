//go:build darwin

package main

import (
	"context"

	doctorpkg "github.com/pinksaucepasta/paperboat/cli/internal/doctor"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// Only macOS needs the machine guard to add the managed SSH source addresses; Linux and Windows route all of 127/8. The
// check has the guard add one, as a session does; it goes again when the connection closes.
func doctorSSHSourceProbes() []doctorpkg.Probe {
	return []doctorpkg.Probe{{Code: "managed_ssh_sources", Run: func(ctx context.Context) doctorpkg.Check {
		client, err := machineguard.Connect(ctx, machineguard.DefaultSocket())
		if err != nil {
			return doctorSSHSourcesCheck(err, nil)
		}
		defer client.Close()
		return doctorSSHSourcesCheck(nil, client.SetSSHSources(ctx, wire.LoopbackSources()[:1]))
	}}}
}
