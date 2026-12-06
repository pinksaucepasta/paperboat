//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// A Paperboat remote shell need not inherit a desktop's user-bus variables. Point this read-only query at the
// current UID's native runtime directory and bus when the bus exists; its permissions are the user's own choice.
func prepareConfigServiceQuery(query *exec.Cmd) {
	if os.Geteuid() == 0 {
		return // root's config sync is a system unit (service.UserServiceRoot): no user bus.
	}
	root := filepath.Join("/run/user", strconv.Itoa(os.Geteuid()))
	if info, err := os.Stat(filepath.Join(root, "bus")); err != nil || info.Mode()&os.ModeSocket == 0 {
		diagnosticlog.TryWarn("config service query runs without the user bus", "reason", "no user bus socket")
		return
	}
	query.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+root, "DBUS_SESSION_BUS_ADDRESS=unix:path="+filepath.Join(root, "bus"))
}
