package config

import (
	"os"

	"golang.org/x/term"
)

var stdinIsTerminal = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }
