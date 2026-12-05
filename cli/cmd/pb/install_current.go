package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

// withCurrentCheck lets the install skip a build that is already active and healthy (update-matrix 12-05: a second
// identical install restarted the daemon, hostd and the updater); *current reports that it did.
func withCurrentCheck(ctx context.Context, current *bool) context.Context {
	return hostruntimecmd.WithCurrentCheck(ctx, func(ctx context.Context, source installsource.Source) bool {
		*current = installedCurrent(ctx, source)
		return *current
	})
}

// installedCurrent is sameBuildActive; tests replace it.
var installedCurrent = sameBuildActive

// sameBuildActive asks the updater, the daemon and hostd. Anything it cannot read means "not current": install as
// before, so a reinstall still repairs.
func sameBuildActive(ctx context.Context, source installsource.Source) bool {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second) // the sum of each probe's own bound (updater 5 s, hostd retries 6 s, ...)
	defer cancel()
	snapshot, snapshotErr := updateDependenciesOf(ctx).daemonSnapshot(ctx)
	health, healthErr := daemoncmd.ProbeHostd(ctx)
	hostdVersion := ""
	if healthErr == nil && health.Answering {
		hostdVersion = health.Version
	}
	var response updated.ControlResponse
	client, err := newUpdateControlClient(ctx, 5*time.Second)
	if err == nil {
		response, err = client.Status(ctx)
	}
	if err != nil {
		// A never-paired install runs only the daemon (no updater, no serving hostd until pairing): its installed file
		// decides. Pairing writes the machine registration; a paired machine without its updater is repaired instead.
		return snapshotErr == nil && healthErr == nil && !health.Answering && !machineRegistered() &&
			neverPaired(source, snapshot, installedBinaryMatches)
	}
	// The owner's `pb service stop` leaves no daemon to ask; installing the same build again changes nothing there either.
	ownerStopped := snapshotErr != nil && daemoncmd.OwnerStopped(ctx)
	if snapshotErr != nil && !ownerStopped {
		return false
	}
	return activeAndHealthy(source, response, snapshot, ownerStopped, hostdVersion, runtime.GOOS)
}

// activeAndHealthy: the updater's active build is exactly source (its bytes, distribution and update policy where
// the updater reports them; the Windows install also compares its committed record), nothing is pending or failed,
// the daemon runs that version and is ready or only cut off from the server, and hostd answers on that version (the
// Windows install probes hostd itself).
func activeAndHealthy(source installsource.Source, response updated.ControlResponse, snapshot localapi.Snapshot, ownerStopped bool, hostdVersion, goos string) bool {
	state := response.Transaction
	// Never paired: the install waits for enrollment (Pending without an activation), its daemon for a sign-in.
	unpaired := response.Pending && !response.Activating && !ownerStopped && snapshot.DaemonState == "awaiting_enrollment"
	identity := state.ActiveSource != nil && *state.ActiveSource == source && (unpaired || state.ActiveDigest == source.SHA256) ||
		goos == "windows" && state.ActiveSource == nil && state.ActiveDigest == source.SHA256 && state.ActiveVersion == source.Version
	daemon := ownerStopped || snapshot.DaemonVersion == source.Version && daemonHealthy(snapshot)
	// Parked (owner stop) or unpaired hosts may run no serving hostd; one that answers must run this build.
	hostd := hostdVersion == source.Version || goos == "windows" || (ownerStopped || unpaired) && hostdVersion == ""
	return source.SHA256 != "" && response.UpdateHealth() == "healthy" && (!response.Pending || unpaired) && !response.Activating &&
		!state.CommitPending && identity && daemon && hostd
}

// daemonHealthy: ready (or signed out), or degraded only because the server or the network cannot be reached (a reinstall cannot fix that; a local
// failure such as local access is what a reinstall repairs).
func daemonHealthy(snapshot localapi.Snapshot) bool {
	if snapshot.DaemonState == "ready" || snapshot.DaemonState == "awaiting_enrollment" { // signed out: pb login, not a reinstall
		return true
	}
	if snapshot.DaemonState != "degraded" || len(snapshot.Health) == 0 {
		return false
	}
	for _, item := range snapshot.Health {
		if item.Code != "control_plane_unavailable" && item.Code != localdaemon.NetworkDownCode && item.Severity != "info" {
			return false
		}
	}
	return true
}

// writeAlreadyCurrent reports an update from a file that is already the active build: nothing changed.
func writeAlreadyCurrent(command *cobra.Command, installed string, actual installsource.Source) error {
	if updateJSON(command) {
		return writeUpdateFromResult(command, actual.Version, installed, actual) // the same receipt, "changed": false
	}
	_, err := fmt.Fprintf(command.OutOrStdout(), "Paperboat %s is already installed; nothing changed.\n", actual.Version)
	return err
}

// neverPaired: the daemon of this build waits for a sign-in and the installed pb is source's exact bytes.
// shortcut: the recorded distribution is not compared (only root reads it), so `pb install` then `pb update --from`
// of the same file on an unpaired machine keeps the first one's update policy; compare it once the pending install's
// record is readable without the updater.
func neverPaired(source installsource.Source, snapshot localapi.Snapshot, matches func(installsource.Source) bool) bool {
	return runtime.GOOS != "windows" && snapshot.DaemonState == "awaiting_enrollment" && snapshot.DaemonVersion == source.Version &&
		matches(source)
}

// installedBinaryMatches: the installed pb of this account is source's bytes.
func installedBinaryMatches(source installsource.Source) bool {
	layout, err := service.UserLayout(runtime.GOOS, os.Getuid())
	return err == nil && source.Verify(layout.Binary) == nil
}

// machineRegistered: pairing has written this account's machine registration (or it cannot be told).
func machineRegistered() bool {
	root, err := helperconfig.DefaultStateRoot(os.Getenv)
	if err != nil {
		return true
	}
	_, err = os.Lstat(filepath.Join(root, "machine-registration.json"))
	return !errors.Is(err, os.ErrNotExist)
}
