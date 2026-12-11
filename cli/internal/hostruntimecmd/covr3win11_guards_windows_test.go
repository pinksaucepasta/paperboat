//go:build windows

package hostruntimecmd

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// requireSID refuses an install record with no Windows account SID and accepts one that names a SID.
func TestCovR3Win11RequireSID(t *testing.T) {
	err := requireSID(statedir.Install{})
	if err == nil || !strings.Contains(err.Error(), "no Windows account SID") {
		t.Fatalf("requireSID without a SID = %v, want an error naming the missing SID", err)
	}
	if err := requireSID(statedir.Install{SID: "S-1-5-21-1-2-3-1001"}); err != nil {
		t.Fatalf("requireSID with a SID: %v", err)
	}
}

// StartHost refuses an install with no SID before any child is launched: no host child, and the error names
// the missing SID (the refusal, not a failed launch of a nonexistent binary).
func TestCovR3Win11StartHostRefusesEmptySID(t *testing.T) {
	p := &windowsPlatform{executable: `C:\pb.exe`}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	child, err := p.StartHost(ctx, statedir.Install{}, nil)
	if child != nil {
		t.Fatalf("StartHost without a SID returned a child (%v), want nil", child)
	}
	if err == nil || !strings.Contains(err.Error(), "no Windows account SID") {
		t.Fatalf("StartHost without a SID error = %v, want the missing-SID refusal", err)
	}
}

// StartSessions likewise refuses an install with no SID before launching anything.
func TestCovR3Win11StartSessionsRefusesEmptySID(t *testing.T) {
	p := &windowsPlatform{executable: `C:\pb.exe`}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := p.StartSessions(ctx, statedir.Install{})
	if err == nil || !strings.Contains(err.Error(), "no Windows account SID") {
		t.Fatalf("StartSessions without a SID error = %v, want the missing-SID refusal", err)
	}
}
