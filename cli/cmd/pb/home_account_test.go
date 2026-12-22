package main

import (
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
)

func TestDoctorSummaryCountsProblems(t *testing.T) {
	for want, problems := range map[string][]selector.Item{"Everything works": nil, "1 problem": {{}}, "2 problems": {{}, {}}} {
		if got := doctorSummary(problems); got != want {
			t.Errorf("doctorSummary(%d problems) = %q, want %q", len(problems), got, want)
		}
	}
}

// Enter on a problem runs the command its text names; one that needs a value filled in is only shown.
func TestRecoveryCommand(t *testing.T) {
	for text, want := range map[string][]string{
		"Run pb doctor --repair: the host process that runs config sync keeps failing": {"doctor", "--repair"},
		"Run pb setup":                        {"setup"},
		"Run pb pair to renew host authority": {"pair"},
		"Sign in: pb auth login":              {"auth", "login"},
		"Run pb inbox set <absolute-path> with a private writable directory": nil,
	} {
		if got := recoveryCommand(text); !slices.Equal(got, want) {
			t.Errorf("recoveryCommand(%q) = %v, want %v", text, got, want)
		}
	}
}
