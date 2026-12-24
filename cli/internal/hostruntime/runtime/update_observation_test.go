//go:build darwin || linux || windows

package runtime

import (
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/availability"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/rootupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/updateobservation"
)

func TestRuntimeUpdateObservationUsesPlatformChannelAndFences(t *testing.T) {
	prior := buildinfo.Distribution
	buildinfo.Distribution = "official"
	t.Cleanup(func() { buildinfo.Distribution = prior })
	now := time.Now().UTC()
	sender := &runtimeObservationSender{reporterVersion: "2026.08.20.12", installationGeneration: 4, workerGeneration: 9, osBootID: "boot-1"}
	observation := sender.updateObservationFrom(now, &availability.Observation{UpdateHealth: "healthy", UpdateRollbacks: 2}, nil, nil)
	if observation == nil || observation.State != "healthy" || observation.CurrentVersion != "2026.08.20.12" || observation.InstallationGeneration != 4 || observation.WorkerGeneration != 9 || observation.OSBootID != "boot-1" || observation.RollbackCount != 2 || observation.ObservedAt != now || observation.OperationID == "" {
		t.Fatalf("observation=%+v", observation)
	}
	wantChannel := "stable"
	if observation.Channel != wantChannel {
		t.Fatalf("channel=%q want %q", observation.Channel, wantChannel)
	}
	t.Setenv(httptransport.RouteEnv, "next") // a machine routed to next reports the channel its updater follows
	if got := sender.updateObservationFrom(now, &availability.Observation{UpdateHealth: "healthy"}, nil, nil); got == nil || got.Channel != "next" {
		t.Fatalf("routed to next: observation=%+v", got)
	}
	recovery := sender.updateObservationFrom(now, &availability.Observation{UpdateHealth: "recovery_required"}, nil, nil)
	if recovery == nil || recovery.State != "failed" || recovery.TargetVersion != sender.reporterVersion || recovery.ErrorCode != "recovery_required" {
		t.Fatalf("recovery observation=%+v", recovery)
	}
	if got := sender.updateObservationFrom(now, &availability.Observation{UpdateHealth: "unknown"}, nil, nil); got != nil {
		t.Fatalf("unknown updater emitted observation=%+v", got)
	}
}

func TestRuntimeUpdateObservationUsesUpdaterStatus(t *testing.T) {
	now := time.Now().UTC()
	sender := &runtimeObservationSender{reporterVersion: "2026.08.20.12", installationGeneration: 4, workerGeneration: 9, osBootID: "boot-1"}
	status := &rootupdate.Status{Version: "2026.08.20.13"}
	if observation := sender.updateObservationFrom(now, nil, status, nil); observation == nil || observation.State != "healthy" || observation.CurrentVersion != status.Version {
		t.Fatalf("healthy updater observation=%+v", observation)
	}
	if observation := sender.updateObservationFrom(now, nil, &rootupdate.Status{}, nil); observation == nil || observation.CurrentVersion != sender.reporterVersion {
		t.Fatalf("versionless updater observation=%+v", observation)
	}
	for _, result := range []string{"failed", "rolled_back"} {
		status = &rootupdate.Status{Version: "2026.08.20.13", Last: &rootupdate.Outcome{Result: result, To: "2026.08.20.14"}}
		if observation := sender.updateObservationFrom(now, nil, status, nil); observation == nil || observation.State != result || observation.CurrentVersion != status.Version || observation.TargetVersion != "2026.08.20.14" || observation.ErrorCode != "update_failed" {
			t.Fatalf("%s update observation=%+v", result, observation)
		}
	}
	if observation := sender.updateObservationFrom(now, nil, nil, adminapi.ErrUnavailable); observation == nil || observation.State != "failed" || observation.ErrorCode != "updater_unavailable" {
		t.Fatalf("unavailable updater observation=%+v", observation)
	}
}

