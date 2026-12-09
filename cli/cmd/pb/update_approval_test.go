//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updateflow"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workerupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/liveconnections"
	"github.com/spf13/cobra"
)

const updateApprovalCandidateVersion = "2026.09.30.9"

var updateApprovalCandidateID = strings.Repeat("a", 64)

type updateApprovalControlFixture struct {
	listener *net.UnixListener
	socket   string
	done     chan struct{}
	mu       sync.Mutex
	requests []updated.ControlRequest
	pending  bool // answer as an install whose enrollment is not committed; guarded by mu
	// activating answers status as an activation in progress (zero health deadline: before monitoring); guarded by mu
	activating bool
	// activationFailure is the status's ActivationFailure while activating (the candidate failed; rollback runs); guarded by mu
	activationFailure string
	// journalFailure is the status journal's Failure while activating (Unix, and a removed machine's pending status); guarded by mu
	journalFailure updateflow.Failure
	// drop closes every request unanswered, as an updater restarting after an activation does; guarded by mu
	drop bool
}

func (f *updateApprovalControlFixture) setActivating() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.activating = true
}

func (f *updateApprovalControlFixture) setPending() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pending = true
}

func (f *updateApprovalControlFixture) isPending() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pending
}

func startUpdateApprovalControlFixture(t *testing.T) *updateApprovalControlFixture {
	t.Helper()
	path := filepath.Join(shorttemp.Dir(t), "updater.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	fixture := &updateApprovalControlFixture{listener: listener, done: make(chan struct{})}
	go fixture.serve()
	fixture.socket = updaterFixtureRootSocket(t, listener.Addr().String())
	t.Cleanup(func() {
		_ = fixture.listener.Close()
		select {
		case <-fixture.done:
		case <-time.After(time.Second):
			t.Error("local updater fixture did not stop")
		}
	})
	return fixture
}

func (f *updateApprovalControlFixture) serve() {
	defer close(f.done)
	for {
		connection, err := f.listener.AcceptUnix()
		if err != nil {
			return
		}
		f.handle(connection)
	}
}

func (f *updateApprovalControlFixture) handle(connection *net.UnixConn) {
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(5 * time.Second))
	var request updated.ControlRequest
	decoder := json.NewDecoder(connection)
	decodeErr := decoder.Decode(&request)
	if decodeErr == nil {
		var extra any
		if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
			decodeErr = errors.New("updater request contained trailing data")
		}
	}
	// Status takes no control lock: only the requests that do are recorded.
	if decodeErr == nil && request.Operation != "status" {
		f.mu.Lock()
		f.requests = append(f.requests, request)
		f.mu.Unlock()
	}
	f.mu.Lock()
	activating, drop, activationFailure, journalFailure := f.activating, f.drop, f.activationFailure, f.journalFailure
	f.mu.Unlock()
	if drop {
		return
	}

	response := updated.ControlResponse{Schema: updated.ControlProtocolV1, Status: "ok", Version: updateApprovalCandidateVersion}
	if decodeErr != nil {
		response = updated.ControlResponse{Schema: updated.ControlProtocolV1, Status: "error", ErrorCode: "invalid_request", ErrorMessage: "invalid local test request"}
	} else if request.Operation == "status" && activating {
		// As the updater reports an approved activation on a removed machine: enrollment pending, handoff present.
		response.Pending, response.Activating, response.ActivationFailure = true, true, activationFailure
		response.Transaction = workerupdate.TransactionState{CandidateVersion: updateApprovalCandidateVersion, Failure: journalFailure}
	} else if activating {
		// A lock-taking request during the activation would wait; the command must not send one.
		response = updated.ControlResponse{Schema: updated.ControlProtocolV1, Status: "error", ErrorCode: "check_failed"}
	} else if request.Operation == "check" {
		response.Pending = f.isPending()
	} else if request.Operation == "status" && f.isPending() {
		// A pending updater reports the activation it is finishing, as control_unix.go does.
		response.Pending = true
		response.Transaction = workerupdate.TransactionState{CandidateVersion: updateApprovalCandidateVersion, HealthDeadline: time.Now().Add(5 * time.Minute)}
	} else if f.isPending() {
		response = updated.ControlResponse{Schema: updated.ControlProtocolV1, Status: "error", ErrorCode: "installation_pending"}
	} else if request.Operation == "download" {
		response.Candidate = &workerupdate.PreparedCandidate{
			ID: updateApprovalCandidateID, Version: updateApprovalCandidateVersion,
			Platform: "linux", Architecture: "amd64", SHA256: strings.Repeat("b", 64), Length: 1234,
		}
	} else if request.Operation == "install" {
		response.Updated = true
		response.Pending = true
	}
	_ = json.NewEncoder(connection).Encode(response)
	_ = connection.CloseWrite()
}

