package localdaemon

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents/eventstest"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

type machineResult struct {
	machines []api.UserMachine
	err      error
}

type scriptedMachineSource struct {
	mu      sync.Mutex
	results []machineResult
	index   int
}

func (*scriptedMachineSource) APIHost() string { return "api.example.test" }

// apiDown is the Paperboat API not answering a request.
func apiDown(path string) error {
	return &url.Error{Op: "Get", URL: "https://api.example.test" + path, Err: context.DeadlineExceeded}
}

type completionMachineSource struct{ *scriptedMachineSource }

func (s completionMachineSource) ListCompletionItems(context.Context, []api.UserMachine) ([]localapi.CompletionItem, error) {
	return []localapi.CompletionItem{{Kind: "machine", Value: "studio", Description: "Studio - ready", EnvironmentID: "environment_1"}}, nil
}

func (s *scriptedMachineSource) ListUserMachines(context.Context) ([]api.UserMachine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	index := s.index
	if index >= len(s.results) {
		index = len(s.results) - 1
	} else {
		s.index++
	}
	return s.results[index].machines, s.results[index].err
}

func newTestInventory(t *testing.T, source MachineSource, clock func() time.Time) (*Inventory, *localapi.SnapshotStore) {
	t.Helper()
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: time.Second, RequestTimeout: time.Second, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	return inventory, store
}

func TestInventoryPublishesSortedAuthoritativeMachines(t *testing.T) {
	now := time.Date(2026, 8, 4, 8, 0, 0, 0, time.UTC)
	observed := now.Add(-time.Minute)
	source := &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{
		{ID: "machine_2", Alias: "studio-mac", InstallationGeneration: 0, Capabilities: api.MachineCapabilities{FileReceive: api.MachineCapability{Configured: true}}},
		{ID: "machine_1", Alias: "build-host", Online: true, InstallationGeneration: 7, SSHAuthority: api.SSHAuthority{TargetGeneration: 7, HostKeyGeneration: 7}, SSHLocalReady: true, RuntimeDiagnostics: api.RuntimeDiagnostics{ObservedAt: &observed}, Capabilities: api.MachineCapabilities{FileReceive: api.MachineCapability{Configured: true, Observed: true}, TunnelHost: api.MachineCapability{Configured: true, Observed: true}}},
		{ID: "machine_3", Alias: "build-host", State: "revoked", InstallationGeneration: 2},
	}}}}
	inventory, store := newTestInventory(t, source, func() time.Time { return now })
	if err := inventory.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Generation != 1 || snapshot.DaemonState != "ready" || !snapshot.ObservedAt.Equal(now) || len(snapshot.Machines) != 3 {
		t.Fatalf("snapshot=%#v", snapshot)
	}
	ready, revoked, stopped := snapshot.Machines[0], snapshot.Machines[1], snapshot.Machines[2]
	if ready.ID != "machine_1" || ready.RuntimeState != "ready" || !ready.Eligible || ready.Generation != 7 || ready.TransferReadiness != "ready" || ready.LeaseReadiness != "ready" || ready.SSHReadiness != "ready" || ready.LastObservedAt == nil || !ready.LastObservedAt.Equal(observed) {
		t.Fatalf("ready=%#v", ready)
	}
	if revoked.ID != "machine_3" || revoked.RuntimeState != "failed" || revoked.Eligible || len(revoked.Health) != 1 || revoked.Health[0].Code != "machine_unavailable" {
		t.Fatalf("revoked=%#v", revoked)
	}
	if stopped.ID != "machine_2" || stopped.RuntimeState != "stopped" || stopped.Eligible || stopped.Generation != 0 || stopped.TransferReadiness != "degraded" || stopped.LeaseReadiness != "unavailable" {
		t.Fatalf("stopped=%#v", stopped)
	}
}

func TestInventoryRefreshRetainsDaemonVersionAcrossPublications(t *testing.T) {
	now := time.Date(2026, 8, 4, 8, 0, 0, 0, time.UTC)
	controlPlaneErr := errors.New("control plane unavailable")
	source := &scriptedMachineSource{results: []machineResult{
		{machines: []api.UserMachine{{ID: "machine_1", Alias: "before", InstallationGeneration: 1}}},
		{err: controlPlaneErr},
		{machines: []api.UserMachine{{ID: "machine_1", Alias: "after", InstallationGeneration: 1}}},
	}}
	inventory, store := newTestInventory(t, source, func() time.Time { return now })

	if err := inventory.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	first, err := store.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first.DaemonVersion != buildinfo.Version {
		t.Fatalf("first daemon version=%q want=%q", first.DaemonVersion, buildinfo.Version)
	}

	if err := inventory.Refresh(context.Background()); !errors.Is(err, controlPlaneErr) {
		t.Fatalf("degraded refresh err=%v", err)
	}
	degraded, err := store.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if degraded.Generation != first.Generation+1 || degraded.DaemonVersion != buildinfo.Version {
		t.Fatalf("degraded snapshot=%#v want generation=%d version=%q", degraded, first.Generation+1, buildinfo.Version)
	}

	if err := inventory.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	recovered, err := store.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Generation != degraded.Generation+1 || recovered.DaemonVersion != buildinfo.Version {
		t.Fatalf("recovered snapshot=%#v want generation=%d version=%q", recovered, degraded.Generation+1, buildinfo.Version)
	}
}

