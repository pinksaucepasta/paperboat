package connectorprotocol

import "strings"

// ReservedHeader reports whether name is one of the Paperboat-* headers, which only Paperboat sets on an app's
// requests. Every separator counts as "-": CGI and WSGI apps read Paperboat_User_Email as Paperboat-User-Email.
func ReservedHeader(name string) bool {
	const prefix = "paperboat-"
	if len(name) < len(prefix) {
		return false
	}
	return prefix == strings.Map(func(r rune) rune {
		switch {
		case r >= 'A' && r <= 'Z':
			return r + 'a' - 'A'
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			return r
		}
		return '-'
	}, name[:len(prefix)])
}