func (f *updateApprovalControlFixture) recordedRequests() []updated.ControlRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]updated.ControlRequest(nil), f.requests...)
}

func runUpdateApprovalCommand(t *testing.T, fixture *updateApprovalControlFixture, args []string, input string, terminal bool) (string, string, error) {
	t.Helper()
	ctx := withUpdateDependencies(t.Context(), func(deps *updateDependencies) {
		deps.socket = func() (string, error) { return fixture.socket, nil }
		deps.inputIsTerminal = func(*cobra.Command) bool { return terminal }
	})

	root := newRootCommand()
	root.SetArgs(args)
	root.SetIn(strings.NewReader(input))
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	err := root.ExecuteContext(ctx)
	return stdout.String(), stderr.String(), err
}

func requireUpdateRequests(t *testing.T, fixture *updateApprovalControlFixture, want ...updated.ControlRequest) {
	t.Helper()
	got := fixture.recordedRequests()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("updater requests = %#v, want %#v", got, want)
	}
}

func expectedUpdateRequest(operation, approvalID string) updated.ControlRequest {
	return updated.ControlRequest{Schema: updated.ControlProtocolV1, Operation: operation, ApprovalID: approvalID}
}

func TestUpdateCheckWorksOnAnUnpairedInstall(t *testing.T) {
	oldVersion := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = oldVersion })
	buildinfo.Version = "2026.09.01.1"
	fixture := startUpdateApprovalControlFixture(t)
	fixture.setPending()
	ctx := withUpdateDependencies(t.Context(), func(deps *updateDependencies) {
		deps.socket = func() (string, error) { return fixture.socket, nil }
	})
	var stdout, stderr bytes.Buffer
	if code := run(ctx, []string{"update", "check", "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("unpaired check failed: %d %q %q", code, stdout.String(), stderr.String())
	}
	var envelope struct {
		Data updateCheckResult `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil || envelope.Data.LatestVersion != updateApprovalCandidateVersion || !envelope.Data.UpdateAvailable || !envelope.Data.Verified {
		t.Fatalf("unpaired check result %+v (%v)", envelope, err)
	}
	requireUpdateRequests(t, fixture, expectedUpdateRequest("check", ""))
}

type pendingInstallRecord struct {
	calls              int
	executable, bundle string
	force              bool
	exportedTo         string
	exportedVersion    string // what the export reports; the candidate version unless a test changes it
}

// pendingUpdateContext runs `pb update` against an updater whose enrollment is pending, with the bundle export and the
// privileged supplied install replaced by recorders. The installed source reports the candidate's version.
func pendingUpdateContext(t *testing.T, fixture *updateApprovalControlFixture, installed *pendingInstallRecord, terminal bool) context.Context {
	t.Helper()
	installed.exportedVersion = updateApprovalCandidateVersion
	return withUpdateDependencies(t.Context(), func(deps *updateDependencies) {
		deps.socket = func() (string, error) { return fixture.socket, nil }
		deps.inputIsTerminal = func(*cobra.Command) bool { return terminal }
		deps.exportBundle = func(_ context.Context, _, output string) (string, error) {
			installed.exportedTo = output
			return installed.exportedVersion, os.WriteFile(output, []byte("bundle"), 0o600)
		}
		deps.openConnections = func(context.Context) (liveconnections.Counts, error) { return liveconnections.Counts{}, nil }
		deps.install = func(_ context.Context, executable string, _ installsource.Source, bundle string, force bool, _ string) (string, error) {
			installed.calls++
			installed.executable, installed.bundle, installed.force = executable, bundle, force
			return os.Executable()
		}
		deps.inspect = func(context.Context, string) (installsource.Source, error) {
			return installsource.Source{Version: updateApprovalCandidateVersion, Distribution: installsource.Official, AutomaticUpdates: true}, nil
		}
	})
}

func runPendingUpdate(t *testing.T, installed *pendingInstallRecord, terminal bool, input string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	oldVersion := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = oldVersion })
	buildinfo.Version = "2026.09.01.1"
	fixture := startUpdateApprovalControlFixture(t)
	fixture.setPending()
	root := newRootCommand()
	root.SetArgs(append([]string{"update"}, args...))
	root.SetIn(strings.NewReader(input))
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	err = root.ExecuteContext(pendingUpdateContext(t, fixture, installed, terminal))
	return out.String(), errOut.String(), err
}

func TestUpdateOnAnUnpairedInstallInstallsNothingWhenTheBundleIsNotTheCheckedRelease(t *testing.T) {
	var installed pendingInstallRecord
	oldVersion := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = oldVersion })
	buildinfo.Version = "2026.09.01.1"
	fixture := startUpdateApprovalControlFixture(t)
	fixture.setPending()
	ctx := pendingUpdateContext(t, fixture, &installed, false)
	installed.exportedVersion = "2026.09.15.3"
	root := newRootCommand()
	root.SetArgs([]string{"update", "--force"})
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	if err := root.ExecuteContext(ctx); err == nil || installed.calls != 0 {
		t.Fatalf("a bundle other than the checked release was installed: err=%v installs=%d", err, installed.calls)
	}
}

// The bundle is the signed release: an export that fails (bad signature, unreachable repository) installs nothing.
func TestUpdateOnAnUnpairedInstallInstallsNothingWhenTheSignedBundleCannotBeExported(t *testing.T) {
	var installed pendingInstallRecord
	oldVersion := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = oldVersion })
	buildinfo.Version = "2026.09.01.1"
	fixture := startUpdateApprovalControlFixture(t)
	fixture.setPending()
	ctx := withUpdateDependencies(pendingUpdateContext(t, fixture, &installed, false), func(deps *updateDependencies) {
		deps.exportBundle = func(context.Context, string, string) (string, error) {
			return "", errors.New("signature verification failed")
		}
	})
	root := newRootCommand()
	root.SetArgs([]string{"update", "--force"})
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	if err := root.ExecuteContext(ctx); err == nil || installed.calls != 0 {
		t.Fatalf("an unverifiable bundle was installed: err=%v installs=%d", err, installed.calls)
	}
}

func TestUpdateRerunDuringAFailedActivationIsNotOK(t *testing.T) {
	for name, fail := range map[string]func(*updateApprovalControlFixture){
		"windows activation failure": func(f *updateApprovalControlFixture) { f.activationFailure = "activation_failed" },
		"unix journal failure":       func(f *updateApprovalControlFixture) { f.journalFailure = updateflow.FailureHealth },
	} {
		t.Run(name, func(t *testing.T) {
			fixture := startUpdateApprovalControlFixture(t)
			fixture.setActivating()
			fixture.mu.Lock()
			fail(fixture)
			fixture.mu.Unlock()
			ctx := withUpdateDependencies(t.Context(), func(deps *updateDependencies) {
				deps.socket = func() (string, error) { return fixture.socket, nil }
				deps.releaseVersion = func(context.Context) (string, error) { return updateApprovalCandidateVersion, nil }
			})
			var stdout, stderr bytes.Buffer
			if code := run(ctx, []string{"update", "--force", "--json"}, &stdout, &stderr); code == 0 || strings.Contains(stdout.String(), `"ok":true`) {
				t.Fatalf("rerun during a failed activation reported success: %q %q", stdout.String(), stderr.String())
			}
		})
	}
}

func TestUpdateStatusAfterCommitDropsChecksFromBeforeTheInstall(t *testing.T) {
	committed := time.Now()
	response := updated.ControlResponse{
		Observation: autoupdate.Observation{Version: "2026.11.26.10", Failure: "check_failed", CheckedAt: committed.Add(-time.Minute)},
		Transaction: workerupdate.TransactionState{ActiveVersion: "2026.11.26.11", UpdatedAt: committed},
	}
	result := updateStatusCommandResult("2026.11.26.11", response, nil)
	if result.LatestVersion != "2026.11.26.11" || result.LastFailure != "" || result.UpdateAvailable {
		t.Fatalf("status after commit kept stale checks: %+v", result)
	}
	response.Observation.CheckedAt = committed.Add(time.Minute)
	if result = updateStatusCommandResult("2026.11.26.11", response, nil); result.LastFailure != "check_failed" {
		t.Fatalf("a failed check after the install was hidden: %+v", result)
	}
	// No transaction time (empty or unreadable journal): the older observation is still stale.
	response.Transaction.UpdatedAt = time.Time{}
	if result = updateStatusCommandResult("2026.11.26.11", response, nil); result.LastFailure != "" || result.LatestVersion != "2026.11.26.11" {
		t.Fatalf("status without a transaction time kept the stale failure: %+v", result)
	}
}

// A handoff left behind past the signed window has no "minutes left": the busy text says how to recover instead.
func TestUpdateBusyTextForAStuckActivationSaysHowToRecover(t *testing.T) {
	response := updated.ControlResponse{Activating: true, Transaction: workerupdate.TransactionState{CandidateVersion: "2026.11.26.11", UpdatedAt: time.Now().Add(-11 * time.Minute)}}
	if text := activationRefusal(response, nil).Error(); !strings.Contains(text, "has not finished its health check after 10 minutes") || !strings.Contains(text, "pb doctor") {
		t.Fatalf("stuck activation text = %q", text)
	}
	if text := activationRefusal(response, nil).Error(); strings.Contains(text, "installed version is unchanged") {
		t.Fatalf("an activation in progress was called unchanged: %q", text)
	}
	response.Transaction.UpdatedAt = time.Now()
	if text := activationRefusal(response, nil).Error(); text != "An update to 2026.11.26.11 is in progress: verifying the new version (up to 10 minutes). Run `pb update status` to follow it, and `pb update` again once it has finished." {
		t.Fatalf("fresh activation text = %q", text)
	}
}

// The health watch ends at the recorded deadline plus its margin (or, before cutover, the signed window from the start
// plus the margin): a check just past the bare deadline is not stuck (linuxpool .20 to .21, 2026-11-26).
func TestActivationOverdueWaitsForTheWholeHealthWatch(t *testing.T) {
	now := time.Now()
	for _, test := range []struct {
		name  string
		state workerupdate.TransactionState
		want  bool
	}{
		{"deadline just passed", workerupdate.TransactionState{UpdatedAt: now.Add(-15 * time.Minute), HealthDeadline: now.Add(-10 * time.Second)}, false},
		{"deadline and margin passed", workerupdate.TransactionState{UpdatedAt: now.Add(-15 * time.Minute), HealthDeadline: now.Add(-31 * time.Second)}, true},
		{"no deadline, window just passed", workerupdate.TransactionState{UpdatedAt: now.Add(-10*time.Minute - 10*time.Second)}, false},
		{"no deadline, window and margin passed", workerupdate.TransactionState{UpdatedAt: now.Add(-11 * time.Minute)}, true},
		{"no times", workerupdate.TransactionState{}, false},
	} {
		if got := activationOverdue(test.state, now); got != test.want {
			t.Errorf("%s: overdue = %v, want %v", test.name, got, test.want)
		}
	}
}
