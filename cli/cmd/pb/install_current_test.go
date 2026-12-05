package main

import (
	"runtime"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// A second install of the active healthy build is a no-op (update-matrix 12-05); anything a reinstall could repair,
// or a different build or update policy, still installs.
func TestActiveAndHealthy(t *testing.T) {
	source := installsource.Source{Version: "dev-1", SHA256: strings.Repeat("a", 64), Distribution: installsource.Custom}
	type parts struct {
		response updated.ControlResponse
		snapshot localapi.Snapshot
		stopped  bool
		host     string
		goos     string
	}
	healthy := func() parts {
		response := updated.ControlResponse{Status: "ok"}
		active := source
		response.Transaction.ActiveVersion, response.Transaction.ActiveDigest, response.Transaction.ActiveSource = source.Version, source.SHA256, &active
		return parts{response, localapi.Snapshot{DaemonVersion: source.Version, DaemonState: "ready"}, false, source.Version, "linux"}
	}
	check := func(p parts) bool { return activeAndHealthy(source, p.response, p.snapshot, p.stopped, p.host, p.goos) }
	if !check(healthy()) {
		t.Fatal("the active healthy build is not current")
	}
	offline := healthy()
	offline.snapshot.DaemonState = "degraded"
	offline.snapshot.Health = []localapi.HealthItem{{Code: "control_plane_unavailable", Severity: "error"}}
	if !check(offline) {
		t.Fatal("a daemon cut off from the server only is not current")
	}
	noNetwork := healthy()
	noNetwork.snapshot.DaemonState = "degraded"
	noNetwork.snapshot.Health = []localapi.HealthItem{{Code: "network_down", Severity: "error"}}
	if !check(noNetwork) {
		t.Fatal("a daemon without a network only is not current")
	}
	windows := healthy()
	windows.response.Transaction.ActiveSource, windows.host, windows.goos = nil, "", "windows"
	if !check(windows) {
		t.Fatal("Windows (hostd and the record are checked by the install) is not current")
	}
	windowsUnpaired := windows // never paired: the Windows updater reports the committed record's version and digest
	windowsUnpaired.response.Pending, windowsUnpaired.snapshot.DaemonState = true, "awaiting_enrollment"
	if !check(windowsUnpaired) {
		t.Fatal("an unpaired Windows machine on this build is not current")
	}
	windowsUnpaired.response.Transaction.ActiveVersion = "dev-0"
	if check(windowsUnpaired) {
		t.Fatal("an unpaired Windows machine on another version is current")
	}
	stopped := healthy() // pb service stop: no daemon to ask, hostd parked
	stopped.snapshot, stopped.stopped, stopped.host = localapi.Snapshot{}, true, ""
	if !check(stopped) {
		t.Fatal("an owner-stopped machine on this build is not current")
	}
	unpaired := healthy() // installed, never paired: the updater reports the pending install's source
	unpaired.response.Pending, unpaired.response.Transaction.ActiveDigest, unpaired.response.Transaction.ActiveVersion = true, "", ""
	unpaired.snapshot.DaemonState, unpaired.host = "awaiting_enrollment", ""
	if !check(unpaired) {
		t.Fatal("an unpaired machine on this build is not current")
	}
	for name, change := range map[string]func(*parts){
		"stopped, hostd other version": func(p *parts) { p.snapshot, p.stopped, p.host = localapi.Snapshot{}, true, "dev-0" },
		"stopped, other source": func(p *parts) {
			p.snapshot, p.stopped = localapi.Snapshot{}, true
			p.response.Transaction.ActiveSource.SHA256 = strings.Repeat("c", 64)
		},
		"unpaired, activation running": func(p *parts) {
			p.response.Pending, p.response.Activating, p.snapshot.DaemonState = true, true, "awaiting_enrollment"
		},
		"other bytes":          func(p *parts) { p.response.Transaction.ActiveDigest = strings.Repeat("b", 64) },
		"other update policy":  func(p *parts) { p.response.Transaction.ActiveSource.AutomaticUpdates = true },
		"other distribution":   func(p *parts) { p.response.Transaction.ActiveSource.Distribution = installsource.Official },
		"no recorded source":   func(p *parts) { p.response.Transaction.ActiveSource = nil },
		"activation pending":   func(p *parts) { p.response.Pending = true },
		"commit pending":       func(p *parts) { p.response.Transaction.CommitPending = true },
		"updater not ok":       func(p *parts) { p.response.Status = "error" },
		"daemon stopped":       func(p *parts) { p.snapshot.DaemonState = "stopped" },
		"daemon other version": func(p *parts) { p.snapshot.DaemonVersion = "dev-0" },
		"local access broken": func(p *parts) {
			p.snapshot.DaemonState = "degraded"
			p.snapshot.Health = []localapi.HealthItem{{Code: "local_access_unavailable", Severity: "error"}}
		},
		"hostd not answering": func(p *parts) { p.host = "" },
		"hostd other version": func(p *parts) { p.host = "dev-0" },
		"degraded, no reason": func(p *parts) { p.snapshot.DaemonState = "degraded" },
	} {
		p := healthy()
		change(&p)
		if check(p) {
			t.Errorf("%s: counted as current", name)
		}
	}
}

// An installed, never-paired machine (only the daemon runs) is current when the installed file is the same build.
func TestNeverPaired(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows checks its committed runtime record instead")
	}
	source := installsource.Source{Version: "dev-1", SHA256: strings.Repeat("a", 64)}
	waiting := localapi.Snapshot{DaemonVersion: source.Version, DaemonState: "awaiting_enrollment"}
	same := func(installsource.Source) bool { return true }
	if !neverPaired(source, waiting, same) {
		t.Fatal("the unpaired install of this build is not current")
	}
	if neverPaired(source, waiting, func(installsource.Source) bool { return false }) {
		t.Fatal("other installed bytes counted as current")
	}
	for _, snapshot := range []localapi.Snapshot{{DaemonVersion: "dev-0", DaemonState: "awaiting_enrollment"}, {DaemonVersion: source.Version, DaemonState: "ready"}} {
		if neverPaired(source, snapshot, same) {
			t.Errorf("%+v counted as never paired and current", snapshot)
		}
	}
}
