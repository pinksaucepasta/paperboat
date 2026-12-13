//go:build darwin

package hostruntimecmd

import (
	"context"
	"io"
	"os/exec"
	"strings"
	"time"
)

const isDarwin = true

// noServiceManager is false on macOS: launchd always runs paperboatd.
func noServiceManager() bool { return false }

// accountShell is the account's UserShell from Directory Services, or "" (resolveUserShell validates it).
func accountShell(name string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/usr/bin/dscl", ".", "-read", "/Users/"+name, "UserShell").Output()
	if err != nil {
		return ""
	}
	_, value, _ := strings.Cut(strings.TrimSpace(string(output)), ":")
	return strings.TrimSpace(value)
}

// startContainerSSHD: macOS has no container mode; sshd is the system's.
func startContainerSSHD(context.Context, bool, io.Writer) map[string]string { return nil }
