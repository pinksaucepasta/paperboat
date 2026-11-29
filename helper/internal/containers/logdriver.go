package containers

import (
	"context"
	"os"
	"strings"
)

// journalSocket is where systemd-journald listens; Docker's journald driver writes to it.
var journalSocket = "/run/systemd/journal/socket"

// journaldAvailable reports whether the Docker daemon has the journald log driver and the host runs journald. Any
// doubt answers false: the caller then uses rotated json-file logs, so a start never fails over logging.
func journaldAvailable(ctx context.Context) bool {
	if info, err := os.Stat(journalSocket); err != nil || info.Mode()&os.ModeSocket == 0 {
		return false
	}
	out, err := docker(ctx, "info", "--format", "{{json .Plugins.Log}}")
	return err == nil && strings.Contains(string(out), `"journald"`)
}

// logDriverArgs keeps relay and edge logs past a container restart or recreate. With journald they land in the host
// journal (find them with `journalctl -t paperboat-edge` or `journalctl CONTAINER_NAME=<name>`; the driver also adds
// CONTAINER_ID and IMAGE_NAME), which rotates by itself; `docker logs` still works through Docker's dual logging.
// Without journald, json-file with rotation bounds disk use.
func logDriverArgs(journald bool, capability string) []string {
	if capability == "tunnel" {
		capability = "edge"
	}
	if journald {
		return []string{"--log-driver", "journald", "--log-opt", "tag=paperboat-" + capability}
	}
	return []string{"--log-driver", "json-file", "--log-opt", "max-size=50m", "--log-opt", "max-file=5"}
}
