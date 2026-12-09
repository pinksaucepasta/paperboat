package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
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
	if runtime.GOOS != "windows" {
		return serviceRunsBuild(ctx, source, serviceStatus, func(source installsource.Source) bool {
			return source.Verify(service.PaperboatdServiceBinary(runtime.GOOS)) == nil
		})
	}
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
		return false
	}
	// The owner's `pb service stop` leaves no daemon to ask; installing the same build again changes nothing there either.
	ownerStopped := snapshotErr != nil && daemoncmd.OwnerStopped(ctx)
	if snapshotErr != nil && !ownerStopped {
		return false
	}
	return activeAndHealthy(source, response, snapshot, ownerStopped, hostdVersion, runtime.GOOS)
}

// serviceRunsBuild (Linux, macOS): paperboatd answers on its admin socket, runs source's version with its host child
// ready (or the machine switched off), and the installed binary is source's bytes. Anything it cannot read means
// "not current": install as before, so a reinstall still repairs.
func serviceRunsBuild(ctx context.Context, source installsource.Source, status func(context.Context) (adminapi.Status, error), installed func(installsource.Source) bool) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	current, err := status(ctx)
	return err == nil && source.SHA256 != "" && current.Version == source.Version && (current.HostReady || !current.Online) && installed(source)
}

// serviceStatus is paperboatd's OpStatus (any local account may read it).
func serviceStatus(ctx context.Context) (adminapi.Status, error) {
	var status adminapi.Status
	response, err := adminapi.Call(ctx, adminapi.Request{Op: adminapi.OpStatus})
	if err != nil {
		return status, err
	}
	if !response.OK {
		return status, errors.New(response.Error)
	}
	return status, json.Unmarshal(response.Result, &status)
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
