package recipeenroll

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// SetupRefusedExit is the exit code of `pb setup --enroll-only` when the server finally refused to add this machine (a
// 4xx other than 408 and 429: it committed nothing, recipe_machine_exists for one). Its last stdout line is then a
// SetupRefusal, which the host child reads with SetupOutput.
const SetupRefusedExit = 3

// SetupRefusal is that line: the refusal as pb shows it.
type SetupRefusal struct {
	Message string `json:"setup_refused"`
}

// setupOutputTail bounds what SetupOutput keeps; a refusal's line is far shorter.
const setupOutputTail = 4 << 10

// SetupOutput keeps the end of `pb setup --enroll-only`'s stdout.
type SetupOutput struct{ tail []byte }

func (o *SetupOutput) Write(p []byte) (int, error) {
	o.tail = append(o.tail, p...)
	if extra := len(o.tail) - setupOutputTail; extra > 0 {
		o.tail = append(o.tail[:0], o.tail[extra:]...)
	}
	return len(p), nil
}

// Refusal is the sentence of the SetupRefusal on the last line, on one line and at most 400 bytes, or a general one
// when that line is missing or unreadable.
func (o *SetupOutput) Refusal() string {
	lines := bytes.Split(bytes.TrimSpace(o.tail), []byte("\n"))
	var refusal SetupRefusal
	if json.Unmarshal(lines[len(lines)-1], &refusal) != nil {
		refusal.Message = ""
	}
	message := strings.Join(strings.Fields(strings.ToValidUTF8(refusal.Message, "")), " ")
	if message == "" {
		return "The server refused to add this machine; the Paperboat service log has its answer."
	}
	for len(message) > 400 {
		_, size := utf8.DecodeLastRuneInString(message)
		message = message[:len(message)-size]
	}
	return message
}
