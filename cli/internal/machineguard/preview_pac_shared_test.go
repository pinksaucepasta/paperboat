package machineguard

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

// shared/httptransport ignores exactly the guard's own PAC and honors every other one (a company's local proxy
// agent may serve its PAC on loopback); the two must name the same URL.
func TestPreviewPACMatchesTheGuard(t *testing.T) {
	if PreviewPACPort != httptransport.PreviewPACPort || previewPACPath != httptransport.PreviewPACPath {
		t.Fatalf("guard PAC %d%s, httptransport ignores %d%s", PreviewPACPort, previewPACPath, httptransport.PreviewPACPort, httptransport.PreviewPACPath)
	}
}
