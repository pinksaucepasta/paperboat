package clientreport

import (
	"encoding/json"
	"strings"
	"testing"
)

func valid() Report {
	return Report{SupportReference: "support_01234567-89ab-4def-8123-456789abcdef", Component: CLI, Release: "paperboat:2026.12.26.0", Operation: "connect",
		Stage: "peer_connect", Code: "transport_failed", Cause: "connection_refused", ErrorType: "OpError", ErrorChain: []string{"OpError", "Errno"}, Errno: 111,
		SourceFile: "cli/internal/api/client.go", SourceFunction: "Client.Do", SourceLine: 42}
}

// A report holds the fixed words only: whatever a client, or someone in its place, puts in a field besides them makes
// the whole report invalid.
func TestOnlyFixedWordsAreValid(t *testing.T) {
	if !valid().Valid() {
		t.Fatal("a report of the clients' own words is refused")
	}
	for name, change := range map[string]func(*Report){
		"no reference":        func(r *Report) { r.SupportReference = "" },
		"unknown component":   func(r *Report) { r.Component = "paperboat-server" },
		"release with text":   func(r *Report) { r.Release = "my build" },
		"long release":        func(r *Report) { r.Release = strings.Repeat("1", maxRelease+1) },
		"unknown operation":   func(r *Report) { r.Operation = "ada" },
		"unknown stage":       func(r *Report) { r.Stage = "ada" },
		"unknown code":        func(r *Report) { r.Code = "ada_failed" },
		"unknown cause":       func(r *Report) { r.Cause = "ada" },
		"type with text":      func(r *Report) { r.ErrorType = "open secret.txt" },
		"chain with text":     func(r *Report) { r.ErrorChain = []string{"open secret.txt"} },
		"long chain":          func(r *Report) { r.ErrorChain = strings.Split(strings.Repeat("E,", 8)+"E", ",") },
		"negative errno":      func(r *Report) { r.Errno = -1 },
		"a status that is ok": func(r *Report) { r.HTTPStatus = 200 },
		"an absolute path":    func(r *Report) { r.SourceFile = "/home/ada/secret.go" },
		"a path up":           func(r *Report) { r.SourceFile = "../secret.go" },
		"function with text":  func(r *Report) { r.SourceFunction = "ada@example.test" },
		"negative line":       func(r *Report) { r.SourceLine = -1 },
	} {
		r := valid()
		if change(&r); r.Valid() {
			t.Errorf("%s: valid", name)
		}
	}
}

// Every known word is accepted as itself, and the longest report fits the intake's bound.
func TestKnownWordsAreValidAndFit(t *testing.T) {
	longest := func(words ...map[string]bool) (word string) {
		for _, set := range words {
			for w := range set {
				if len(w) > len(word) {
					word = w
				}
			}
		}
		return word
	}
	r := valid()
	r.Operation, r.Stage, r.Code, r.Cause = longest(operations), longest(stages), longest(codes, lifecycleCodes), longest(causes)
	r.Release, r.ErrorType, r.SourceFunction = strings.Repeat("1", maxRelease), strings.Repeat("E", 64), strings.Repeat("f", 64)
	r.ErrorChain = strings.Split(strings.Repeat(r.ErrorType+",", 7)+r.ErrorType, ",")
	body, err := json.Marshal(r)
	if err != nil || !r.Valid() || len(body) > MaxBytes {
		t.Fatalf("valid %t, %d bytes, %v", r.Valid(), len(body), err)
	}
	for word := range operations {
		if Operation(word) != word {
			t.Errorf("operation %q", word)
		}
	}
}
