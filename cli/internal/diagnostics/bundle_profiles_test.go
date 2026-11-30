package diagnostics

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

func TestBundleProfilesShareOneTotalBound(t *testing.T) {
	line := "main.wait(...)\n"
	// Each profile fits its own limit, so only the shared one can cut it.
	text := []byte(strings.Repeat(line, procdiag.MaximumProfileBytes/len(line)-2))
	var collected []procdiag.Collected
	for range 12 {
		collected = append(collected, procdiag.Collected{Process: procdiag.ProcessDaemon, Profile: procdiag.Profile{Name: "goroutine", Text: text}})
	}
	entries, listed := profileEntries(collected)
	total := 0
	for _, entry := range entries {
		total += len(entry.data)
	}
	if total > maximumProfileExport || total < maximumProfileExport-procdiag.MaximumProfileBytes || len(listed) != 12 || !listed[11].Truncated || listed[0].Truncated {
		t.Fatalf("total=%d listed=%+v", total, listed)
	}
}
