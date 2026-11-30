package reporting

import "github.com/pinksaucepasta/paperboat/shared/redact"

// ErrorMessage is err's text as it may be reported: its cause in the programs' own words and its IP addresses, with
// credentials, email addresses, home directory user names, resource names and other values replaced
// (redact.ErrorText). It is "" without an error, or when Error panics. Every export filter applies redact.ErrorText
// again.
func ErrorMessage(err error) string { return redact.ErrorText(RawErrorText(err)) }

// RawErrorText is err's own text, which must not leave the process: it is only the input of redact.ErrorText.
func RawErrorText(err error) (text string) {
	if err == nil {
		return ""
	}
	// A broken Error must not interrupt the caller or hide the failure.
	defer func() {
		if recover() != nil {
			text = ""
		}
	}()
	return err.Error()
}
