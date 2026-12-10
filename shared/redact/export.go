package redact

import "regexp"

const (
	ipPlaceholder = "<ip>"
	idPlaceholder = "<id>"
)

var (
	// addressCandidate is a run of the characters an address is written with, and its prefix length.
	addressCandidate = regexp.MustCompile(`[0-9A-Fa-f:.\[\]]+(?:/[0-9]{1,3})?`)
	ownIDAnywhere    = regexp.MustCompile(`\b` + ownIDPattern + `\b`)
)

// ExportErrorText is ErrorText for text that leaves the machine for an error tracker: IP addresses (with their port,
// brackets or prefix length) become "<ip>" and the IDs of the programs' own records (ownID) become "<id>". Local
// diagnostics keep both through ErrorText, as they help the person debugging on that machine; a tracker's operator
// has no use for them, and one placeholder (not a stable pseudonym) keeps one issue from splitting per address.
// ExportErrorText of its own result is itself, and ErrorText leaves both placeholders alone.
func ExportErrorText(text string) string {
	text = ownIDAnywhere.ReplaceAllString(ErrorText(text), idPlaceholder)
	return addressCandidate.ReplaceAllStringFunc(text, exportAddress)
}

// exportAddress replaces the address in candidate, leaving the dots and colons around it that end a sentence or
// separate fields ("10.0.0.1:443:"), and a leading ":" ("addr:10.0.0.1").
func exportAddress(candidate string) string {
	for start := 0; start < len(candidate) && (start == 0 || candidate[start-1] == ':'); start++ {
		for end := len(candidate); end > start; end-- {
			if end < len(candidate) && candidate[end] != '.' && candidate[end] != ':' {
				break
			}
			if _, ok := address(candidate[start:end]); ok {
				return candidate[:start] + ipPlaceholder + candidate[end:]
			}
		}
	}
	return candidate
}
