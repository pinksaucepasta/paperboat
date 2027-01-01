// Package sessionname defines what a person may call a terminal session.
package sessionname

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

const MaxRunes = 64

var ErrInvalid = errors.New("a session name is 1-64 characters without control characters or surrounding spaces; \"default\" is reserved")

// Validate accepts any text a person can type, spaces and non-ASCII included: a session name is only ever
// one argument, so it needs no character set. It requires valid UTF-8 and refuses control, format and line
// separator characters, which would break a terminal or a log line.
func Validate(name string) error {
	if name == "default" || name != strings.TrimSpace(name) || !utf8.ValidString(name) {
		return ErrInvalid
	}
	if n := utf8.RuneCountInString(name); n < 1 || n > MaxRunes {
		return ErrInvalid
	}
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return ErrInvalid
		}
	}
	return nil
}
