// Package clip copies text to the clipboard of the person at the terminal.
package clip

import (
	"io"
	"os"

	"github.com/atotto/clipboard"
	"github.com/charmbracelet/x/ansi"
)

// writeSystem is this computer's own clipboard; a variable so tests never touch it.
var writeSystem = clipboard.WriteAll

// Copy puts text on the clipboard. Over SSH the person's clipboard is on the other computer, so the
// terminal is asked to set it (OSC 52); so that path is used where this computer has no clipboard tool. It reports
// true only when the text is certainly copied: a terminal never answers whether it obeyed OSC 52.
func Copy(terminal io.Writer, text string) bool {
	if os.Getenv("SSH_CONNECTION") == "" && os.Getenv("SSH_TTY") == "" && writeSystem(text) == nil {
		return true
	}
	_, _ = io.WriteString(terminal, ansi.SetSystemClipboard(text))
	return false
}
