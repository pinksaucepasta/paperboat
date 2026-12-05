//go:build darwin || linux

package hostruntimecmd

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

// Replaced by tests.
var (
	strayExecutable = processExecutable
	strayUnit       = processUnit
	straySignal     = func(pid int, signal syscall.Signal) error { return syscall.Kill(pid, signal) }
	strayAnswers    = func(path string) bool {
		connection, err := net.DialTimeout("unix", path, 200*time.Millisecond)
		if err == nil {
			connection.Close()
		}
		return err == nil
	}
	strayOwnExecutable = os.Executable
	strayStopWait      = 5 * time.Second
)

// stopStrayHostd stops the process still serving the fixed hostd socket when this generation starts fresh: no
// generation answered the handover, so no unit owns it (pb-pair-us, 2026-12-05: a hostd left running outside its unit
// by an earlier update kept the socket and every later install failed readiness). It is stopped, by PID, only when it
// runs as this account from this account's install folder; anything else is reported for the person to stop.
func stopStrayHostd(active *hostdproto.ActiveSocketError) error {
	own, err := strayOwnExecutable()
	if err != nil {
		return runtimeFailure("hostd could not find its own executable to check the process serving "+active.Path, err)
	}
	folder := filepath.Dir(filepath.Dir(own)) // <install folder>/bin/pb
	executable, exeErr := strayExecutable(active.PID)
	executable = strings.TrimSuffix(executable, " (deleted)") // an update replaced its file after it started
	if exeErr != nil || active.PID <= 1 || active.PID == os.Getpid() || active.UID != os.Geteuid() ||
		!strings.HasPrefix(executable, folder+string(filepath.Separator)) {
		return runtimeFailure(fmt.Sprintf("hostd socket %s is served by process %d (uid %d, executable %q) that is not a Paperboat hostd of this account; stop that process, then run pb install again",
			active.Path, active.PID, active.UID, executable), exeErr)
	}
	if unit := strayUnit(active.PID); strings.HasPrefix(unit, "paperboat-hostd-") {
		// A unit's own hostd is that unit's to stop: killed here, its unit would restart it into the same socket.
		return runtimeFailure(fmt.Sprintf("hostd socket %s is served by process %d of unit %s, which did not hand it over; stop that unit (systemctl stop %s), then run pb install again",
			active.Path, active.PID, unit, unit))
	}
	for _, signal := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		if err := straySignal(active.PID, signal); err != nil && !errors.Is(err, syscall.ESRCH) {
			return runtimeFailure(fmt.Sprintf("hostd could not stop the stray process %d serving %s", active.PID, active.Path), err)
		}
		for deadline := time.Now().Add(strayStopWait); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if !strayAnswers(active.Path) {
				return nil
			}
		}
	}
	return runtimeFailure(fmt.Sprintf("the stray process %d still serves %s after SIGKILL; stop it, then run pb install again", active.PID, active.Path))
}
