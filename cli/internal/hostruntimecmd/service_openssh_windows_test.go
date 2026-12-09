//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
)

func TestOpenSSHUnobtainableCrossesTheElevationBoundaryAsACode(t *testing.T) {
	openssh := elevation.Request{Operation: elevation.OperationOpenSSH}
	unobtainable := fmt.Errorf("%w: no App Installer", windowsopenssh.ErrInstallerUnavailable)
	var remote *elevation.RemoteError
	if err := openSSHUnobtainableAsRemote(openssh, unobtainable); !errors.As(err, &remote) || remote.Code != elevation.CodeOpenSSHUnobtainable {
		t.Fatalf("an unobtainable package was not mapped: %v", err)
	}
	refusal := fmt.Errorf("%w: unsigned", windowsopenssh.ErrUntrustedBinary)
	if err := openSSHUnobtainableAsRemote(openssh, errors.Join(unobtainable, refusal)); !errors.Is(err, windowsopenssh.ErrUntrustedBinary) {
		t.Fatalf("a trust refusal was hidden behind the code: %v", err)
	}
	if err := openSSHUnobtainableAsRemote(elevation.Request{Operation: elevation.OperationRuntimeService}, unobtainable); !errors.Is(err, unobtainable) {
		t.Fatalf("another operation's error was mapped: %v", err)
	}
	if err := openSSHUnobtainableAsRemote(openssh, nil); err != nil {
		t.Fatalf("success was turned into an error: %v", err)
	}
}

// P-08: rerunning pb setup on an enrolled machine installed the original named PaperboatSshd wrapper beside the
// generation service pairing had prepared, and its health check refused it (openssh_service_ownership_conflict).
// With a generation active the setup step leaves managed SSH to it.
func TestOpenSSHSetupLeavesAnActiveGenerationAlone(t *testing.T) {
	previous := windowsSSHGenerationActive
	t.Cleanup(func() { windowsSSHGenerationActive = previous })
	var asked string
	windowsSSHGenerationActive = func(_ context.Context, owner string) (bool, error) { asked = owner; return true, nil }
	owner := "S-1-5-21-101-202-303-1001"
	if err := dispatchElevatedOperation(context.Background(), elevation.Request{Operation: elevation.OperationOpenSSH, Action: elevation.ActionOpenSSHSetup, OwnerSID: owner}); err != nil {
		t.Fatalf("setup on an enrolled machine failed: %v", err)
	}
	if asked != owner {
		t.Fatalf("the generation was looked up for %q, want %q", asked, owner)
	}
	failure := errors.New("damaged carrier")
	windowsSSHGenerationActive = func(context.Context, string) (bool, error) { return false, failure }
	if err := dispatchElevatedOperation(context.Background(), elevation.Request{Operation: elevation.OperationOpenSSH, Action: elevation.ActionOpenSSHSetup, OwnerSID: owner}); !errors.Is(err, failure) {
		t.Fatalf("a damaged carrier did not fail closed: %v", err)
	}
}
