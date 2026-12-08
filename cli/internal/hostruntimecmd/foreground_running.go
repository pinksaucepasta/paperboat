package hostruntimecmd

import "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"

// ForegroundRunning reports a pb daemon --foreground supervisor running on this machine (a container).
func ForegroundRunning() bool { return foregroundRunning() }

// InContainerMode is this process under, or beside, a pb daemon --foreground supervisor: started by it
// (usermode.Env), or run in the same container without that variable (docker exec pb login). It keys on the
// supervisor's lock, which every process in the container sees.
func InContainerMode() bool { return usermode.ForegroundChild() || foregroundSupervisorSeen() }