func TestInventoryDoesNotPublishReadyBeforeMachineReconciliation(t *testing.T) {
	now := time.Date(2026, 8, 4, 8, 30, 0, 0, time.UTC)
	store, err := localapi.NewSnapshotStore(&localapi.Snapshot{
		Schema: localapi.SnapshotSchemaV1, Generation: 1, ObservedAt: now,
		DaemonState: "starting", DaemonVersion: buildinfo.Version,
	})
	if err != nil {
		t.Fatal(err)
	}
	reconcileStarted := make(chan struct{})
	releaseReconcile := make(chan struct{})
	onMachinesState := make(chan string, 1)
	inventory, err := NewInventory(InventoryConfig{
		Source:          &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}},
		Store:           store,
		RefreshInterval: time.Second,
		RequestTimeout:  time.Second,
		Clock:           func() time.Time { return now.Add(time.Second) },
		ReconcileMachines: func(ctx context.Context, _ []api.UserMachine, _ Reads) error {
			close(reconcileStarted)
			select {
			case <-releaseReconcile:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		OnMachines: func(ctx context.Context, _ []api.UserMachine) {
			snapshot, snapshotErr := store.Snapshot(ctx)
			if snapshotErr != nil {
				onMachinesState <- "snapshot-error"
				return
			}
			onMachinesState <- snapshot.DaemonState
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- inventory.Refresh(context.Background()) }()
	select {
	case <-reconcileStarted:
	case <-time.After(time.Second):
		t.Fatal("machine reconciliation did not start")
	}
	beforeRelease, err := store.Snapshot(context.Background())
	if err != nil || beforeRelease.DaemonState != "starting" || beforeRelease.Generation != 1 || len(beforeRelease.Machines) != 0 {
		t.Fatalf("snapshot before reconciliation completed=%#v err=%v", beforeRelease, err)
	}
	select {
	case state := <-onMachinesState:
		t.Fatalf("post-publication callback ran before reconciliation completed with state %q", state)
	default:
	}
	close(releaseReconcile)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("inventory refresh did not finish after reconciliation was released")
	}
	afterRelease, err := store.Snapshot(context.Background())
	if err != nil || afterRelease.DaemonState != "ready" || afterRelease.Generation != 2 || len(afterRelease.Machines) != 1 {
		t.Fatalf("snapshot after reconciliation=%#v err=%v", afterRelease, err)
	}
	select {
	case state := <-onMachinesState:
		if state != "ready" {
			t.Fatalf("post-publication callback observed state %q, want ready", state)
		}
	case <-time.After(time.Second):
		t.Fatal("post-publication callback did not run")
	}
}

func TestInventoryReconciliationFailurePublishesDegradedMachinesAndRecovers(t *testing.T) {
	now := time.Date(2026, 8, 4, 8, 45, 0, 0, time.UTC)
	clockCalls := 0
	clock := func() time.Time {
		clockCalls++
		return now.Add(time.Duration(clockCalls) * time.Second)
	}
	reconcileErr := errors.New("local machine access unavailable")
	reconcileCalls := 0
	refreshErrors := make(chan error, 2)
	postPublish := make(chan localapi.Snapshot, 2)
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := NewInventory(InventoryConfig{
		Source:          &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}},
		Store:           store,
		RefreshInterval: time.Second,
		RequestTimeout:  time.Second,
		Clock:           clock,
		ReconcileMachines: func(context.Context, []api.UserMachine, Reads) error {
			reconcileCalls++
			if reconcileCalls == 1 {
				return reconcileErr
			}
			return nil
		},
		OnRefresh: func(err error) { refreshErrors <- err },
		OnMachines: func(ctx context.Context, _ []api.UserMachine) {
			snapshot, snapshotErr := store.Snapshot(ctx)
			if snapshotErr != nil {
				postPublish <- localapi.Snapshot{}
				return
			}
			postPublish <- snapshot
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	inventory.setupSince = time.Unix(1, 0) // past start-up: a failure is degraded

	if err := inventory.Refresh(context.Background()); !errors.Is(err, reconcileErr) {
		t.Fatalf("degraded refresh err=%v", err)
	}
	first, err := store.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first.DaemonState != "degraded" || len(first.Machines) != 1 || first.Machines[0].ID != "machine_1" || len(first.Health) != 1 {
		t.Fatalf("degraded snapshot=%#v", first)
	}
	health := first.Health[0]
	if health.Code != "local_access_unavailable" || health.Severity != "error" || !strings.HasPrefix(health.Title, "Local machine access is unavailable: a local access step failed (") || health.Recovery != "Check Paperboat local access settings and repair the installation" || health.ETag != health.Code || health.BrokenSince == nil {
		t.Fatalf("local access health=%#v", health)
	}
	if diagnosticErr := <-refreshErrors; !errors.Is(diagnosticErr, reconcileErr) {
		t.Fatalf("refresh diagnostic error=%v", diagnosticErr)
	}
	if published := <-postPublish; published.DaemonState != "degraded" || len(published.Machines) != 1 || len(published.Health) != 1 || published.Health[0].Code != "local_access_unavailable" {
		t.Fatalf("post-publication callback observed %#v", published)
	}

	if err := inventory.Refresh(context.Background()); err != nil {
		t.Fatalf("recovered refresh err=%v", err)
	}
	second, err := store.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if second.DaemonState != "ready" || len(second.Machines) != 1 || len(second.Health) != 0 || second.Generation != first.Generation+1 {
		t.Fatalf("recovered snapshot=%#v", second)
	}
	if diagnosticErr := <-refreshErrors; diagnosticErr != nil {
		t.Fatalf("recovered refresh diagnostic error=%v", diagnosticErr)
	}
	if published := <-postPublish; published.DaemonState != "ready" || len(published.Health) != 0 {
		t.Fatalf("post-publication callback observed %#v", published)
	}
}

func TestInventoryBoundsMachineReconciliationByRequestTimeout(t *testing.T) {
	now := time.Date(2026, 8, 4, 9, 15, 0, 0, time.UTC)
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := NewInventory(InventoryConfig{
		Source:          &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}},
		Store:           store,
		RefreshInterval: time.Second,
		RequestTimeout:  20 * time.Millisecond,
		Clock:           func() time.Time { return now },
		ReconcileMachines: func(ctx context.Context, _ []api.UserMachine, _ Reads) error {
			<-ctx.Done()
			return ctx.Err()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	inventory.setupSince = time.Unix(1, 0) // past start-up: a failure is degraded
	started := time.Now()
	err = inventory.Refresh(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > time.Second {
		t.Fatalf("refresh err=%v elapsed=%s", err, time.Since(started))
	}
	snapshot, err := store.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.DaemonState != "degraded" || len(snapshot.Machines) != 1 || len(snapshot.Health) != 1 || snapshot.Health[0].Code != "local_access_unavailable" {
		t.Fatalf("timed-out reconciliation snapshot=%#v", snapshot)
	}
}

func TestInventoryPublishesBoundedCompletionProjection(t *testing.T) {
	now := time.Date(2026, 8, 4, 8, 0, 0, 0, time.UTC)
	source := completionMachineSource{&scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio", EnvironmentID: "environment_1"}}}}}}
	inventory, _ := newTestInventory(t, source, func() time.Time { return now })
	if err := inventory.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	projection, err := inventory.Completions(context.Background())
	if err != nil || !projection.ObservedAt.Equal(now) || len(projection.Items) != 1 || projection.Items[0].Value != "studio" {
		t.Fatalf("projection=%#v err=%v", projection, err)
	}
	projection.Items[0].Value = "changed"
	again, _ := inventory.Completions(context.Background())
	if again.Items[0].Value != "studio" {
		t.Fatal("completion projection was not cloned")
	}
}

func TestInventoryClassifiesSSHAuthorityTransitions(t *testing.T) {
	base := api.UserMachine{ID: "machine_1", Alias: "studio", Online: true, InstallationGeneration: 4, SSHLocalReady: true}
	tests := []struct {
		name      string
		machine   api.UserMachine
		readiness string
		health    string
	}{
		{name: "missing target", machine: base, readiness: "unavailable", health: "ssh_target_not_ready"},
		{name: "no ssh server (no host keys ever)", machine: func() api.UserMachine { value := base; value.SSHAuthority.TargetGeneration = 4; return value }(), readiness: "degraded", health: "ssh_host_keys_unpublished"},
		{name: "changed host keys", machine: func() api.UserMachine {
			value := base
			value.SSHAuthority = api.SSHAuthority{TargetGeneration: 4, HostKeyGeneration: 3}
			return value
		}(), readiness: "degraded", health: "ssh_host_key_changed"},
		{name: "stale generation", machine: func() api.UserMachine {
			value := base
			value.SSHAuthority = api.SSHAuthority{TargetGeneration: 3, HostKeyGeneration: 3}
			return value
		}(), readiness: "degraded", health: "ssh_target_not_ready"},
		{name: "ready", machine: func() api.UserMachine {
			value := base
			value.SSHAuthority = api.SSHAuthority{TargetGeneration: 4, HostKeyGeneration: 4}
			return value
		}(), readiness: "ready"},
		{name: "ssh server stopped", machine: func() api.UserMachine {
			value := base
			value.SSHAuthority = api.SSHAuthority{TargetGeneration: 4, HostKeyGeneration: 4, Unreachable: true}
			return value
		}(), readiness: "degraded", health: "sshd_unreachable"},
		{name: "managed ssh turned off", machine: func() api.UserMachine {
			value := base
			value.SSHAuthority = api.SSHAuthority{TargetGeneration: 4, HostKeyGeneration: 4}
			value.Permissions = []string{"terminal"}
			return value
		}(), readiness: "unavailable", health: "ssh_turned_off"},
		{name: "local integration starting", machine: func() api.UserMachine {
			value := base
			value.SSHAuthority = api.SSHAuthority{TargetGeneration: 4, HostKeyGeneration: 4}
			value.SSHLocalReady = false
			return value
		}(), readiness: "degraded", health: "machine_services_starting"},
		{name: "local integration unavailable", machine: func() api.UserMachine {
			value := base
			value.SSHAuthority = api.SSHAuthority{TargetGeneration: 4, HostKeyGeneration: 4}
			value.SSHLocalReady = false
			value.SSHLocalCode = "ssh_target_not_ready"
			return value
		}(), readiness: "degraded", health: "ssh_target_not_ready"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			status := mapMachines([]api.UserMachine{test.machine})[0]
			if status.SSHReadiness != test.readiness {
				t.Fatalf("readiness=%q status=%#v", status.SSHReadiness, status)
			}
			if test.health == "" {
				if len(status.Health) != 0 {
					t.Fatalf("health=%#v", status.Health)
				}
			} else if len(status.Health) != 1 || status.Health[0].Code != test.health {
				t.Fatalf("health=%#v", status.Health)
			}
			if test.name == "local integration unavailable" && status.Health[0].Recovery != managedSSHDoctorRecovery {
				t.Fatalf("recovery=%q", status.Health[0].Recovery)
			}
		})
	}
}

// A Windows machine that could not install OpenSSH still pairs; its item names the Windows next step, and pb ssh
// refuses with it (sshTargetHealth reads ssh_ items).
func TestInventoryNamesTheWindowsStepForAMachineWithoutManagedSSH(t *testing.T) {
	machine := api.UserMachine{ID: "machine_1", Alias: "studio", Online: true, InstallationGeneration: 4, SSHLocalReady: true}
	linux := mapMachines([]api.UserMachine{machine})[0]
	machine.Platform = "windows"
	windows := mapMachines([]api.UserMachine{machine})[0]
	for _, status := range []localapi.MachineStatus{linux, windows} {
		if status.RuntimeState != "ready" || !status.Eligible || status.SSHReadiness != "unavailable" || len(status.Health) != 1 || status.Health[0].Code != "ssh_target_not_ready" || status.Health[0].Severity != "warning" {
			t.Fatalf("status=%#v", status)
		}
	}
	if item := windows.Health[0]; item.Title != "Managed SSH is not ready" || item.Recovery != managedSSHWindowsTargetRecovery || !strings.Contains(item.Recovery, "pb doctor --repair") {
		t.Fatalf("windows item=%#v", item)
	}
	if item := linux.Health[0]; item.Title != "SSH target is not ready" || strings.Contains(item.Recovery, "winget") {
		t.Fatalf("linux item=%#v", item)
	}
}

// A Windows machine that paired without OpenSSH and has no host keys yet is told the Windows step, never to
// "start an SSH server (sshd)".
func TestInventoryNamesTheWindowsStepWhileHostKeysAreUnpublished(t *testing.T) {
	machine := api.UserMachine{ID: "machine_1", Alias: "studio", Online: true, InstallationGeneration: 4, SSHLocalReady: true}
	machine.SSHAuthority.TargetGeneration = 4
	linux := mapMachines([]api.UserMachine{machine})[0]
	machine.Platform = "windows"
	windows := mapMachines([]api.UserMachine{machine})[0]
	for _, status := range []localapi.MachineStatus{linux, windows} {
		if len(status.Health) != 1 || status.Health[0].Code != "ssh_host_keys_unpublished" || status.Health[0].Severity != "info" {
			t.Fatalf("status=%#v", status)
		}
	}
	if recovery := windows.Health[0].Recovery; strings.Contains(recovery, "sshd") || !strings.Contains(recovery, "pb doctor --repair") || !strings.Contains(recovery, "installer") {
		t.Fatalf("windows recovery=%q", recovery)
	}
	if recovery := linux.Health[0].Recovery; recovery != sshHostKeysUnpublishedRecovery {
		t.Fatalf("linux recovery=%q", recovery)
	}
}

func TestInventoryProjectsOnlyTypedUpdateHealth(t *testing.T) {
	observed := time.Now().UTC()
	base := api.UserMachine{ID: "machine_1", Alias: "studio", Availability: api.AvailabilityPolicy{Schema: "paperboat.availability-policy/v1", ObservedAt: &observed}}
	for name, test := range map[string]struct {
		value string
		want  string
	}{
		"healthy":           {value: "healthy", want: "healthy"},
		"recovery required": {value: "recovery_required", want: "recovery_required"},
		"unrecognized":      {value: "journal:/private/path", want: "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			machine := base
			machine.Availability.UpdateHealth = test.value
			if got := mapMachines([]api.UserMachine{machine})[0].UpdateHealth; got != test.want {
				t.Fatalf("update health=%q want=%q", got, test.want)
			}
		})
	}
}

func TestInventoryPublishesOnlySemanticTransitionsAndPreservesLastGoodMachines(t *testing.T) {
	now := time.Date(2026, 8, 4, 9, 0, 0, 0, time.UTC)
	clockCalls := 0
	clock := func() time.Time {
		clockCalls++
		return now.Add(time.Duration(clockCalls) * time.Minute)
	}
	machines := []api.UserMachine{{ID: "machine_1", Alias: "studio", Online: true, InstallationGeneration: 3}}
	unavailable := apiDown("/v1/machines")
	source := &scriptedMachineSource{results: []machineResult{{machines: machines}, {machines: machines}, {err: unavailable}, {err: unavailable}, {machines: machines}, {machines: machines}}}
	inventory, store := newTestInventory(t, source, clock)

	if err := inventory.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	initial, _ := store.Snapshot(context.Background())
	if err := inventory.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	duplicate, _ := store.Snapshot(context.Background())
	if duplicate.Generation != initial.Generation || !duplicate.ObservedAt.Equal(initial.ObservedAt) {
		t.Fatalf("duplicate=%#v initial=%#v", duplicate, initial)
	}
	if err := inventory.Refresh(context.Background()); !errors.Is(err, unavailable) {
		t.Fatalf("failure err=%v", err)
	}
	degraded, _ := store.Snapshot(context.Background())
	if degraded.Generation != initial.Generation+1 || degraded.DaemonState != "degraded" || len(degraded.Health) != 1 || len(degraded.Machines) != 1 || degraded.Machines[0].ID != "machine_1" {
		t.Fatalf("degraded=%#v", degraded)
	}
	if err := inventory.Refresh(context.Background()); !errors.Is(err, unavailable) {
		t.Fatalf("repeat failure err=%v", err)
	}
	repeated, _ := store.Snapshot(context.Background())
	if repeated.Generation != degraded.Generation || !repeated.ObservedAt.Equal(degraded.ObservedAt) || repeated.Health[0].BrokenSince == nil || degraded.Health[0].BrokenSince == nil || !repeated.Health[0].BrokenSince.Equal(*degraded.Health[0].BrokenSince) {
		t.Fatalf("repeated=%#v degraded=%#v", repeated, degraded)
	}
	if err := inventory.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	recovered, _ := store.Snapshot(context.Background())
	if recovered.Generation != degraded.Generation+1 || recovered.DaemonState != "ready" || len(recovered.Health) != 0 {
		t.Fatalf("recovered=%#v", recovered)
	}
	if err := inventory.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	stable, _ := store.Snapshot(context.Background())
	if stable.Generation != recovered.Generation || !stable.ObservedAt.Equal(recovered.ObservedAt) {
		t.Fatalf("stable=%#v recovered=%#v", stable, recovered)
	}
}

type blockingMachineSource struct{}

func (blockingMachineSource) ListUserMachines(ctx context.Context) ([]api.UserMachine, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestInventoryBoundsRequestsAndRunStopsOnCancellation(t *testing.T) {
	now := time.Date(2026, 8, 4, 10, 0, 0, 0, time.UTC)
	store, _ := localapi.NewSnapshotStore(nil)
	inventory, err := NewInventory(InventoryConfig{Source: blockingMachineSource{}, Store: store, RefreshInterval: time.Second, RequestTimeout: 10 * time.Millisecond, Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := inventory.Refresh(context.Background()); !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > time.Second {
		t.Fatalf("err=%v elapsed=%s", err, time.Since(started))
	}
	snapshot, snapshotErr := store.Snapshot(context.Background())
	if snapshotErr != nil || snapshot.DaemonState != "degraded" || len(snapshot.Health) != 1 {
		t.Fatalf("snapshot=%#v err=%v", snapshot, snapshotErr)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("run err=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("inventory did not stop")
	}
}

func TestInventoryRejectsInvalidConfiguration(t *testing.T) {
	store, _ := localapi.NewSnapshotStore(nil)
	if _, err := NewInventory(InventoryConfig{Store: store}); !errors.Is(err, ErrInvalidInventoryConfig) {
		t.Fatalf("missing source err=%v", err)
	}
	if _, err := NewInventory(InventoryConfig{Source: &scriptedMachineSource{results: []machineResult{{}}}, Store: store, RefreshInterval: time.Millisecond}); !errors.Is(err, ErrInvalidInventoryConfig) {
		t.Fatalf("short interval err=%v", err)
	}
}

// An inventory change published by the server refreshes the machine list at once, although the
// periodic refresh is far away.
func TestInventoryRefreshesWhenTheServerReportsAChange(t *testing.T) {
	source := &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}}
	var refreshes atomic.Int32
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, subscriptions, plane := eventstest.Start(t, time.Hour, machineevents.TopicInventory)
	inventory, err := NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: time.Hour, RequestTimeout: time.Second, Events: subscriptions[0], EventRefreshSpacing: time.Millisecond, OnRefresh: func(error) { refreshes.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	waitFor := func(want int32) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for refreshes.Load() < want {
			if time.Now().After(deadline) {
				t.Fatalf("refreshes=%d, want %d", refreshes.Load(), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitFor(1)
	plane.Publish(machineevents.TopicInventory)
	waitFor(2)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("run ended with %v", err)
	}
}

// A burst of inventory changes (one machine change bumps every daemon's topic on a busy account) folds into
// one refresh per spacing instead of one machine-list download per change.
func TestInventoryFoldsChangesWithinTheSpacingIntoOneRefresh(t *testing.T) {
	source := &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}}
	var refreshes atomic.Int32
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, subscriptions, plane := eventstest.Start(t, time.Hour, machineevents.TopicInventory)
	const spacing = 300 * time.Millisecond
	inventory, err := NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: time.Hour, RequestTimeout: time.Second, Events: subscriptions[0], EventRefreshSpacing: spacing, OnRefresh: func(error) { refreshes.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	// A change that comes before the event stream was healthy once is read at once, beside the folded refresh.
	for refreshes.Load() < 1 || !subscriptions[0].Healthy() {
		if time.Now().After(deadline) {
			t.Fatal("no first refresh, or no healthy event stream")
		}
		time.Sleep(5 * time.Millisecond)
	}
	started := time.Now()
	for n := 0; n < 20; n++ { // 20 changes inside one spacing
		plane.Publish(machineevents.TopicInventory)
		time.Sleep(spacing / 40)
	}
	time.Sleep(spacing + spacing/2 - time.Since(started))
	if got := refreshes.Load(); got != 2 {
		t.Fatalf("refreshes after 20 changes within %v = %d, want 2 (the first and one folded refresh)", spacing, got)
	}
	time.Sleep(spacing)
	if got := refreshes.Load(); got > 3 {
		t.Fatalf("refreshes kept running after the burst: %d", got)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("run ended with %v", err)
	}
}

// A change shows within the bounded debounce plus one refresh, including on a slow control plane.
// With the default two-second debounce this remains within inventory-freshness's 30-second bound.
func TestInventoryChangeIsShownWithinDebouncePlusOneRefresh(t *testing.T) {
	const spacing, duration = time.Second, 500 * time.Millisecond
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, subscriptions, plane := eventstest.Start(t, time.Hour, machineevents.TopicInventory)
	refreshed := make(chan time.Time, 8)
	inventory, err := NewInventory(InventoryConfig{Source: slowMachineSource{delay: duration}, Store: store, RefreshInterval: time.Hour,
		RequestTimeout: 5 * time.Second, Events: subscriptions[0], EventRefreshSpacing: spacing, OnRefresh: func(error) { refreshed <- time.Now() }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	select {
	case <-refreshed:
	case <-time.After(5 * time.Second):
		t.Fatal("no first refresh")
	}
	changed := time.Now() // just after a refresh finished
	plane.Publish(machineevents.TopicInventory)
	select {
	case shown := <-refreshed:
		if took := shown.Sub(changed); took > spacing+duration+100*time.Millisecond {
			t.Fatalf("a change after a refresh was shown after %v, want within debounce (%v) plus one refresh", took.Round(10*time.Millisecond), spacing)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the change was never refreshed")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("run ended with %v", err)
	}
}

type slowMachineSource struct{ delay time.Duration }

func (s slowMachineSource) ListUserMachines(ctx context.Context) ([]api.UserMachine, error) {
	select {
	case <-time.After(s.delay):
		return []api.UserMachine{{ID: "machine_1", Alias: "studio"}}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// On a slow control plane the machine list uses most of a request budget. The local reconcile that
// follows must still get a whole budget; before, it inherited the remainder, timed out, and the
// daemon withdrew every machine route.
func TestInventoryReconcileDoesNotInheritTheListingsTimeBudget(t *testing.T) {
	store, _ := localapi.NewSnapshotStore(nil)
	var reconcileErr error
	inventory, err := NewInventory(InventoryConfig{
		Source: slowMachineSource{delay: 120 * time.Millisecond}, Store: store, RefreshInterval: time.Second, RequestTimeout: 200 * time.Millisecond,
		Clock: time.Now,
		ReconcileMachines: func(ctx context.Context, _ []api.UserMachine, _ Reads) error {
			select {
			case <-time.After(120 * time.Millisecond):
			case <-ctx.Done():
				reconcileErr = ctx.Err()
			}
			return reconcileErr
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := inventory.Refresh(context.Background()); err != nil || reconcileErr != nil {
		t.Fatalf("refresh err = %v, reconcile err = %v; want both stages inside their own budgets", err, reconcileErr)
	}
}

// The local reconcile asks the server for credentials, browser services and certificates. When it
// failed because the server did not answer, the daemon said "Local machine access is unavailable", which
// sent people to their local settings and made an update treat a slow server as a broken installation
// and roll back at once. It reports the control plane instead; any other reconcile
// failure stays local.
func TestControlPlaneUnavailableNamesAnUnreachableProxy(t *testing.T) {
	proxy := &url.Error{Op: "Get", URL: "https://api.example.test/v1/me", Err: &httptransport.ProxyError{Failure: httptransport.ProxyUnreachable}}
	if item := controlPlaneUnavailableHealth(nil, time.Unix(1, 0), api.MaintenanceRefusal(503, "maintenance", map[string]any{"text": "New machines."}), false)[0]; item.Code != "maintenance" || item.Title != "Paperboat is under maintenance." || item.Recovery != "New machines." {
		t.Fatalf("maintenance is shown as %+v", item)
	}
	named := controlPlaneUnavailableHealth(nil, time.Unix(1, 0), fmt.Errorf("refresh: %w", proxy), false)[0]
	plain := controlPlaneUnavailableHealth(nil, time.Unix(1, 0), &url.Error{Op: "Get", URL: "https://api.example.test/v1/me", Err: context.DeadlineExceeded}, false)[0]
	if named.Code != "control_plane_unavailable" || !strings.Contains(named.Title, "proxy") || !strings.Contains(named.Recovery, "PAPERBOAT_HTTPS_PROXY") {
		t.Fatalf("an unreachable proxy is not named: %+v", named)
	}
	if strings.Contains(plain.Title, "proxy") || plain.Code != named.Code {
		t.Fatalf("a plain outage mentions a proxy: %+v", plain)
	}
}

// Behind a TLS-inspecting proxy whose CA is not trusted every Paperboat call fails: the control-plane item names the untrusted certificate and how to trust it.
func TestControlPlaneUnavailableNamesAnUntrustedCertificate(t *testing.T) {
	cause := &url.Error{Op: "Get", URL: "https://api.example.test/v1/machines", Err: &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}}
	item := controlPlaneUnavailableHealth(nil, time.Unix(1, 0), fmt.Errorf("refresh: %w", cause), false)[0]
	if item.Code != "control_plane_unavailable" || !strings.Contains(item.Title, "certificate") || !strings.Contains(item.Title, "unknown authority") || !strings.Contains(item.Recovery, "trust store") {
		t.Fatalf("an untrusted certificate is not named: %+v", item)
	}
}

func TestInventoryReconcileFailureCausedByTheServerReportsTheControlPlane(t *testing.T) {
	for name, test := range map[string]struct {
		err  error
		want string
	}{
		"server deadline":     {fmt.Errorf("refresh authorized local browser services: %w", &url.Error{Op: "Get", URL: "https://api.example.test/v1/machine-services", Err: context.DeadlineExceeded}), "control_plane_unavailable"},
		"local deadline":      {fmt.Errorf("apply local machine access: %w", context.DeadlineExceeded), "local_access_unavailable"},
		"server unavailable":  {fmt.Errorf("coordinator: %w", &api.APIError{Status: 503, Code: "temporarily_unavailable"}), "control_plane_unavailable"},
		"local guard failure": {errors.New("apply local machine access: machine guard refused"), "local_access_unavailable"},
		"server refused":      {&api.APIError{Status: 403, Code: "forbidden"}, "local_access_unavailable"},
		// A peer or local service not answering is not the control plane.
		"peer deadline": {fmt.Errorf("apply browser routes: %w", &url.Error{Op: "Get", URL: "http://100.64.0.7:38080/health", Err: context.DeadlineExceeded}), "local_access_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			store, err := localapi.NewSnapshotStore(nil)
			if err != nil {
				t.Fatal(err)
			}
			inventory, err := NewInventory(InventoryConfig{
				Source:            &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}},
				Store:             store,
				RefreshInterval:   time.Second,
				RequestTimeout:    time.Second,
				ReconcileMachines: func(context.Context, []api.UserMachine, Reads) error { return test.err },
			})
			if err != nil {
				t.Fatal(err)
			}
			inventory.setupSince = time.Unix(1, 0) // past start-up: a failure is degraded
			_ = inventory.Refresh(context.Background())
			snapshot, err := store.Snapshot(context.Background())
			if err != nil || snapshot.DaemonState != "degraded" || len(snapshot.Health) != 1 || snapshot.Health[0].Code != test.want || len(snapshot.Machines) != 1 {
				t.Fatalf("snapshot=%#v err=%v, want degraded with %s and the machine kept", snapshot, err, test.want)
			}
		})
	}
}

// A machine without published host keys is shown as publishing (a fresh container still installing, ltc-d7), with
// no cloned-image text. A machine sharing host keys with another (a cloned image) gets a plain warning that never
// blocks pb ssh (no ssh_ code), both while publishing and once ready.
func TestUnpublishedHostKeysSayPublishingAndSharedKeysAreANonBlockingWarning(t *testing.T) {
	machine := api.UserMachine{ID: "machine_1", Alias: "studio", Online: true, InstallationGeneration: 4, SSHLocalReady: true}
	machine.SSHAuthority.TargetGeneration = 4
	item := mapMachines([]api.UserMachine{machine})[0].Health[0]
	text := item.Title + " " + item.Recovery
	if item.Code != "ssh_host_keys_unpublished" || !strings.HasPrefix(item.Title, "Publishing") || strings.Contains(text, "shares") || strings.Contains(text, "ssh-keygen") {
		t.Fatalf("not yet published: %+v", item)
	}
	machine.SSHAuthority.HostKeyGeneration = 4
	machine.SSHAuthority.HostKeyInUse, machine.SSHAuthority.HostKeyInUseBy = true, "build"
	health := mapMachines([]api.UserMachine{machine})[0].Health
	item = health[len(health)-1]
	text = item.Title + " " + item.Recovery
	if item.Code != "host_keys_shared" || item.Severity != "warning" || strings.HasPrefix(item.Code, "ssh_") ||
		item.Title != "studio shares its SSH host keys with build (cloned image)" || !strings.Contains(text, "pb ssh works") || !strings.Contains(text, "ssh-keygen -A") {
		t.Fatalf("shared: %+v", health)
	}
	for _, other := range health {
		if strings.HasPrefix(other.Code, "ssh_") {
			t.Fatalf("shared host keys block pb ssh: %+v", health)
		}
	}
	machine.SSHAuthority.HostKeyInUseBy = "" // the other machine is not visible to this account
	health = mapMachines([]api.UserMachine{machine})[0].Health
	if item = health[len(health)-1]; item.Title != "studio shares its SSH host keys with another machine (cloned image)" {
		t.Fatalf("shared, other hidden: %+v", item)
	}
}

// Daemons re-listed the account's machines (once per workspace) every 15 s while the server's change
// stream was idle. A healthy, idle stream must mean no machine listing between events.
func TestInventoryMakesNoListingWhileTheChangeStreamIsHealthyAndIdle(t *testing.T) {
	source := &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}}
	var refreshes atomic.Int32
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, subscriptions, _ := eventstest.Start(t, time.Hour, machineevents.TopicInventory)
	inventory, err := NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: time.Second, RequestTimeout: time.Second, Events: subscriptions[0], EventFallback: time.Hour, OnRefresh: func(error) { refreshes.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	time.Sleep(3500 * time.Millisecond)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("run ended with %v", err)
	}
	if got := refreshes.Load(); got != 1 {
		t.Fatalf("%d refreshes in 3.5 s with a healthy idle stream and a 1 s periodic check, want only the first", got)
	}
}

// The safety-net refresh of a healthy stream re-lists machines but reconciles and re-projects only when the list
// changed.
func TestHealthyFallbackRelistsButReconcilesOnlyAChangedList(t *testing.T) {
	online, offline := api.UserMachine{ID: "machine_1", Alias: "studio", Online: true}, api.UserMachine{ID: "machine_1", Alias: "studio"}
	source := &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{online}}, {machines: []api.UserMachine{online}}, {machines: []api.UserMachine{online}}, {machines: []api.UserMachine{offline}}}}
	var reconciles, projections atomic.Int32
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, subscriptions, _ := eventstest.Start(t, time.Hour, machineevents.TopicInventory)
	inventory, err := NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: time.Second, RequestTimeout: time.Second, Events: subscriptions[0], EventFallback: time.Millisecond,
		ReconcileMachines: func(context.Context, []api.UserMachine, Reads) error { reconciles.Add(1); return nil },
		OnMachines:        func(context.Context, []api.UserMachine) { projections.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	time.Sleep(4500 * time.Millisecond) // refreshes at 0, 1, 2 s (same list) and 3, 4 s (peer offline)
	cancel()
	<-done
	source.mu.Lock()
	lists := source.index
	source.mu.Unlock()
	if lists != 4 || reconciles.Load() != 2 || projections.Load() != 2 {
		t.Fatalf("lists=%d reconciles=%d projections=%d, want every refresh to list (4 distinct answers read) and only the first and the changed list to reconcile (2, 2)", lists, reconciles.Load(), projections.Load())
	}
}

// While the change stream is unhealthy the periodic refresh backs off with jitter instead of re-listing
// every interval in lockstep across the fleet.
func TestInventoryOutageRefreshBacksOffWithJitter(t *testing.T) {
	interval := 15 * time.Second
	if got := outageRefreshDelay(interval, 0); got != interval {
		t.Fatalf("healthy delay %v, want %v", got, interval)
	}
	for outages, want := range map[int]time.Duration{1: 15 * time.Second, 2: 30 * time.Second, 3: time.Minute, 5: 4 * time.Minute, 6: outageMaximumRefresh, 32: outageMaximumRefresh} {
		seen := map[time.Duration]bool{}
		for range 50 {
			got := outageRefreshDelay(interval, outages)
			if got < want-want/5 || got > want+want/5 {
				t.Fatalf("outage %d: delay %v outside %v ± 20%%", outages, got, want)
			}
			seen[got] = true
		}
		if len(seen) < 2 {
			t.Fatalf("outage %d: no jitter", outages)
		}
	}
}

// Without a healthy change stream a daemon checks no more often than once a minute, so a fleet whose
// stream flaps under server load does not re-list every 15 s.
func TestInventoryDefaultPeriodicCheckIsAtLeastAMinute(t *testing.T) {
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := NewInventory(InventoryConfig{Source: &scriptedMachineSource{}, Store: store})
	if err != nil {
		t.Fatal(err)
	}
	if inventory.refreshInterval < time.Minute {
		t.Fatalf("default periodic check %v, want at least a minute", inventory.refreshInterval)
	}
	for outages := range 33 {
		if got := outageRefreshDelay(inventory.refreshInterval, outages); got < time.Minute-time.Minute/5 {
			t.Fatalf("outage %d: delay %v below the one-minute floor", outages, got)
		}
	}
}

// pb wait asks its daemon for a refresh every few seconds; requests from local commands are spaced so
// a loop of them cannot turn into a full account listing each time.
func TestRequestedRefreshesFoldWithinTheSpacing(t *testing.T) {
	source := &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}}
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var at []time.Time
	var projections atomic.Int32
	inventory, err := NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: time.Hour, RequestTimeout: time.Second, OnMachines: func(context.Context, []api.UserMachine) { projections.Add(1) }, OnRefresh: func(error) {
		mu.Lock()
		at = append(at, time.Now())
		mu.Unlock()
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	for range 14 { // 700 ms of requests, inside one spacing
		inventory.RequestRefresh()
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(requestedRefreshSpacing)
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(at) != 2 {
		t.Fatalf("%d refreshes for the start plus 14 requests within 700 ms, want 2 (the requests folded into one)", len(at))
	}
	if got := projections.Load(); got != 2 {
		t.Fatalf("explicit local refresh ran %d projections, want startup plus local change", got)
	}
	if gap := at[1].Sub(at[0]); gap < requestedRefreshSpacing-50*time.Millisecond {
		t.Fatalf("requested refresh %v after the previous one, want at least %v", gap, requestedRefreshSpacing)
	}
}

// A refresh that fails (here the local reconcile, as during the service restarts of pb update) is
// retried on the outage backoff, not left until the event fallback because the change stream is healthy:
// otherwise a daemon stays "Local machine access is unavailable" for minutes after an update.
func TestInventoryRetriesAFailedRefreshWhileTheChangeStreamIsHealthy(t *testing.T) {
	source := &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}}
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, subscriptions, _ := eventstest.Start(t, time.Hour, machineevents.TopicInventory)
	var reconciles atomic.Int32
	inventory, err := NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: time.Second, RequestTimeout: time.Second, Events: subscriptions[0], EventFallback: time.Hour,
		ReconcileMachines: func(context.Context, []api.UserMachine, Reads) error {
			if reconciles.Add(1) == 1 {
				return errors.New("machine guard is restarting")
			}
			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	defer func() {
		cancel()
		<-done
	}()
	deadline := time.Now().Add(4 * time.Second)
	for {
		snapshot, err := store.Snapshot(t.Context())
		if err == nil && snapshot.DaemonState == "ready" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon state %q after %d reconciles, 4 s after a failed first refresh with a 1 s interval; want ready on the outage retry", snapshot.DaemonState, reconciles.Load())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A machine revoked a moment ago: its events wait is refused with 401, and the inventory refreshes within a
// second although the event spacing is an hour, so pb status says signed out at once.
func TestInventoryRefreshesAtOnceWhenTheEventWaitIsRefused(t *testing.T) {
	source := &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}}
	refreshed := make(chan struct{}, 8)
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, subscriptions, plane := eventstest.Start(t, time.Hour, machineevents.TopicInventory)
	inventory, err := NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: time.Hour, RequestTimeout: time.Second, Events: subscriptions[0], EventRefreshSpacing: time.Hour, OnRefresh: func(error) { refreshed <- struct{}{} }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = inventory.Run(ctx) }()
	select {
	case <-refreshed:
	case <-time.After(2 * time.Second):
		t.Fatal("no first refresh")
	}
	plane.FailNextWith(1, http.StatusUnauthorized)
	select {
	case <-refreshed:
	case <-time.After(time.Second):
		t.Fatal("a refused event wait did not refresh the inventory within a second")
	}
}

// An access change (a machine shared with this account, a grant, the team's private access setting) refreshes the
// machine list within the request spacing, not the event spacing.
func TestInventoryRefreshesAtOnceForAnAccessChange(t *testing.T) {
	source := &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}}
	refreshed := make(chan struct{}, 8)
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, subscriptions, plane := eventstest.Start(t, time.Hour, machineevents.TopicInventory, machineevents.TopicMachineAccess)
	inventory, err := NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: time.Hour, RequestTimeout: time.Second,
		Events: subscriptions[0], AccessEvents: subscriptions[1], EventRefreshSpacing: time.Hour, OnRefresh: func(error) { refreshed <- struct{}{} }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	defer func() { cancel(); <-done }()
	<-refreshed // the first refresh starts the hour-long event spacing
	plane.Publish(machineevents.TopicMachineAccess)
	select {
	case <-refreshed:
	case <-time.After(requestedRefreshSpacing + 2*time.Second):
		t.Fatal("an access change waited for the event spacing")
	}
	// A setting flip publishes inventory and machine_access together: the inventory event arms the hour-long
	// spacing first, and the access change must still not wait for it.
	// An off->on pair: each flip is inventory then machine_access, and each refreshes within the request spacing.
	for _, flip := range []string{"setting off", "setting on"} {
		plane.Publish(machineevents.TopicInventory)
		time.Sleep(200 * time.Millisecond)
		plane.Publish(machineevents.TopicMachineAccess)
		select {
		case <-refreshed:
		case <-time.After(requestedRefreshSpacing + 2*time.Second):
			t.Fatalf("%s: the access change waited for the refresh an inventory event had armed", flip)
		}
	}
}

// A local access step that clears (the browser gateway port freed) nudges the inventory, so pb doctor stops
// naming it without waiting for the event fallback.
func TestInventoryRefreshesWhenLocalAccessChanges(t *testing.T) {
	source := &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}}
	refreshed := make(chan struct{}, 8)
	nudge := make(chan struct{}, 1)
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: time.Hour, RequestTimeout: time.Second,
		Nudge: nudge, OnRefresh: func(error) { refreshed <- struct{}{} }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	defer func() { cancel(); <-done }()
	<-refreshed
	nudge <- struct{}{}
	select {
	case <-refreshed:
	case <-time.After(requestedRefreshSpacing + 2*time.Second):
		t.Fatal("a local access change did not refresh the inventory")
	}
}

// A change signalled while a refresh finishes (after its reconcile, here as it reports) is not lost.
func TestInventoryKeepsANudgeSentAsARefreshEnds(t *testing.T) {
	source := &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}}
	nudge := make(chan struct{}, 1)
	signal := func() { // as the coordinator does
		select {
		case nudge <- struct{}{}:
		default:
		}
	}
	reconciled := make(chan struct{}, 8)
	first := true
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: time.Hour, RequestTimeout: time.Second,
		Nudge: nudge, ReconcileMachines: func(context.Context, []api.UserMachine, Reads) error {
			reconciled <- struct{}{}
			signal() // the reconcile's own signal, which it observed itself
			return nil
		},
		OnRefresh: func(error) {
			if first {
				first = false
				signal()
			}
		}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	defer func() { cancel(); <-done }()
	for range 2 {
		select {
		case <-reconciled:
		case <-time.After(30 * time.Second):
			t.Fatal("a change signalled as the refresh ended was lost")
		}
	}
	select {
	case <-reconciled:
		t.Fatal("the reconcile's own signal started another refresh")
	case <-time.After(3 * requestedRefreshSpacing):
	}
}

