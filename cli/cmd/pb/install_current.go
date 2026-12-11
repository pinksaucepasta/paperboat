package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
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

// adminCall is adminapi.Call; tests replace it.
var adminCall = adminapi.Call

// verifyInstalledBinary reports whether the installed binary is source's bytes; tests replace it.
var verifyInstalledBinary = func(source installsource.Source) bool {
	return source.Verify(hostruntimecmd.InstalledBinary()) == nil
}

// managedSSHRunningCheck is managedSSHRunning; tests replace it.
var managedSSHRunningCheck = managedSSHRunning

// sameBuildActive: paperboatd runs source's build, healthy, from the installed binary, with its managed sshd
// (serviceRunsBuild).
func sameBuildActive(ctx context.Context, source installsource.Source) bool {
	return serviceRunsBuild(ctx, source, serviceStatus, verifyInstalledBinary, managedSSHRunningCheck)
}

// serviceRunsBuild: paperboatd answers on its admin socket, runs source's version with its host child
// ready (or the machine switched off), the installed binary is source's bytes and the managed sshd, where the
// platform has one, passes pb doctor's check. Anything it cannot read means "not current": install as before, so a
// reinstall still repairs (a stopped or missing PaperboatSshd included).
func serviceRunsBuild(ctx context.Context, source installsource.Source, status func(context.Context) (adminapi.Status, error), installed func(installsource.Source) bool, managedSSH func(context.Context) bool) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	current, err := status(ctx)
	return err == nil && source.SHA256 != "" && current.Version == source.Version && (current.HostReady || !current.Online) && installed(source) && managedSSH(ctx)
}

// serviceStatus is paperboatd's OpStatus (any local account may read it).
func serviceStatus(ctx context.Context) (adminapi.Status, error) {
	var status adminapi.Status
	response, err := adminCall(ctx, adminapi.Request{Op: adminapi.OpStatus})
	if err != nil {
		return status, err
	}
	if !response.OK {
		return status, errors.New(response.Error)
	}
	return status, json.Unmarshal(response.Result, &status)
}
