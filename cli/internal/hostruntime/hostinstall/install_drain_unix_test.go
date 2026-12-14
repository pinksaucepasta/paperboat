//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

// A reinstall over a running service lets its file transfers finish before the restart (old
// prepareInstallMaintenance, 5de27f71b6 install_unix.go:341); a drain that does not finish stops the install
// before the restart and puts everything back. A first install has nothing running to drain.
func TestReinstallDrainsTheRunningServicesTransfersBeforeTheRestart(t *testing.T) {
	h, commands := testHost(t, "linux")
	var drains []string
	refuse := false
	h.drain = func(_ context.Context, from, to, digest string) (func(), error) {
		drains = append(drains, from+">"+to+" "+digest)
		if refuse {
			return func() {}, errors.New("transfers still running")
		}
		return func() { drains = append(drains, "reopened") }, nil
	}
	source := sourceBinary(t)
	request := ServiceRequest{Executable: source, ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1", SHA256: "aa"}}
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	if len(drains) != 0 {
		t.Fatalf("a first install drained: %v", drains)
	}

	*commands = nil
	request.Source = installsource.Source{Version: "2", SHA256: "bb"}
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(drains, []string{"1>2 bb"}) {
		t.Fatalf("drains = %v, want the running version 1 drained for 2", drains)
	}
	// A reinstall of the running version (another server, a broken service: not the "already installed" no-op)
	// restarts the service all the same.
	drains = nil
	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(drains, []string{"2>2 bb"}) {
		t.Fatalf("drains = %v, want the running version 2 drained before its own restart", drains)
	}

	drains, refuse, *commands = nil, true, nil
	request.Source = installsource.Source{Version: "3", SHA256: "cc"}
	err := h.install(context.Background(), request, loginAccount, nil)
	if err == nil || !strings.Contains(err.Error(), "transfers still running") {
		t.Fatalf("a refused drain: %v", err)
	}
	if slices.ContainsFunc(*commands, func(c string) bool { return strings.Contains(c, "restart") }) {
		t.Fatalf("the service was restarted over a refused drain: %v", *commands)
	}
	if record, err := h.readInstall(); err != nil || record.Version != "2" {
		t.Fatalf("the record after a refused drain: %+v %v", record, err)
	}
	if _, err := os.Stat(installPendingFile()); !os.IsNotExist(err) {
		t.Fatalf("pending mark after a refused drain: %v", err)
	}
}
