// Package dotenv reads the text of a .env file: the one parser behind `pb env import` and the console's
// import (through the browser vault engine), so both take the same files the same way.
package dotenv

import (
	"fmt"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/envname"
)

// MaxBytes is the most text Parse reads: the 256 KiB one place holds fit well inside it, quotes and comments too.
const MaxBytes = 1 << 20

type Variable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Skipped is a line that sets nothing. It never holds the line's text, which may be a secret.
type Skipped struct {
	Line   int    `json:"line"`
	Name   string `json:"name,omitempty"` // only when it is a well-formed name that is not allowed
	Reason string `json:"reason"`
}

// Parse returns the variables in order, a repeated name once with its last value, and the lines it skipped.
// Values are taken as written: $NAME and `command` are not expanded.
func Parse(text string) ([]Variable, []Skipped, error) {
	if len(text) > MaxBytes {
		return nil, nil, fmt.Errorf("the .env text is larger than %d KiB", MaxBytes>>10)
	}
	text = strings.TrimPrefix(text, "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	variables, skipped := []Variable{}, []Skipped{}
	at := map[string]int{}
	for line := 1; text != ""; {
		raw, rest, _ := strings.Cut(text, "\n")
		start := line
		line++
		entry := strings.TrimSpace(raw)
		if entry == "" || entry[0] == '#' {
			text = rest
			continue
		}
		if after, ok := strings.CutPrefix(entry, "export"); ok && after != "" && (after[0] == ' ' || after[0] == '\t') {
			entry = strings.TrimSpace(after)
		}
		name, value, ok := strings.Cut(entry, "=")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if !ok {
			skipped, text = append(skipped, Skipped{Line: start, Reason: "not NAME=value"}), rest
			continue
		}
		if value != "" && strings.ContainsRune("\"'`", rune(value[0])) {
			// A quoted value may run over several lines: look for its end in the text from its opening quote on.
			from := strings.Index(text, "=") + 1
			from += strings.IndexByte(text[from:], value[0])
			quoted, end := unquote(text[from:])
			if end < 0 {
				skipped, text = append(skipped, Skipped{Line: start, Reason: "the quote is not closed"}), rest
				continue
			}
			line += strings.Count(text[from:from+end], "\n")
			_, rest, _ = strings.Cut(text[from+end:], "\n")
			value = quoted
		} else if i := strings.Index(" "+value, " #"); i >= 0 {
			value = strings.TrimSpace(value[:max(i-1, 0)])
		}
		text = rest
		if err := envname.Check(name); err != nil {
			item := Skipped{Line: start, Reason: strings.TrimPrefix(err.Error(), "environment variable ")}
			if strings.HasSuffix(item.Reason, "reserved") {
				item.Name = name
			}
			skipped = append(skipped, item)
			continue
		}
		if i, seen := at[name]; seen {
			variables[i].Value = value
			continue
		}
		at[name] = len(variables)
		variables = append(variables, Variable{Name: name, Value: value})
	}
	return variables, skipped, nil
}

// unquote reads the quoted value text starts with and the length it took, or -1 when the quote never closes.
// Only double quotes have escapes.
func unquote(text string) (string, int) {
	quote := text[0]
	var out strings.Builder
	for i := 1; i < len(text); i++ {
		c := text[i]
		if c == quote {
			return out.String(), i + 1
		}
		if quote == '"' && c == '\\' && i+1 < len(text) {
			i++
			switch text[i] {
			case 'n':
				out.WriteByte('\n')
			case 'r':
				out.WriteByte('\r')
			case 't':
				out.WriteByte('\t')
			case '"', '\\', '$':
				out.WriteByte(text[i])
			default:
				out.WriteByte('\\')
				out.WriteByte(text[i])
			}
			continue
		}
		out.WriteByte(c)
	}
	return "", -1
}
