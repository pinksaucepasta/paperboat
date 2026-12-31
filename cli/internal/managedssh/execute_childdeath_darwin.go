//go:build darwin

package managedssh

import (
	"os/exec"
	"strconv"
	"syscall"
)

// parentWatchdog ends the native tool when pb dies. macOS has no kernel parent-death signal for a child that
// does not cooperate (the native tool is not ours to arm), so a detached shell outlives a SIGKILLed pb: its input ends
// at the moment pb does, and it sends the tool SIGTERM. A line on it says that the tool has ended first.
const parentWatchdog = `read done || kill -TERM "$1"`

// bindChildToParent returns started, which Execute calls once the tool runs, and release, which it defers.
func bindChildToParent(command *exec.Cmd) (started, release func()) {
	release = func() {}
	return func() {
		watchdog := exec.Command("/bin/sh", "-c", parentWatchdog, "sh", strconv.Itoa(command.Process.Pid))
		watchdog.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		alive, err := watchdog.StdinPipe() // close-on-exec: only pb holds it
		if err != nil || watchdog.Start() != nil {
			return
		}
		release = func() {
			_, _ = alive.Write([]byte("\n"))
			_ = watchdog.Wait()
		}
	}, func() { release() }
}
