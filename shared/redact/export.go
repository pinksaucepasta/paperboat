package redact

import "github.com/pinksaucepasta/paperboat/shared/lazyre"

const (
	ipPlaceholder = "<ip>"
	idPlaceholder = "<id>"
	// maxExportAddress is longer than any address with zone-free brackets and a port ("[0000:...:0000]:65535") or
	// a prefix; a longer run is not one, and trying every end of it would cost quadratic time.
	maxExportAddress = 80
)

var (
	// addressCandidate is a run of the characters an address is written with, and its prefix length.
	addressCandidate = lazyre.New(`[0-9A-Fa-f:.\[\]]+(?:/[0-9]{1,3})?`)
	ownIDAnywhere    = lazyre.New(`\b` + ownIDPattern + `\b`)
)

// ExportErrorText is ErrorText for text that leaves the machine for an error tracker: IP addresses (with their port,
// brackets or prefix length) become "<ip>" and the IDs of the programs' own records (ownID) become "<id>". Local
// diagnostics keep both through ErrorText, as they help the person debugging on that machine; a tracker's operator
// has no use for them, and one placeholder (not a stable pseudonym) keeps one issue from splitting per address.
// ExportErrorText of its own result is itself, and ErrorText leaves both placeholders alone.
func ExportErrorText(text string) string {
	text = ownIDAnywhere.ReplaceAllString(ErrorText(text), idPlaceholder)
	// "::1" grows to "<ip>"; ErrorText cuts the text back to its bound.
	return ErrorText(addressCandidate.ReplaceAllStringFunc(text, exportAddress))
}

// exportAddress replaces every address in candidate, leaving what joins it to the words around it: the dots and
// colons that end a sentence or separate fields ("10.0.0.1:443:", "bad:10.0.0.1", "10.0.0.1:443:bad").
func exportAddress(candidate string) string {
	for start := 0; start < len(candidate); start++ {
		if start > 0 && candidate[start-1] != ':' {
			continue
		}
		for end := min(len(candidate), start+maxExportAddress); end > start; end-- {
			if end < len(candidate) && candidate[end] != '.' && candidate[end] != ':' {
				continue
			}
			if _, ok := address(candidate[start:end]); ok {
				return candidate[:start] + ipPlaceholder + exportAddress(candidate[end:])
			}
		}
	}
	return candidate
}
