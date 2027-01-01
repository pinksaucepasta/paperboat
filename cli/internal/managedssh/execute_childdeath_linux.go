//go:build linux

package managedssh

import (
	"os/exec"
	"runtime"
	"syscall"
)

// bindChildToParent makes the kernel kill the native tool when pb dies, so a retry never races a transfer that outlived
// its pb. Pdeathsig fires when the thread that started the child exits, so the thread stays locked until release.
func bindChildToParent(command *exec.Cmd) (started, release func()) {
	runtime.LockOSThread()
	if command.SysProcAttr == nil {
		command.SysProcAttr = &syscall.SysProcAttr{}
	}
	command.SysProcAttr.Pdeathsig = syscall.SIGKILL
	return func() {}, runtime.UnlockOSThread
}
