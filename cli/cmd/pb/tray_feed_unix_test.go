//go:build !windows

package main

import "testing"

// These two build the text of the macOS administrator prompt (osascript): a path or argument with a quote in it must
// stay data and never become part of the script or the shell line.
func TestShellQuoteKeepsAnyArgumentAsOneWord(t *testing.T) {
	for in, want := range map[string]string{
		"/usr/local/bin/pb":      `'/usr/local/bin/pb'`,
		"/Users/o'brien/bin/pb":  `'/Users/o'\''brien/bin/pb'`,
		"a b; rm -rf ~ #":        `'a b; rm -rf ~ #'`,
		"$(touch /tmp/x) `id`":   "'$(touch /tmp/x) `id`'",
		"":                       `''`,
		"''":                     `''\'''\'''`,
		"line one\nline two":     "'line one\nline two'",
		`back\slash and "quote"`: `'back\slash and "quote"'`,
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestAppleScriptStringEscapesBackslashesAndQuotes(t *testing.T) {
	for in, want := range map[string]string{
		`plain`:                   `"plain"`,
		`say "hi"`:                `"say \"hi\""`,
		`C:\path`:                 `"C:\\path"`,
		`" & do shell script "x"`: `"\" & do shell script \"x\""`,
		`\"`:                      `"\\\""`,
	} {
		if got := appleScriptString(in); got != want {
			t.Errorf("appleScriptString(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestLastLineIsTheLastNonBlankLineOfAMessage(t *testing.T) {
	for in, want := range map[string]string{
		"one":                     "one",
		"warning\nthe real error": "the real error",
		"the error\n\n  \n":       "the error",
		"  indented  ":            "indented",
	} {
		if got := lastLine(in); got != want {
			t.Errorf("lastLine(%q) = %q, want %q", in, got, want)
		}
	}
}
