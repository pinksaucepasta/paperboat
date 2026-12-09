//go:build windows

package hostruntimecmd

import (
	"context"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// Windows pieces of the shared paperboatd that P6 owns or replaces. L9 removes this file at integration where P6
// provides them.

// RunForeground: `pb daemon --foreground` is a Linux container command. TODO(l9-p3): main.go stops calling it.
func RunForeground(_ context.Context, _, stderr io.Writer) int {
	fmt.Fprintln(stderr, "pb daemon --foreground is only available on Linux")
	return 2
}

func foregroundRunning() bool        { return false }
func foregroundSupervisorSeen() bool { return false }

// listenAdmin is paperboatd's admin pipe (P4's ListenPipe).
func listenAdmin() (net.Listener, error) { return adminapi.ListenPipe() }

// workClient talks to the host child's work pipe. TODO(l9-p6): check the pipe server is the login user's process.
func workClient(statedir.Install) (*localapi.Client, error) {
	return localapi.NewClient(statedir.WorkPipe, 5*time.Second)
}

// accountRecord is the install record for another login user (set-user): the account's SID. TODO(l9-p6).
func accountRecord(name string, current statedir.Install) (statedir.Install, error) {
	return statedir.Install{}, fmt.Errorf("set-user on Windows: TODO(l9-p6)")
}
