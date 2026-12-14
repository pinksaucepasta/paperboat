//go:build linux

package statedir

import "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"

func platformBase() string { return usermode.LinuxSystemBase }
func platformRun() string  { return "/run/paperboat" }

// rootOnlyGroup: no group-writable system directory is accepted on Linux (/run, /var/lib are root:root 0755).
func rootOnlyGroup(uint32) bool { return false }
