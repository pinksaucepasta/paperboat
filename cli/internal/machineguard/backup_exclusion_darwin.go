//go:build darwin

package machineguard

import (
	"context"
	"log/slog"
	"os/exec"
	"time"
)

// excludeFromBackups marks the folder of the root's key, on the folder itself, so Time Machine never copies the key. Not doing it
// must not keep local access down.
func excludeFromBackups(ctx context.Context, directory string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if output, err := exec.CommandContext(ctx, "/usr/bin/tmutil", "addexclusion", directory).CombinedOutput(); err != nil {
		slog.Warn("the local HTTPS key could not be left out of Time Machine backups", "error", err, "output", string(output))
	}
}
