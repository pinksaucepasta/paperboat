//go:build darwin || linux || windows

package localdaemon

import "github.com/pinksaucepasta/paperboat/cli/internal/errorreport"

// AcceptReports sends the error-reporting envelopes of a CLI process that is exiting with this daemon's own reporter,
// so that process does not wait for the network. It forwards only to the daemon's own backend.
func (s *diagnosticService) AcceptReports(envelopes [][]byte) error {
	return errorreport.Current().AcceptHandoff(envelopes)
}
