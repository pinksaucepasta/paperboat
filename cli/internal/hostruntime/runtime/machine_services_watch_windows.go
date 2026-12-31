package runtime

import "time"

// Windows walks the TCP table with a process lookup per listener, so the interval is longer than
// Linux's; a just-started service waits at most that long, and a browser request for it refreshes early.
const machineServicesWatchInterval = 15 * time.Second
