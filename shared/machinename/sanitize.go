package machinename

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Fallback is the name used when nothing usable survives sanitizing.
const Fallback = "machine"

// MaxLength is the longest machine name: one DNS label.
const MaxLength = 63

var transliterations = map[rune]string{
	'ß': "ss", 'æ': "ae", 'œ': "oe", 'ø': "o", 'ł': "l", 'đ': "d", 'ð': "d", 'þ': "th", 'ı': "i",
}

// Sanitize turns any hostname or typed name into a valid machine name, the way Tailscale
// does: lowercase, accents and other non-ASCII letters transliterated or dropped,
// apostrophes dropped, every run of other characters mapped to one hyphen, hyphens
// trimmed, at most 63 characters. It returns Fallback when nothing usable remains.
// Server and CLI both use it, so both always agree on the assigned name.
func Sanitize(value string) string {
	value = strings.ToLower(norm.NFKD.String(strings.TrimSpace(value)))
	var out strings.Builder
	dash := false
	write := func(s string) {
		for i := 0; i < len(s) && out.Len() < MaxLength; i++ {
			out.WriteByte(s[i])
		}
		dash = false
	}
	for _, r := range value {
		if out.Len() >= MaxLength {
			break
		}
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			write(string(r))
		case unicode.Is(unicode.Mn, r) || r == '\'' || r == '’' || r == '`' || r == 'ʼ':
			// combining accents and apostrophes vanish: "Zoë's" -> "zoes"
		case transliterations[r] != "":
			write(transliterations[r])
		case r > unicode.MaxASCII && unicode.IsLetter(r):
			// a letter with no ASCII form is dropped
		default:
			if out.Len() > 0 && !dash {
				out.WriteByte('-')
				dash = true
			}
		}
	}
	result := strings.Trim(out.String(), "-")
	if result == "" {
		return Fallback
	}
	return result
}

// FromHostname is the default machine name a computer's host name gives: its first DNS label, sanitized. A host
// name is qualified ("Zoes-MacBook.local", "build-7.corp.example"); the domain is not part of the computer's name,
// as a Tailscale node's short MagicDNS name is its first label (dnsname.FirstLabel). A name the user types keeps every label
// (Sanitize): "Zoë's_Build.local" typed is zoes-build-local. Before this a long macOS host name was cut at 63
// characters after its ".local" had become "-local", leaving "-l" (G-05, 2026-12-08).
func FromHostname(host string) string {
	host = strings.Trim(strings.TrimSpace(host), ".")
	if dot := strings.IndexByte(host, '.'); dot > 0 {
		host = host[:dot]
	}
	return Sanitize(host)
}
