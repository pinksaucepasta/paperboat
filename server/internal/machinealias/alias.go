// Package machinealias validates and proposes machine aliases, the short names users type to pick a
// machine. Valid checks the format and refuses names reserved for commands and routes; Candidate
// derives a unique name from a base name and an ordinal.
package machinealias

import (
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/machinename"
)

var reserved = map[string]bool{
	"api": true, "auth": true, "bugreport": true, "config": true, "connect": true,
	"doctor": true, "e2ee": true, "exec": true, "inbox": true, "internal": true,
	"login": true, "logout": true, "machine": true, "pb": true, "ping": true,
	"preview": true, "serve": true, "session": true, "sessions": true, "ssh": true,
	"status": true, "transfer": true, "wait": true, "www": true,
}

func Candidate(name string, ordinal int) string {
	base := machinename.Sanitize(name)
	if base == machinename.Fallback {
		base = "paperboat-machine"
	}
	if reserved[base] {
		base += "-machine"
	}
	suffix := ""
	if ordinal > 0 {
		suffix = "-" + decimal(ordinal)
	}
	if len(base)+len(suffix) > 63 {
		base = strings.TrimRight(base[:63-len(suffix)], "-")
	}
	return base + suffix
}

func Valid(value string) bool {
	if value == "" || len(value) > 63 || value != strings.ToLower(value) || value[0] == '-' || value[len(value)-1] == '-' || reserved[value] {
		return false
	}
	for _, character := range value {
		if character != '-' && (character < 'a' || character > 'z') && (character < '0' || character > '9') {
			return false
		}
	}
	return true
}

func decimal(value int) string {
	if value <= 0 {
		return "0"
	}
	var digits [20]byte
	index := len(digits)
	for value > 0 {
		index--
		digits[index] = byte('0' + value%10)
		value /= 10
	}
	return string(digits[index:])
}