// A daemon that just started and has not finished its first local-access setup (the native listener waits for
// the peer network) reports starting, which a supplied install waits for; past the grace, or after a setup that
// succeeded, a failure is degraded, which fails the install at once.
func TestAFirstLocalAccessFailureAtStartIsStarting(t *testing.T) {
	now := time.Date(2026, 10, 27, 8, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	failures := []error{errors.New("native listener: network timeout"), nil, errors.New("local access broke")}
	calls := 0
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := NewInventory(InventoryConfig{
		Source: &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}},
		Store:  store, RefreshInterval: time.Second, RequestTimeout: time.Second, Clock: clock,
		ReconcileMachines: func(context.Context, []api.UserMachine, Reads) error {
			err := failures[min(calls, len(failures)-1)]
			calls++
			return err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	state := func(why string, want string) {
		t.Helper()
		_ = inventory.Refresh(context.Background())
		snapshot, err := store.Snapshot(context.Background())
		if err != nil || snapshot.DaemonState != want {
			t.Fatalf("%s: daemon state %q, want %q (err %v)", why, snapshot.DaemonState, want, err)
		}
	}
	state("first setup failed right after start", "starting")
	now = now.Add(time.Second)
	state("setup succeeded", "ready")
	state("a later failure", "degraded")

	inventory.reconciledOnce, inventory.setupSince, calls = false, now.Add(-localAccessStartupGrace), 0
	state("first setup still failing after the grace", "degraded")
}

// A daemon that waited for `pb pair` longer than the grace still reads as starting while its first local-access setup
// after pairing finishes: the grace counts from that first setup, not from daemon start.
func TestTheStartupGraceCountsFromPairing(t *testing.T) {
	now := time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC)
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	notPaired := machineResult{err: errors.New("waiting for enrollment")}
	paired := machineResult{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}
	inventory, err := NewInventory(InventoryConfig{
		Source: &scriptedMachineSource{results: []machineResult{notPaired, paired}},
		Store:  store, RefreshInterval: time.Second, RequestTimeout: time.Second, Clock: func() time.Time { return now },
		ReconcileMachines: func(context.Context, []api.UserMachine, Reads) error {
			return errors.New("native listener: network timeout")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = inventory.Refresh(context.Background())
	now = now.Add(10 * localAccessStartupGrace) // the daemon waited a long time to be paired
	_ = inventory.Refresh(context.Background())
	if snapshot, err := store.Snapshot(context.Background()); err != nil || snapshot.DaemonState != "starting" {
		t.Fatalf("first setup right after pairing: state %q (err %v), want starting", snapshot.DaemonState, err)
	}
	now = now.Add(localAccessStartupGrace)
	_ = inventory.Refresh(context.Background())
	if snapshot, _ := store.Snapshot(context.Background()); snapshot.DaemonState != "degraded" {
		t.Fatalf("setup still failing a grace after pairing: state %q, want degraded", snapshot.DaemonState)
	}
}

// Every degraded readiness names its health item: a machine that just came online, with managed SSH not reporting yet
// and file transfer not observed, says those are still starting.
func TestADegradedReadinessAlwaysNamesItsHealthItem(t *testing.T) {
	machine := api.UserMachine{ID: "machine_1", Alias: "fresh", Online: true, InstallationGeneration: 3,
		SSHAuthority: api.SSHAuthority{TargetGeneration: 3, HostKeyGeneration: 3},
		Capabilities: api.MachineCapabilities{FileReceive: api.MachineCapability{Configured: true}}}
	status := mapMachines([]api.UserMachine{machine})[0]
	if status.SSHReadiness != "degraded" || status.TransferReadiness != "degraded" {
		t.Fatalf("fixture: ssh=%s transfer=%s", status.SSHReadiness, status.TransferReadiness)
	}
	if len(status.Health) != 1 || status.Health[0].Code != "machine_services_starting" || status.Health[0].Title != "Still starting on this machine: SSH, file transfer" {
		t.Fatalf("health = %+v", status.Health)
	}
	machine.SSHLocalReady = true
	machine.Capabilities.FileReceive.Observed = true
	if status := mapMachines([]api.UserMachine{machine})[0]; len(status.Health) != 0 || status.SSHReadiness != "ready" {
		t.Fatalf("a ready machine: ssh=%s health=%+v", status.SSHReadiness, status.Health)
	}
}

// A machine list that fails because the API did not answer is the control plane; one that fails in a local step
// (configuration, credentials, alias validation) is named as such, so the update gate does not wait on the server
// for it.
func TestInventoryListingFailureNamesTheControlPlaneOnlyForTheAPI(t *testing.T) {
	for name, test := range map[string]struct {
		err  error
		want string
	}{
		"API deadline":      {apiDown("/v1/machines"), "control_plane_unavailable"},
		"API unavailable":   {fmt.Errorf("list machines: %w", &api.APIError{Status: 503, Code: "temporarily_unavailable"}), "control_plane_unavailable"},
		"HTML page":         {fmt.Errorf("list machines: %w", &api.ResponseDecodeError{Err: errors.New("invalid character '<'")}), "control_plane_unavailable"},
		"local credentials": {errors.New("read the daemon credential: permission denied"), "machine_list_unavailable"},
		"peer request":      {&url.Error{Op: "Get", URL: "https://peer.example.test/v1/x", Err: context.DeadlineExceeded}, "machine_list_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			store, err := localapi.NewSnapshotStore(nil)
			if err != nil {
				t.Fatal(err)
			}
			inventory, err := NewInventory(InventoryConfig{Source: &scriptedMachineSource{results: []machineResult{{err: test.err}}}, Store: store, RefreshInterval: time.Second, RequestTimeout: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			_ = inventory.Refresh(context.Background())
			snapshot, err := store.Snapshot(context.Background())
			if err != nil || snapshot.DaemonState != "degraded" || len(snapshot.Health) != 1 || snapshot.Health[0].Code != test.want {
				t.Fatalf("snapshot=%#v err=%v, want degraded with %s", snapshot, err, test.want)
			}
		})
	}
}

// A Wi-Fi sign-in page blocks the control plane: the same health item (the updater and local-access gates key on
// its code) names the portal, every machine reads "suspected", and both clear when the server answers again.
func TestCaptivePortalIsNamedWhileItBlocksTheControlPlaneAndClears(t *testing.T) {
	up := machineResult{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}
	down := machineResult{err: apiDown("/v1/machines")}
	source := &portalSource{scriptedMachineSource: &scriptedMachineSource{results: []machineResult{up, down, down, up}}}
	inventory, store := newTestInventory(t, source, time.Now)
	view := snapshotSource{Inventory: inventory}
	refresh := func() localapi.Snapshot {
		_ = inventory.Refresh(context.Background())
		snapshot, _ := store.Snapshot(context.Background())
		return view.decorate(snapshot)
	}
	refresh()
	if plain := refresh(); len(plain.Health) != 1 || plain.Health[0].Title != "Control plane is unavailable" || plain.Machines[0].CaptivePortal == "suspected" {
		t.Fatalf("a plain outage named a portal: %+v", plain)
	}
	source.portal = true
	blocked := refresh()
	if len(blocked.Health) != 1 || blocked.Health[0].Code != "control_plane_unavailable" || blocked.Health[0].Title != api.CaptivePortalMessage || blocked.Machines[0].CaptivePortal != "suspected" {
		t.Fatalf("the portal is not named: %+v", blocked)
	}
	if cleared := refresh(); len(cleared.Health) != 0 || cleared.Machines[0].CaptivePortal == "suspected" {
		t.Fatalf("the portal warning stayed after the server answered: %+v", cleared)
	}
}

type portalSource struct {
	*scriptedMachineSource
	portal bool
}

func (s *portalSource) CaptivePortal(context.Context) bool { return s.portal }

// Count the source boundary requests, including the unrelated catalogs and the
// post-publication callback which fetches client-configuration in the daemon.
type countingInventorySource struct {
	*scriptedMachineSource
	lists       atomic.Int32
	completions atomic.Int32
}

func (s *countingInventorySource) ListUserMachines(ctx context.Context) ([]api.UserMachine, error) {
	s.lists.Add(1)
	return s.scriptedMachineSource.ListUserMachines(ctx)
}

func (s *countingInventorySource) ListCompletionItems(context.Context, []api.UserMachine) ([]localapi.CompletionItem, error) {
	s.completions.Add(1)
	return []localapi.CompletionItem{}, nil
}

func TestInventoryCoalescesTopicAndLocalWakes(t *testing.T) {
	source := &countingInventorySource{scriptedMachineSource: &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}}}
	_, subscriptions, plane := eventstest.Start(t, time.Hour, machineevents.TopicInventory, machineevents.TopicMachineAccess)
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	nudge := make(chan struct{}, 1)
	refreshed := make(chan struct{}, 8)
	var reconciles atomic.Int32
	inventory, err := NewInventory(InventoryConfig{
		Source: source, Store: store, RefreshInterval: time.Hour,
		Events: subscriptions[0], AccessEvents: subscriptions[1], Nudge: nudge,
		ReconcileMachines: func(context.Context, []api.UserMachine, Reads) error {
			if reconciles.Add(1) > 1 {
				nudge <- struct{}{}
			} // ApplyMachines' own step transition
			return nil
		},
		OnRefresh: func(error) { refreshed <- struct{}{} },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	defer func() { cancel(); <-done }()
	<-refreshed
	plane.Publish(machineevents.TopicInventory)
	plane.Publish(machineevents.TopicMachineAccess)
	nudge <- struct{}{}
	select {
	case <-refreshed:
	case <-time.After(4 * time.Second):
		t.Fatal("burst did not refresh within debounce")
	}
	time.Sleep(2500 * time.Millisecond) // includes the old 1-second self-triggered repeat
	if got := source.lists.Load() - 1; got != 1 {
		t.Fatalf("burst issued %d machine listings, want 1", got)
	}
	if got := source.completions.Load(); got != 1 {
		t.Fatalf("unchanged burst fetched completion catalogs %d times, want startup only", got)
	}
}

func TestInventoryChangesReadNoLeasesOrTerminals(t *testing.T) {
	first := api.UserMachine{ID: "machine_1", Alias: "studio", InstallationGeneration: 1}
	second := api.UserMachine{ID: "machine_2", Alias: "build", InstallationGeneration: 1}
	renamed := first
	renamed.Alias = "renamed"
	newGeneration := renamed
	newGeneration.InstallationGeneration++
	source := &countingInventorySource{scriptedMachineSource: &scriptedMachineSource{results: []machineResult{
		{machines: []api.UserMachine{first}},
		{machines: []api.UserMachine{first}},
		{machines: []api.UserMachine{first, second}},
		{machines: []api.UserMachine{first}},
		{machines: []api.UserMachine{renamed}},
		{machines: []api.UserMachine{newGeneration}},
		{machines: []api.UserMachine{newGeneration}},
	}}}
	_, subscriptions, plane := eventstest.Start(t, time.Hour, machineevents.TopicInventory)
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	var clockNanos atomic.Int64
	clockNanos.Store(now.UnixNano())
	var configuration, reconciles atomic.Int32
	refreshed := make(chan struct{}, 8)
	inventory, err := NewInventory(InventoryConfig{
		Source: source, Store: store, RefreshInterval: time.Hour, Events: subscriptions[0], EventRefreshSpacing: 30 * time.Millisecond,
		Clock:             func() time.Time { return time.Unix(0, clockNanos.Load()) },
		ReconcileMachines: func(context.Context, []api.UserMachine, Reads) error { reconciles.Add(1); return nil },
		OnMachines:        func(context.Context, []api.UserMachine) { configuration.Add(1) },
		OnRefresh:         func(error) { refreshed <- struct{}{} },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	defer func() { cancel(); <-done }()
	<-refreshed
	for n := range 6 {
		if n == 5 {
			clockNanos.Store(now.Add(16 * time.Second).UnixNano())
		}
		plane.Publish(machineevents.TopicInventory)
		select {
		case <-refreshed:
		case <-time.After(2 * time.Second):
			t.Fatal("inventory event did not refresh")
		}
		if got := source.completions.Load(); got != 1 {
			t.Fatalf("change %d: an inventory change read temporary tunnels and terminals (%d reads, want the start's)", n, got)
		}
		if got, want := configuration.Load(), int32(n+2); got != want || reconciles.Load() != want {
			t.Fatalf("change %d: configurations=%d reconciles=%d, want %d", n, got, reconciles.Load(), want)
		}
	}
	// Completing a name from a list older than 15 s reads it again for the next key press, once.
	for range 3 {
		if _, err := inventory.Completions(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	<-refreshed
	if _, err := inventory.Completions(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if got := source.completions.Load(); got != 2 {
		t.Fatalf("completing names read temporary tunnels and terminals %d times, want 1 after the start's", got-1)
	}
}

func TestInventoryPendingLocalAccessNudgeKeepsRequestedSpacing(t *testing.T) {
	source := &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}}
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	nudge := make(chan struct{}, 1)
	refreshed := make(chan time.Time, 8)
	var reconciles atomic.Int32
	inventory, err := NewInventory(InventoryConfig{
		Source: source, Store: store, RefreshInterval: time.Hour, Nudge: nudge,
		ReconcileMachines: func(context.Context, []api.UserMachine, Reads) error {
			if reconciles.Add(1) == 1 {
				return LocalAccessPendingError{Step: "browser_gateway_port"}
			}
			return nil
		},
		OnRefresh: func(error) { refreshed <- time.Now() },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	defer func() { cancel(); <-done }()
	first := <-refreshed
	nudge <- struct{}{}
	select {
	case at := <-refreshed:
		if gap := at.Sub(first); gap < requestedRefreshSpacing-50*time.Millisecond || gap > requestedRefreshSpacing+500*time.Millisecond {
			t.Fatalf("pending access advanced after %v, want requested spacing %v", gap, requestedRefreshSpacing)
		}
		snapshot, err := store.Snapshot(t.Context())
		if err != nil || len(snapshot.Health) != 0 {
			t.Fatalf("cleared access step not published: snapshot=%+v err=%v", snapshot, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pending local access nudge did not advance promptly")
	}
}

// After a long outage the periodic check sits at its 5-minute backoff; the worker reporting the change stream healthy
// again must refresh the inventory at once, or pb status says "Control plane is unavailable" for minutes after
// Paperboat is back.
func TestInventoryRefreshesWhenTheWorkerReportsTheControlPlaneBack(t *testing.T) {
	source := &scriptedMachineSource{results: []machineResult{{err: apiDown("/v1/machines")}, {machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}}
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	hub := machineevents.NewPushed()
	inventory, err := NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: time.Hour, RequestTimeout: time.Second, Events: hub.Subscribe(machineevents.TopicInventory)})
	if err != nil {
		t.Fatal(err)
	}
	hub.Push(nil, false)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	defer func() {
		cancel()
		<-done
	}()
	deadline := time.Now().Add(2 * time.Second)
	for snapshot, _ := store.Snapshot(t.Context()); snapshot.DaemonState != "degraded"; snapshot, _ = store.Snapshot(t.Context()) {
		if time.Now().After(deadline) {
			t.Fatalf("daemon state %q during the outage, want degraded", snapshot.DaemonState)
		}
		time.Sleep(20 * time.Millisecond)
	}
	hub.Push(nil, true)
	deadline = time.Now().Add(defaultEventRefreshSpacing + 2*time.Second)
	for {
		snapshot, err := store.Snapshot(t.Context())
		if err == nil && snapshot.DaemonState == "ready" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon state %q %v after the change stream recovered, want ready (periodic check is an hour away)", snapshot.DaemonState, defaultEventRefreshSpacing+2*time.Second)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// outageSource fails every listing while failures is positive.
type outageSource struct {
	scriptedMachineSource
	failures atomic.Int32
	calls    atomic.Int32
}

func (s *outageSource) ListUserMachines(context.Context) ([]api.UserMachine, error) {
	s.calls.Add(1)
	if s.failures.Add(-1) >= 0 {
		return nil, apiDown("/v1/machines")
	}
	return []api.UserMachine{{ID: "machine_1", Alias: "studio"}}, nil
}

// The listing right after the stream recovers can still fail (the server is busy coming back). The outage backoff
// restarts with the stream, so it is retried on the interval, not at the doubled outage delay.
func TestInventoryRestartsTheOutageBackoffWhenTheStreamRecovers(t *testing.T) {
	source := &outageSource{}
	source.failures.Store(1 << 20)
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	hub := machineevents.NewPushed()
	interval := time.Second
	inventory, err := NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: interval, RequestTimeout: time.Second, EventRefreshSpacing: 100 * time.Millisecond, Events: hub.Subscribe(machineevents.TopicInventory)})
	if err != nil {
		t.Fatal(err)
	}
	hub.Push(nil, false)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	defer func() {
		cancel()
		<-done
	}()
	// Listings at about 0, 1, 2 and 4 s; the next outage check is 6.4-9.6 s later.
	deadline := time.Now().Add(10 * time.Second)
	for source.calls.Load() < 4 {
		if time.Now().After(deadline) {
			t.Fatalf("%d listings during the outage", source.calls.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
	source.failures.Store(1) // the refresh the recovery wakes still fails
	hub.Push(nil, true)
	deadline = time.Now().Add(2500 * time.Millisecond)
	for {
		snapshot, err := store.Snapshot(t.Context())
		if err == nil && snapshot.DaemonState == "ready" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon state %q 2.5 s after the stream recovered (%d listings), want ready on the restarted backoff", snapshot.DaemonState, source.calls.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// After an outage the list is read again only within half a minute, but the server answers: nothing is degraded meanwhile.
func TestInventoryIsReadyOnceTheStreamIsBackBeforeTheListIsRead(t *testing.T) {
	source := &outageSource{}
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	hub := machineevents.NewPushed()
	inventory, err := NewInventory(InventoryConfig{Source: source, Store: store, RefreshInterval: time.Hour, RequestTimeout: time.Second, Events: hub.Subscribe(machineevents.TopicInventory)})
	if err != nil {
		t.Fatal(err)
	}
	hub.Push(nil, true)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	defer func() {
		cancel()
		<-done
	}()
	wait := func(state string) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			snapshot, err := store.Snapshot(t.Context())
			if err == nil && snapshot.DaemonState == state {
				if len(snapshot.Machines) != 1 || state == "ready" && len(snapshot.Health) != 0 {
					t.Fatalf("%s: %+v", state, snapshot)
				}
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("daemon state %q, want %q", snapshot.DaemonState, state)
			}
		}
	}
	wait("ready")
	time.Sleep(time.Second) // the wake of the first push is answered
	source.failures.Store(1 << 20)
	hub.Push(nil, false)
	_ = inventory.Refresh(ctx)
	wait("degraded")
	listings := source.calls.Load()
	hub.Push(nil, true)
	wait("ready")
	if got := source.calls.Load(); got != listings {
		t.Fatalf("the list was read %d times at once", got-listings)
	}
}

// Home and pb ls draw a machine from the service's entry: what they show and offer must be in it.
func TestMapMachinesKeepsWhatTheMachineListsShow(t *testing.T) {
	machine := api.UserMachine{ID: "m", Alias: "box", State: "online", Online: true, CanManage: true, Permissions: []string{}, InstallationGeneration: 1}
	machine.Availability.DesiredMode = "allow_sleep"
	machine.Capabilities.TerminalHost = api.MachineCapability{Configured: true, Observed: true}
	machine.Capabilities.EnvironmentInjection.Configured = true
	got := mapMachines([]api.UserMachine{machine})[0]
	if got.State != "online" || !got.CanManage || got.Permissions == nil || got.AvailabilityMode != "allow_sleep" || got.TerminalReadiness != "ready" || !got.EnvironmentInjection {
		t.Fatalf("entry = %+v", got)
	}
}
