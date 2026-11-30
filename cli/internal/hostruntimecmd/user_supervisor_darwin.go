package hostruntimecmd

import "context"

// startUserSupervisorDetached is only reached on Linux without systemd; macOS always has launchd.
func startUserSupervisorDetached(context.Context, string) error { return nil }
