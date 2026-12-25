// Package installline says which values may stand in an install command, the line people paste into a shell or into PowerShell.
// Only characters that mean nothing to either are allowed: PowerShell also ends a quoted word at curly quotes.
package installline

import "github.com/pinksaucepasta/paperboat/shared/lazyre"

var (
	addressPattern = lazyre.New(`^https?://(\[[0-9A-Fa-f:.]+\]|[A-Za-z0-9.-]+)(:[0-9]{1,5})?(/[A-Za-z0-9._-]+)*/?$`)
	tokenPattern   = lazyre.New(`^[A-Za-z0-9_.-]+$`)
)

// Address reports whether value is an address of only a host (a name, IPv4 or [IPv6]), a port and a plain path. Whether HTTP is
// good enough is for the caller to say.
func Address(value string) bool { return addressPattern.MatchString(value) }

// Token reports whether value is a plain word, as every token and code of ours is.
func Token(value string) bool { return tokenPattern.MatchString(value) }
