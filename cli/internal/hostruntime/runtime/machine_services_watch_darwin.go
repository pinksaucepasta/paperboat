package runtime

import "time"

// macOS lists listeners by running lsof twice per pass, so the interval is long to keep an idle
// machine idle.
const machineServicesWatchInterval = 10 * time.Second
