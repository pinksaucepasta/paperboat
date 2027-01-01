package mcpcatalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/shared/telemetry/safe"
)

const (
	// maxPageBytes bounds a list answer, about 8,000 tokens: Claude Code warns at 10,000 and cuts at 25,000.
	maxPageBytes = 32 << 10
	// maxTextBytes bounds every other answer.
	maxTextBytes = 64 << 10
)

// row is one record as the API sent it, or as a tool shows it.
type row = map[string]any

// Page is a list answer. Render keeps whole items only and says where the next page starts.
type Page struct {
	Items      []row `json:"items"`
	NextOffset int   `json:"next_offset,omitempty"`
	// Note says what the agent should know about the list, e.g. what was left out.
	Note   string `json:"note,omitempty"`
	offset int
}

// Render turns an answer into the text an agent reads: compact JSON (text as it is), without secrets and without
// characters a person cannot see, and never longer than its limit.
func Render(out any) (string, error) {
	switch out := out.(type) {
	case string:
		return Clean(cut(out, maxTextBytes)), nil
	case Page:
		if out.Items == nil {
			out.Items = []row{}
		}
		for {
			text, err := encode(out)
			if err != nil || len(text) <= maxPageBytes || len(out.Items) <= 1 {
				return cut(text, maxTextBytes), err
			}
			keep := max(1, min(len(out.Items)-1, len(out.Items)*maxPageBytes/len(text)))
			out.Items, out.NextOffset = out.Items[:keep], out.offset+keep
			out.Note = "The list was cut to fit; ask for the next page with offset, or filter more."
		}
	}
	text, err := encode(out)
	return cut(text, maxTextBytes), err
}

func encode(out any) (string, error) {
	raw, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("the answer could not be written: %w", err)
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return "", err
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(cleanValue(value)); err != nil {
		return "", err
	}
	return strings.TrimSpace(buffer.String()), nil
}

func cleanValue(value any) any {
	switch value := value.(type) {
	case string:
		return Clean(value)
	case []any:
		for i := range value {
			value[i] = cleanValue(value[i])
		}
	case map[string]any:
		for key, item := range value {
			value[key] = cleanValue(item)
		}
	}
	return value
}

// Clean removes what an agent must not get from text that machines and other people wrote: secrets, and characters a
// person cannot see (zero-width, tag and bidirectional ones), which can hide instructions from the person watching.
func Clean(text string) string {
	text = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t' || r == '\r':
			return r
		case unicode.In(r, unicode.Cf, unicode.Cc, unicode.Co) || r == utf8.RuneError || r >= 0xFE00 && r <= 0xFE0F || r >= 0xE0100 && r <= 0xE01EF:
			return -1
		}
		return r
	}, text)
	return safe.RedactSecrets(text)
}

func cut(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	end := limit
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + fmt.Sprintf("\n[cut: %d more bytes]", len(text)-end)
}

// pick is a row with only the named fields that hold something. Listing what an agent sees, instead of removing what it
// must not, keeps a field the API gains later out until someone chooses it.
func pick(from row, names ...string) row {
	out := row{}
	for _, name := range names {
		if value := from[name]; !isZero(value) {
			out[name] = value
		}
	}
	return out
}

func text(from row, name string) string {
	value, _ := from[name].(string)
	return value
}

func texts(from row, name string) (out []string) {
	list, _ := from[name].([]any)
	for _, item := range list {
		if item, ok := item.(string); ok {
			out = append(out, item)
		}
	}
	return out
}

func sub(from row, name string) row {
	value, _ := from[name].(map[string]any)
	return value
}

func rows(from row, name string) []row {
	list, _ := from[name].([]any)
	out := make([]row, 0, len(list))
	for _, item := range list {
		if item, ok := item.(map[string]any); ok {
			out = append(out, item)
		}
	}
	return out
}
