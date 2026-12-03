// Package cliout is the one output style of the non-TUI pb CLI: status marks, warnings and aligned key: value
// blocks. Colour (lipgloss) only on a terminal, never with NO_COLOR (no-color.org) or TERM=dumb.
package cliout

import (
	"fmt"
	"io"
	"os"
	"strings"

	"charm.land/lipgloss/v2"
	"golang.org/x/term"
)

// Kind is the outcome a mark stands for.
type Kind int

const (
	OK Kind = iota
	Fail
	Warn
	Pending
)

var (
	// Word is the plain status word of a kind; the palette numbers colour its mark.
	Word   = map[Kind]string{OK: "ok", Fail: "failed", Warn: "warning", Pending: "pending"}
	colors = map[Kind]string{OK: "2", Fail: "1", Warn: "3", Pending: "6"}
)

// Color reports whether w is a terminal that should get colour.
func Color(w io.Writer) bool {
	file, ok := w.(*os.File)
	return ok && term.IsTerminal(int(file.Fd())) && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
}

// Paint colours text with an ANSI palette number (0-15) when color is true.
func Paint(color bool, ansi, text string) string {
	if !color {
		return text
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(ansi)).Render(text)
}

// Mark is the bracketed status word: [ok], [failed], [warning] or [pending].
func Mark(kind Kind, color bool) string { return Paint(color, colors[kind], "["+Word[kind]+"]") }

// Warning writes "Warning: text" to w.
func Warning(w io.Writer, text string) {
	fmt.Fprintln(w, Paint(Color(w), colors[Warn], "Warning:"), text)
}

// KV is one row of a key: value block.
type KV struct{ Key, Value string }

// KeyValues writes rows as "Key:  value" with the values aligned on the longest key.
func KeyValues(w io.Writer, rows ...KV) {
	width := 0
	for _, row := range rows {
		width = max(width, len(row.Key))
	}
	for _, row := range rows {
		fmt.Fprintf(w, "%s%s  %s\n", row.Key+":", strings.Repeat(" ", width-len(row.Key)), row.Value)
	}
}
