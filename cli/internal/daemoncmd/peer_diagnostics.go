package daemoncmd

import "time"

// peerDiagnosticsTimeout bounds one request to hostd.
const peerDiagnosticsTimeout = 5 * time.Second
