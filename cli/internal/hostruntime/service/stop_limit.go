package service

import "time"

// PaperboatdStopLimit is how long paperboatd's Windows service may take to stop before it ends anyway (StopPending
// with wait hints until then). paperboatd's own stop, the host child's drain plus its grace (hostruntimecmd
// stopHost), fits inside it, so the service manager never kills the host child mid-drain.
const PaperboatdStopLimit = 80 * time.Second
