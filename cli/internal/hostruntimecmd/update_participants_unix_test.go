//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

func TestUpdateProbeOutputBoundIncludesCopy(t *testing.T) {
	var output boundedUpdateProbeOutput
	if n, err := io.Copy(&output, strings.NewReader(strings.Repeat("x", 8<<10))); err != nil || n != 8<<10 {
		t.Fatalf("bounded output: %d %v", n, err)
	}
	if _, err := io.Copy(&output, strings.NewReader("x")); err == nil {
		t.Fatal("accepted oversized output")
	}
	if len(output.Bytes()) != 8<<10 {
		t.Fatal("oversized output retained")
	}
}

func TestUnixParticipantsConstructionBeforeInstallCommit(t *testing.T) {
	layout, err := service.DefaultLayout(runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}
	// The constructor must not require install metadata: updater readiness is
	// established before the installer commits that metadata on a fresh install.
	if _, err := newUnixUpdateParticipants(layout.Binary, 1000, 1000); err != nil {
		t.Fatal(err)
	}
	if _, err := newUnixUpdateParticipants("/tmp/pb", 1000, 1000); err == nil {
		t.Fatal("accepted arbitrary executable")
	}
	if _, err := newUnixUpdateParticipants(layout.Binary, -1, 1000); err == nil {
		t.Fatal("accepted invalid owner")
	}
}

// A failed daemon restart during an update was reported as "exit status 1" alone (support_31ae3a24).
func TestUpdateProbeFailureCarriesTheChildsReason(t *testing.T) {
	_, err := runUpdateProbe(context.Background(), exec.Command("/bin/sh", "-c", `printf 'launchctl: \033[31mdeadline\n exceeded\n' >&2; exit 1`))
	var exit *exec.ExitError
	if !errors.As(err, &exit) || !strings.Contains(err.Error(), "probe failed: launchctl: [31mdeadline exceeded") || strings.Contains(err.Error(), "\033") {
		t.Fatalf("restart failure: %q", err)
	}
	if body, err := runUpdateProbe(context.Background(), exec.Command("/bin/sh", "-c", "echo note >&2; echo ok")); err != nil || string(body) != "ok\n" {
		t.Fatalf("successful probe: %q %v", body, err)
	}
}
