package terminalprotocol

// A machine reports its terminals to the server. The report lists at most MaxListedTerminals and leaves out the oldest
// ones that are over; beside them it names up to MaxDeletedTerminals it has just deleted, in state "deleted".
const (
	MaxListedTerminals  = 1024
	MaxDeletedTerminals = 100
)

// ReportLeavesOut reports whether a machine that lists this many terminals, not counting the deleted ones it names, may
// have more. A terminal missing from such a report is not known to be gone.
func ReportLeavesOut(listed int) bool { return listed >= MaxListedTerminals }
