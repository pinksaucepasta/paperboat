package terminalprotocol

// A machine reports its terminals to the server. The report lists at most MaxListedTerminals and leaves out the oldest
// ones that are over; beside them it names up to MaxDeletedTerminals it has just deleted, in state "deleted".
const (
	MaxListedTerminals  = 1024
	MaxDeletedTerminals = 100
)

// ReportLeavesOut reports whether the machine may have more terminals than a report with this many entries. One missing
// from it is not known to be gone. The deleted ones count too: a list can hold a terminal that is just being deleted, and
// counting a named one only costs another round.
func ReportLeavesOut(entries int) bool { return entries >= MaxListedTerminals }
