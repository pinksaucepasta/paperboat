package supervisor

import (
	"errors"
	"strings"
)

// sessionsReasonLimit bounds the reason in a "sessions failed" line (the host child reads lines of at most 1 KiB).
const sessionsReasonLimit = 512

// SessionsAnswerLine is paperboatd's answer to the host child's "sessions" request (contract A1): "sessions ok", or
// "sessions failed <reason>" with the start's own error on one line, so hostd reports the real cause at once.
func SessionsAnswerLine(err error) string {
	if err == nil {
		return "sessions ok\n"
	}
	reason := strings.Join(strings.Fields(err.Error()), " ")
	if len(reason) > sessionsReasonLimit {
		reason = strings.ToValidUTF8(reason[:sessionsReasonLimit], "") // drops a character cut in two
	}
	return "sessions failed " + reason + "\n"
}

// ParseSessionsAnswer reads a SessionsAnswerLine; ok is false for any other line.
func ParseSessionsAnswer(line string) (answer error, ok bool) {
	line = strings.TrimSpace(line)
	if line == "sessions ok" {
		return nil, true
	}
	if reason, found := strings.CutPrefix(line, "sessions failed "); found {
		return errors.New("the Paperboat service could not start the sessions process: " + reason), true
	}
	return nil, false
}
