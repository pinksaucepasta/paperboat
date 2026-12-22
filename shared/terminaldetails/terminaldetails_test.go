package terminaldetails

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAnAnswerIsCleanedAndKeptToWhatWasAsked(t *testing.T) {
	answer := Answer{Sessions: []Session{
		{SessionID: "a", Title: "  vim\x1b\n\u202e file ", CurrentDirectory: "/live\x00/\u2066project", ForegroundProcess: "vi\t\u200fm"},
		{SessionID: "b", Title: strings.Repeat("界", 129), CurrentDirectory: strings.Repeat("界", 1025), ForegroundProcess: strings.Repeat("界", 129)},
		{SessionID: "not asked", Title: "x"},
	}}
	got := answer.Of([]string{"a", "b", "c"})
	if a := got["a"]; len(got) != 2 || a.Title != "vim file" || a.CurrentDirectory != "/live/project" || a.ForegroundProcess != "vim" {
		t.Fatalf("answer: %+v", got)
	}
	if b := got["b"]; utf8.RuneCountInString(b.Title) != 128 || utf8.RuneCountInString(b.CurrentDirectory) != 1024 || utf8.RuneCountInString(b.ForegroundProcess) != 128 {
		t.Fatal("text exceeds its display bounds")
	}
}

func TestAGrantNamesExactlyItsSessions(t *testing.T) {
	hash := SessionsHash([]string{"a", "b"})
	if !Names(hash, []string{"a", "b"}) {
		t.Fatal("the granted sessions were refused")
	}
	for _, other := range [][]string{{"a"}, {"b", "a"}, {"a", "b", "c"}, {"a,b"}, {}, nil} {
		if Names(hash, other) {
			t.Fatalf("%q was accepted for a and b", other)
		}
	}
	for _, never := range [][]string{{}, nil, {"a", ""}, make([]string, MaxSessions+1)} {
		if Names(SessionsHash(never), never) {
			t.Fatalf("%q was accepted by its own hash", never)
		}
	}
}
