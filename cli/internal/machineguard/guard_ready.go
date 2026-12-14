package machineguard

import (
	"os"
	"time"
)

// An install waits guardAttemptTimeout for the machine guard's pipe after the scheduled task was run and, when it
// has not come, stops and runs the task again, up to guardStartAttempts times. On a machine whose cores are all busy
// the first start of the guard can get no CPU at all (winpool-6, one spinner per core: 5 of 5 fresh installs, the
// process existed for 56 s at 0 CPU and the pipe never appeared, then 'open \\.\pipe\PaperboatMachineGuard: The
// system cannot find the file specified' and a rollback that failed on the guard's image), while a restart under the same
// load answered in 2 s once its image was warm. The cause (spark/guard-blocked-diag.md): the BelowNormal cold loader
// crawls through page faults of the 99 MB image, and a 20 s attempt with an /End killed each start before it finished.
// So the task runs at Normal priority, the image is read once before it is registered (warmGuardImage), and one
// attempt gets a minute; a second attempt follows only when the first still shows no pipe.
var (
	// shortcut: two attempts must fit the 4 min elevated activation (elevation.RuntimeActivationDuration), so an
	// attempt cannot outlast the guard's own CA start-up (guardTrustTimeout) as the Unix wait does; revisit with that budget.
	guardAttemptTimeout = time.Minute
	guardStartAttempts  = 2
)

// removeGuardImage removes the guard's pb.exe during a rollback. The task was just ended and Windows keeps the image
// locked (access denied / sharing violation) until the process is gone, so a refusal is retried for a bounded time.
var removeGuardFile = os.Remove

// macpool-6 at load 13-21: a 10 s wait with 500 ms probes timed out and rolled back a rev12->rev15 update that
// passes idle.
// The guard used to open its control socket only after its rules and its local CA (up to guardTrustTimeout); it now
// opens it after the rules, but the budget stays (an older guard being replaced still waits for its CA).
const (
	guardTrustTimeout   = 2 * time.Minute
	guardProbeTimeout   = 2 * time.Second
	guardReadyStability = 300 * time.Millisecond
)