func TestRuntimeUpdateObservationReportsCandidateAndActivation(t *testing.T) {
	now := time.Now().UTC()
	sender := &runtimeObservationSender{reporterVersion: "2026.11.08.4", installationGeneration: 4, workerGeneration: 9, osBootID: "boot-1"}
	for _, tc := range []struct {
		name, state, target string
		status              *rootupdate.Status
	}{
		{"healthy", "healthy", "", &rootupdate.Status{Version: "2026.11.08.4"}},
		{"up to date after a check", "healthy", "", &rootupdate.Status{Version: "2026.11.08.4", Last: &rootupdate.Outcome{Result: "up_to_date"}}},
		{"waiting for the window", "deferred", "2026.11.09.0", &rootupdate.Status{Version: "2026.11.08.4", Available: "2026.11.09.0", State: "waiting"}},
		{"a bad release is not offered", "healthy", "", &rootupdate.Status{Version: "2026.11.08.4", Available: "2026.11.09.0", Bad: []string{"2026.11.09.0"}}},
		{"a newer version outranks an old failure", "deferred", "2026.11.09.0", &rootupdate.Status{Version: "2026.11.08.4", Available: "2026.11.09.0", State: "waiting", Last: &rootupdate.Outcome{Result: "rolled_back", To: "2026.11.08.9"}}},
		{"newer than the server", "healthy", "", &rootupdate.Status{Version: "2026.11.08.4", ServerVersion: "2026.11.01.0", State: "newer"}},
		{"activating", "activating", "2026.11.09.0", &rootupdate.Status{Version: "2026.11.08.4", Available: "2026.11.09.0", Pending: &rootupdate.Pending{From: "2026.11.08.4", To: "2026.11.09.0"}}},
		// The pending update outranks the failure of an earlier one: it is the update in progress.
		{"activating after an earlier failure", "activating", "2026.11.09.0", &rootupdate.Status{Version: "2026.11.08.4", Pending: &rootupdate.Pending{To: "2026.11.09.0"}, Last: &rootupdate.Outcome{Result: "failed"}}},
	} {
		got := sender.updateObservationFrom(now, nil, tc.status, nil)
		if got == nil || got.State != tc.state || got.TargetVersion != tc.target || got.CurrentVersion != "2026.11.08.4" {
			t.Fatalf("%s observation=%+v", tc.name, got)
		}
	}
}

func TestRuntimeUpdateObservationReportsWithoutAvailabilityService(t *testing.T) {
	now := time.Now().UTC()
	sender := &runtimeObservationSender{
		reporterVersion:        "2026.08.20.12",
		installationGeneration: 4,
		workerGeneration:       9,
		osBootID:               "boot-1",
	}
	observation := sender.updateObservationFrom(now, nil, nil, nil)
	if observation == nil {
		t.Fatal("client observation is nil without an availability service")
	}
	if observation.State != "healthy" || observation.RollbackCount != 0 || observation.CurrentVersion != sender.reporterVersion {
		t.Fatalf("client observation=%+v", observation)
	}
}

func TestRuntimeUpdateObservationSeparatesCustomChannel(t *testing.T) {
	prior := buildinfo.Distribution
	t.Cleanup(func() { buildinfo.Distribution = prior })
	sender := &runtimeObservationSender{reporterVersion: "2026.08.20.12", installationGeneration: 4, workerGeneration: 9, osBootID: "boot-1"}
	for _, distribution := range []string{"custom", "official"} {
		buildinfo.Distribution = distribution
		want := "custom"
		if distribution == "official" {
			want = "stable"
		}
		for _, scenario := range []struct {
			status *rootupdate.Status
			err    error
		}{
			{}, {err: errors.New("unavailable")}, {status: &rootupdate.Status{Version: "2026.08.20.13"}}, {status: &rootupdate.Status{Version: "2026.08.20.13", Last: &rootupdate.Outcome{Result: "failed"}}},
		} {
			observation := sender.updateObservationFrom(time.Now(), nil, scenario.status, scenario.err)
			if observation == nil || observation.Channel != want {
				t.Fatalf("distribution %s: %+v", distribution, observation)
			}
		}
	}
}

// A waiting update names what it waits for, and a named version that cannot be installed is reported with the reason.
func TestRuntimeUpdateObservationNamesWhatAnUpdateWaitsFor(t *testing.T) {
	for _, tc := range []struct{ state, held, code string }{
		{"available", "", updateobservation.AutomaticOff}, {"needed", "", updateobservation.BelowMinimum},
		{"held", localapi.BusySSHStream, updateobservation.WaitingSSH}, {"held", localapi.BusyForward, updateobservation.WaitingTunnel},
		{"held", localapi.BusyFileTransfer, updateobservation.WaitingTransfer},
		{"withdrawn", "", updateobservation.VersionWithdrawn}, {"unknown", "", updateobservation.VersionUnknown},
	} {
		status := rootupdate.Status{Version: "2026.11.08.4", Available: "2026.11.09.0", ServerVersion: "2026.11.09.0", State: tc.state, Held: tc.held}
		if state, target, code := updateStateOf(status, status.Version); state != "deferred" || target != "2026.11.09.0" || code != tc.code {
			t.Errorf("%s %s: %s %s %s", tc.state, tc.held, state, target, code)
		}
	}
}
