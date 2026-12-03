package main

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
)

func TestDoctorSummaryCountsProblems(t *testing.T) {
	for _, c := range []struct {
		items []selector.Item
		want  string
	}{
		{[]selector.Item{{ID: "setup"}, {ID: "backend", Description: "authenticated"}}, "All good"},
		{[]selector.Item{{ID: "recovery-0"}, {ID: "backend", Description: "authenticated"}}, "1 problem · listed first"},
		{[]selector.Item{{ID: "recovery-0"}, {ID: "backend", Description: "unavailable  ·  offline"}}, "2 problems · listed first"},
	} {
		if got := doctorSummary(c.items); got != c.want {
			t.Errorf("doctorSummary(%v) = %q, want %q", c.items, got, c.want)
		}
	}
}
