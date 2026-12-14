package supervisor

import (
	"errors"
	"strings"
	"testing"
)

// paperboatd's answer carries the start's own error to the host child on one bounded line.
func TestSessionsAnswerCarriesTheStartsCause(t *testing.T) {
	if answer, ok := ParseSessionsAnswer(SessionsAnswerLine(nil)); !ok || answer != nil {
		t.Fatalf("a started sessions process reads as %v, %v", answer, ok)
	}
	line := SessionsAnswerLine(errors.New("loading the login user's profile failed:\r\nAccess is denied."))
	if strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, "\n") {
		t.Fatalf("the answer is not one line: %q", line)
	}
	answer, ok := ParseSessionsAnswer(line)
	if !ok || answer == nil || !strings.Contains(answer.Error(), "loading the login user's profile failed: Access is denied.") {
		t.Fatalf("the failure reads as %v, %v; want its step and cause", answer, ok)
	}
	if long := SessionsAnswerLine(errors.New(strings.Repeat("x", 4096))); len(long) > 600 {
		t.Fatalf("an answer is %d bytes; want it bounded", len(long))
	}
	if _, ok := ParseSessionsAnswer("ready"); ok {
		t.Fatal("another line read as an answer")
	}
}
