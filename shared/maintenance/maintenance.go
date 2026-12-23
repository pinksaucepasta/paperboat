// Package maintenance is what every Paperboat program knows about maintenance mode: the answer a server gives while it is
// on (503, code maintenance), and the sentence people read.
package maintenance

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// Code is the error code of every refused request. It says nothing about the caller: whoever gets it keeps what it has.
const Code = "maintenance"

// TunnelTitle and TunnelMessage are the page a visitor of a web tunnel gets.
const (
	TunnelTitle   = "This address is under maintenance"
	TunnelMessage = "This address is served through Paperboat, which is under maintenance."
)

// MaxText bounds the text an operator enters, in characters.
const MaxText = 500

// Notice is what the operator says about it. In an answer it is the error's details.
type Notice struct {
	Text        string     `json:"text,omitempty"`
	ExpectedEnd *time.Time `json:"expected_end,omitempty"`
}

// Sentence is the one line shown everywhere, with the expected end in now's time zone while it lies ahead.
func (n Notice) Sentence(now time.Time) string {
	const base = "Paperboat is under maintenance."
	if n.ExpectedEnd == nil || !n.ExpectedEnd.After(now) {
		return base
	}
	end := n.ExpectedEnd.In(now.Location())
	at := end.Format("15:04")
	if now.Location() == time.UTC {
		at += " UTC"
	}
	if y, m, d := end.Date(); time.Date(y, m, d, 0, 0, 0, 0, now.Location()) != time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()) {
		at += end.Format(" on 2 January")
	}
	return base + " We expect to be back around " + at + "."
}

// Message is the sentence followed by the operator's own text.
func (n Notice) Message(now time.Time) string {
	return strings.TrimSpace(n.Sentence(now) + " " + n.Text)
}

// FromResponse reads the answer of a server in maintenance; ok is false for every other answer.
func FromResponse(status int, body []byte) (n Notice, ok bool) {
	if status != http.StatusServiceUnavailable {
		return Notice{}, false
	}
	var answer struct {
		Error struct {
			Code    string          `json:"code"`
			Details json.RawMessage `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.Error.Code != Code {
		return Notice{}, false
	}
	return FromDetails(answer.Error.Details), true
}

// FromDetails reads the details of a refusal. What cannot be read is left out: the refusal stands without it.
func FromDetails(details json.RawMessage) Notice {
	var raw struct {
		Text        string `json:"text"`
		ExpectedEnd string `json:"expected_end"`
	}
	_ = json.Unmarshal(details, &raw)
	n := Notice{Text: Clean(raw.Text)}
	if end, err := time.Parse(time.RFC3339, raw.ExpectedEnd); err == nil {
		n.ExpectedEnd = &end
	}
	return n
}

// Clean makes text safe to print in a terminal or a page: one line, no control characters, at most MaxText characters.
func Clean(text string) string {
	text = strings.Join(strings.FieldsFunc(strings.ToValidUTF8(text, ""), func(r rune) bool {
		return r <= ' ' || r >= 0x7f && r <= 0xa0 || r >= 0x200b && r <= 0x200f || r >= 0x2028 && r <= 0x202e || r >= 0x2066 && r <= 0x2069
	}), " ")
	if runes := []rune(text); len(runes) > MaxText {
		text = string(runes[:MaxText])
	}
	return text
}
