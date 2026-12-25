package terminalprotocol

// A machine reports its terminals to the server. The report lists at most MaxListedTerminals and leaves out the oldest
// ones that are over; beside them it names up to MaxDeletedTerminals it has just deleted, in state "deleted".
// A terminal missing from a report is not known to be gone.
const (
	MaxListedTerminals  = 1024
	MaxDeletedTerminals = 100
)
