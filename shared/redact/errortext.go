package redact

// An error's text is the one thing that names a failure's cause, and it is also where programs format addresses,
// paths, identities and the names customers gave their things. No list of patterns finds a name, so ErrorText works
// the other way round: a word leaves the machine only when it is part of the programs' own error wording
// (errorwords.txt, written by tools/error-words.py from the error strings in this repository and the fixed wording of
// the Go libraries). Everything else is replaced, by a placeholder naming what it was where its shape says so.
// Quoted text, which is how programs print values (%q), is replaced whole.
//
// The one thing this cannot hide is a value that is itself a word of that wording: a tunnel called "backup" reads
// like the word. A longer name made of such words ("billing-api") is not in the list and is replaced.

import (
	_ "embed"
	"net/netip"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxErrorText bounds the text ErrorText returns.
const MaxErrorText = 200

// maxErrorTextInput and maxErrorWord bound the work ErrorText does on one error; no listed word, address or
// placeholder is longer than maxErrorWord.
const (
	maxErrorTextInput = 4096
	maxErrorWord      = 256
)

//go:embed errorwords.txt
var errorWordList string

var errorWords = func() map[string]bool {
	words := make(map[string]bool, 4096)
	for _, word := range strings.Fields(errorWordList) {
		words[word] = true
	}
	return words
}()

const (
	redactedWord = "<redacted>"
	quotedValue  = "<value>"
)

var placeholders = map[string]bool{
	redactedWord: true, quotedValue: true, "<ip>": true, "<url>": true, "<email>": true, "<path>": true, "<host>": true,
	"<id>": true, "<n>": true,
}

var (
	// A quoted value, or an opening quote with nothing to close it: the rest of the text is then the value. A single
	// quote only opens after a space or bracket, so an apostrophe ("can't") is not one.
	quoted     = regexp.MustCompile("\"(?:[^\"\\\\]|\\\\.)*(?:\"|\\\\?$)|`[^`]*(?:`|$)")
	singleQuot = regexp.MustCompile(`(^|[\s(\[{=:])'[^']*(?:'|$)`)
	hostName   = regexp.MustCompile(`^(?:[A-Za-z0-9_](?:[A-Za-z0-9_-]*[A-Za-z0-9_])?\.)+[A-Za-z][A-Za-z0-9-]*\.?$`)
	hostPort   = regexp.MustCompile(`^[A-Za-z0-9_.-]*:[0-9]{1,5}$`)
)

// ErrorText is the form of an error's text that may be reported: the programs' own wording, with addresses, URLs,
// email addresses, paths, host names, identifiers, long numbers, quoted values and every unknown word replaced. It is
// printable ASCII of at most MaxErrorText bytes, and ErrorText of it is itself.
func ErrorText(text string) string {
	if len(text) > maxErrorTextInput {
		// The cut may split a word; a part of a word is not in the list.
		text = text[:maxErrorTextInput]
	}
	text = strings.ToValidUTF8(text, " ")
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, text)
	text = quoted.ReplaceAllString(text, quotedValue)
	text = singleQuot.ReplaceAllString(text, "${1}"+quotedValue)
	var out strings.Builder
	previous := ""
	for _, field := range strings.Fields(text) {
		word := redactField(field)
		// A run of unknown words says no more than one, and would show how many words a name has.
		if word == "" || word == redactedWord && strings.HasSuffix(previous, redactedWord) {
			continue
		}
		extra := len(word)
		if out.Len() > 0 {
			extra++
		}
		if out.Len()+extra > MaxErrorText {
			break
		}
		if out.Len() > 0 {
			out.WriteByte(' ')
		}
		out.WriteString(word)
		previous = word
	}
	return out.String()
}

const (
	openingPunct = "([{"
	closingPunct = ".,:;!?)]}"
)

