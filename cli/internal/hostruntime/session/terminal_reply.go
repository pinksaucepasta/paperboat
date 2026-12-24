package session

import "regexp"

// terminalReply matches input that a terminal sent by itself and nobody typed: answers to a program's questions (device
// attributes, version, modes, colours, cell and window size, cursor position) and the report that its window lost focus.
// tmux reads the same ones apart from keys (~/ref/tmux/tty-keys.c KEYC_REPORT_*, server-client.c:2069).
var terminalReply = regexp.MustCompile(`^(?:\x1b\[(?:O|[?>=][0-9;]*(?:c|n|u|R|\$y)|[03]n|[0-9]+;[0-9]+R|[0-9]+;[0-9]\$y|(?:4|5|6|8|48);[0-9;:]*t)|\x1b[P\]_][^\x07\x1b]*(?:\x07|\x1b\\))+$`)

// typed reports whether input is a person's. Every attached window answers a program's question, so an answer must not
// make its window the one that sizes the PTY: Claude Code asks again after each size change, and two windows took the
// size from each other for as long as both were open.
func typed(input []byte) bool {
	return len(input) == 0 || input[0] != 0x1b || !terminalReply.Match(input)
}
