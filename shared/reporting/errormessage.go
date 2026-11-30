package reporting

import (
	"errors"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/redact"
)

// maxRawErrorText is where RawErrorText stops adding causes; redact.ErrorText reads no further.
const maxRawErrorText = 4096

// ErrorMessage is err's text as it may be reported: its cause in the programs' own words and its IP addresses, with
// credentials, email addresses, home directory user names, resource names and other values replaced
// (redact.ErrorText). It is "" without an error, or when Error panics. Every export filter applies redact.ErrorText
// again.
func ErrorMessage(err error) string { return redact.ErrorText(RawErrorText(err)) }

// RawErrorText is err's own text, followed by that of every cause it wraps and leaves out of its own text. It must
// not leave the process: it is only the input of redact.ErrorText.
func RawErrorText(err error) (text string) {
	if err == nil {
		return ""
	}
	// A broken Error or Unwrap must not interrupt the caller or hide the failure; what was read before it stays.
	defer func() { _ = recover() }()
	text = err.Error()
	// A wrapper such as an HTTP response status may print only its own words and keep the cause to Unwrap.
	cause := errors.Unwrap(err)
	for depth := 0; cause != nil && depth < MaxErrorChain && len(text) < maxRawErrorText; depth++ {
		if own := cause.Error(); own != "" && !strings.Contains(text, own) {
			text += ": " + own
		}
		cause = errors.Unwrap(cause)
	}
	return text
}