// redactField redacts one space-free field, keeping the punctuation around it.
func redactField(field string) string {
	// A URL or email address goes whole, before a "=" in its query could split it into words.
	if strings.Contains(field, "://") || strings.Contains(field, "@") {
		placeholder := "<email>"
		if strings.Contains(field, "://") {
			placeholder = "<url>"
		}
		start := len(field) - len(strings.TrimLeft(field, openingPunct))
		end := max(len(strings.TrimRight(field, closingPunct)), start)
		return asciiPunct(field[:start]) + placeholder + asciiPunct(field[end:])
	}
	// "10.0.0.1:5->10.0.0.2:443" (net.OpError) and "key=value" are two fields each.
	for _, separator := range []string{"->", "="} {
		if left, right, found := strings.Cut(field, separator); found {
			return redactField(left) + separator + redactField(right)
		}
	}
	// An address is recognised before its brackets and colons can be taken for punctuation.
	if trimmed := strings.TrimRight(field, ".,;:!?"); isAddress(trimmed) {
		return "<ip>" + asciiPunct(field[len(trimmed):])
	}
	start := len(field) - len(strings.TrimLeft(field, openingPunct))
	end := len(strings.TrimRight(field, closingPunct))
	if end <= start {
		return asciiPunct(field)
	}
	return asciiPunct(field[:start]) + redactCore(field[start:end]) + asciiPunct(field[end:])
}

func redactCore(core string) string {
	if placeholders[core] {
		return core
	}
	if !strings.ContainsFunc(core, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
		return asciiPunct(core)
	}
	lower := strings.ToLower(core)
	switch {
	case len(core) > maxErrorWord:
		return redactedWord
	case isASCII(core) && errorWords[lower] && !shouted(core):
		return core
	case isAddress(core):
		return "<ip>"
	case isNumber(core):
		// Status codes, small counts and exit codes; anything longer may identify something.
		if len(core) <= 3 {
			return core
		}
		return "<n>"
	case strings.ContainsAny(core, `/\`):
		return "<path>"
	case hostName.MatchString(core) || hostPort.MatchString(core):
		return "<host>"
	}
	// A field punctuation holds together, such as "dial(tcp" or "sync:durable", is its parts.
	if left, right, separator, found := cutAny(core, "():,;[]{}"); found {
		return redactField(left) + separator + redactField(right)
	}
	if strings.ContainsFunc(core, unicode.IsDigit) {
		return "<id>"
	}
	return redactedWord
}

// shouted reports a long word in capitals that is neither an acronym nor an environment variable's name: error
// wording does not write those, while keys, codes and markers do.
func shouted(word string) bool {
	return len(word) > 5 && word != "SQLSTATE" && !strings.Contains(word, "_") && word == strings.ToUpper(word) && word != strings.ToLower(word)
}

func cutAny(value, separators string) (left, right, separator string, found bool) {
	i := strings.IndexAny(value, separators)
	if i <= 0 || i == len(value)-1 {
		return "", "", "", false
	}
	return value[:i], value[i+1:], value[i : i+1], true
}

func isAddress(value string) bool {
	if _, err := netip.ParseAddrPort(value); err == nil {
		return true
	}
	if len(value) > 2 && value[0] == '[' && value[len(value)-1] == ']' {
		value = value[1 : len(value)-1]
	}
	if _, err := netip.ParsePrefix(value); err == nil {
		return true
	}
	address, err := netip.ParseAddr(value)
	// "::" alone is punctuation in an error text.
	return err == nil && !(address.IsUnspecified() && value == "::")
}

func isNumber(value string) bool {
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return value != ""
}

func isASCII(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// asciiPunct keeps the punctuation of value and drops anything else.
func asciiPunct(value string) string {
	return strings.Map(func(r rune) rune {
		if r < utf8.RuneSelf && strings.ContainsRune(`.,:;!?()[]{}<>-+*/|%#&^~_`, r) {
			return r
		}
		return -1
	}, value)
}
