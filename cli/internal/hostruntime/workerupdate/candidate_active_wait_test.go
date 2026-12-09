package workerupdate

import "time"

func init() {
	// A candidate that never answers fails after the wait: keep every test's wait short.
	candidateActiveWait, candidateActivePoll = 100*time.Millisecond, time.Millisecond
}
