//go:build darwin

package hostruntimecmd

import (
	"context"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const isDarwin = true

// noServiceManager is false on macOS: launchd always runs paperboatd.
func noServiceManager() bool { return false }

// loginShell is the account's UserShell from Directory Services, or /bin/zsh.
func loginShell(name string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/usr/bin/dscl", ".", "-read", "/Users/"+name, "UserShell").Output()
	if err == nil {
		if _, value, ok := strings.Cut(strings.TrimSpace(string(output)), ":"); ok && filepath.IsAbs(strings.TrimSpace(value)) {
			return strings.TrimSpace(value)
		}
	}
	return "/bin/zsh"
}

// startContainerSSHD: macOS has no container mode; sshd is the system's.
func startContainerSSHD(context.Context, bool, io.Writer) map[string]string { return nil }
