package errorreport

import "github.com/getsentry/sentry-go"

// NewReporterOn is a reporter that hands every event to transport, for another package's test that needs to see what
// was sent (no network, no sampling, no logs or metrics).
func NewReporterOn(transport sentry.Transport) *Reporter {
	return newSignalReporter("https://public@example.invalid/1", "test", transport, false, false, 0)
}
