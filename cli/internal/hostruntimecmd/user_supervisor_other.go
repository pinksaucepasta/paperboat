//go:build !darwin && !linux

package hostruntimecmd

import "context"

// RemoveUserSupervisor does nothing: only Linux without systemd runs the detached supervisor.
func RemoveUserSupervisor(context.Context) error { return nil }
