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
	"slices"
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

func TestUpdateApprovalFlowStagesAndInstallsOnlyTheReviewedCandidate(t *testing.T) {
	t.Run("download subcommand stages without installing", func(t *testing.T) {
		fixture := startUpdateApprovalControlFixture(t)
		stdout, _, err := runUpdateApprovalCommand(t, fixture, []string{"update", "download"}, "", true)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(stdout, updateApprovalCandidateID) || !strings.Contains(stdout, "Review this update") {
			t.Fatalf("download output did not identify the reviewable candidate: %q", stdout)
		}
		requireUpdateRequests(t, fixture, expectedUpdateRequest("download", ""))
	})

	t.Run("non-terminal update stages without installing", func(t *testing.T) {
		fixture := startUpdateApprovalControlFixture(t)
		stdout, _, err := runUpdateApprovalCommand(t, fixture, []string{"update"}, "y\n", false)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(stdout, updateApprovalCandidateID) || strings.Contains(stdout, "Install Paperboat") {
			t.Fatalf("non-terminal update did not leave the candidate staged: %q", stdout)
		}
		requireUpdateRequests(t, fixture, expectedUpdateRequest("download", ""))
	})

	t.Run("JSON update stages without prompting or installing", func(t *testing.T) {
		fixture := startUpdateApprovalControlFixture(t)
		stdout, _, err := runUpdateApprovalCommand(t, fixture, []string{"update", "--json"}, "y\n", true)
		if err != nil {
			t.Fatal(err)
		}
		var envelope struct {
			Data updated.ControlResponse `json:"data"`
		}
		if err := json.Unmarshal([]byte(stdout), &envelope); err != nil {
			t.Fatalf("JSON update output = %q: %v", stdout, err)
		}
		if envelope.Data.Candidate == nil || envelope.Data.Candidate.ID != updateApprovalCandidateID {
			t.Fatalf("JSON output did not return the exact staged candidate: %+v", envelope.Data)
		}
		requireUpdateRequests(t, fixture, expectedUpdateRequest("download", ""))
	})

	t.Run("empty interactive answer declines installation", func(t *testing.T) {
		fixture := startUpdateApprovalControlFixture(t)
		stdout, _, err := runUpdateApprovalCommand(t, fixture, []string{"update"}, "\n", true)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(stdout, "installation was not requested") {
			t.Fatalf("default decline was not reported: %q", stdout)
		}
		requireUpdateRequests(t, fixture, expectedUpdateRequest("download", ""))
	})

	t.Run("interactive confirmation installs the exact candidate", func(t *testing.T) {
		fixture := startUpdateApprovalControlFixture(t)
		stdout, _, err := runUpdateApprovalCommand(t, fixture, []string{"update"}, "y\n", true)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(stdout, "is installed, verifying the new version") {
			t.Fatalf("installation response was not rendered: %q", stdout)
		}
		requireUpdateRequests(t, fixture,
			expectedUpdateRequest("download", ""),
			expectedUpdateRequest("install", updateApprovalCandidateID),
		)
	})

	t.Run("explicit approval installs without downloading again", func(t *testing.T) {
		fixture := startUpdateApprovalControlFixture(t)
		stdout, _, err := runUpdateApprovalCommand(t, fixture, []string{"update", "--approve", updateApprovalCandidateID}, "", false)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(stdout, "is installed, verifying the new version") {
			t.Fatalf("approved installation response was not rendered: %q", stdout)
		}
		requireUpdateRequests(t, fixture, expectedUpdateRequest("install", updateApprovalCandidateID))
	})

	for _, jsonOutput := range []bool{false, true} {
		t.Run(fmt.Sprintf("force installs exact candidate without prompt json=%t", jsonOutput), func(t *testing.T) {
			fixture := startUpdateApprovalControlFixture(t)
			args := []string{"update", "--force"}
			if jsonOutput {
				args = append(args, "--json")
			}
			stdout, _, err := runUpdateApprovalCommand(t, fixture, args, "", false)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(stdout, "[y/N]") {
				t.Fatal("force unexpectedly prompted")
			}
			install := expectedUpdateRequest("install", updateApprovalCandidateID)
			install.Force = true
			requireUpdateRequests(t, fixture, expectedUpdateRequest("download", ""), install)
		})
	}

	t.Run("malformed approval is rejected before updater access", func(t *testing.T) {
		fixture := startUpdateApprovalControlFixture(t)
		_, _, err := runUpdateApprovalCommand(t, fixture, []string{"update", "--approve", "not-a-candidate"}, "", false)
		// The refusal says what the ID must look like and what to run (it was the control client's generic invalid-request text).
		if err == nil || !strings.Contains(err.Error(), "64-character") || !strings.Contains(err.Error(), "pb update --approve") {
			t.Fatalf("malformed approval error = %v", err)
		}
		requireUpdateRequests(t, fixture)
	})
}

// Updating is fetching the signed public release, not an account feature: a check works before the machine is paired
// (prior art: `tailscale update` needs no login, ~/ref/tailscale/cmd/tailscale/cli/update.go).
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
		deps.install = func(_ context.Context, executable string, _ installsource.Source, bundle string, force bool, _, _ string) (string, error) {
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

// Updating is fetching the signed public release. While the enrollment is pending the updater's prepared update would
// replace the slot the enrollment commit verifies, so the signed bundle goes through the supplied-install transaction,
// which keeps the enrollment pending and re-points it at the new slot. It follows the approval rules of a downloaded
// candidate: a terminal asks first.
func TestUpdateOnAnUnpairedInstallInstallsTheSignedBundleAfterApproval(t *testing.T) {
	var installed pendingInstallRecord
	stdout, stderr, err := runPendingUpdate(t, &installed, true, "y\n")
	if err != nil {
		t.Fatalf("unpaired update failed: %v %q %q", err, stdout, stderr)
	}
	if installed.calls != 1 || installed.executable != "" || !strings.HasSuffix(installed.bundle, ".pb-update") || installed.force || installed.bundle != installed.exportedTo {
		t.Fatalf("supplied install = %+v", installed)
	}
	if want := "Updated Paperboat from 2026.09.01.1 to " + updateApprovalCandidateVersion + "."; !strings.Contains(stdout, want) || !strings.Contains(stdout, "Install Paperboat "+updateApprovalCandidateVersion+" now? [y/N]") {
		t.Fatalf("output %q lacks the approval prompt or %q", stdout, want)
	}
}

func TestUpdateOnAnUnpairedInstallDoesNotInstallWhenTheAnswerIsNo(t *testing.T) {
	var installed pendingInstallRecord
	stdout, _, err := runPendingUpdate(t, &installed, true, "n\n")
	if err != nil || installed.calls != 0 || installed.exportedTo != "" || !strings.Contains(stdout, "not installed") {
		t.Fatalf("declined unpaired update: err=%v installs=%d exported=%q %q", err, installed.calls, installed.exportedTo, stdout)
	}
}

// Without --force a JSON or unattended run only reports the release, as it does for a downloaded candidate.
func TestUpdateOnAnUnpairedInstallOnlyReportsWithoutForceWhenJSONOrUnattended(t *testing.T) {
	for name, tc := range map[string]struct {
		terminal bool
		args     []string
	}{
		"json on a terminal": {true, []string{"--json"}},
		"human, no terminal": {false, nil},
		"json, no terminal":  {false, []string{"--json"}},
	} {
		t.Run(name, func(t *testing.T) {
			var installed pendingInstallRecord
			stdout, stderr, err := runPendingUpdate(t, &installed, tc.terminal, "y\n", tc.args...)
			if err != nil || installed.calls != 0 || installed.exportedTo != "" || !strings.Contains(stdout, updateApprovalCandidateVersion) {
				t.Fatalf("unattended unpaired update: err=%v installs=%d exported=%q %q %q", err, installed.calls, installed.exportedTo, stdout, stderr)
			}
		})
	}
}

func TestUpdateForceOnAnUnpairedInstallInstallsWithoutAskingAndPassesForce(t *testing.T) {
	var installed pendingInstallRecord
	stdout, stderr, err := runPendingUpdate(t, &installed, false, "", "--json", "--force")
	if err != nil || installed.calls != 1 || !installed.force {
		t.Fatalf("forced unpaired update: err=%v %+v %q %q", err, installed, stdout, stderr)
	}
}

func TestUpdateOnAnUnpairedInstallThatIsCurrentInstallsNothing(t *testing.T) {
	var installed pendingInstallRecord
	oldVersion := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = oldVersion })
	fixture := startUpdateApprovalControlFixture(t)
	fixture.setPending()
	buildinfo.Version = updateApprovalCandidateVersion
	root := newRootCommand()
	root.SetArgs([]string{"update", "--force"})
	var out bytes.Buffer
	root.SetOut(&out)
	if err := root.ExecuteContext(pendingUpdateContext(t, fixture, &installed, true)); err != nil || installed.calls != 0 || installed.exportedTo != "" || !strings.Contains(out.String(), "up to date") {
		t.Fatalf("current unpaired update: err=%v installs=%d %q", err, installed.calls, out.String())
	}
}

// The install is bound to the release that was checked: a bundle of another version (the release moved on between the
// check and the export) installs nothing.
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

// An install that was never paired (or was signed out) has no updater: checking reads the signed public release itself
// and updating installs the signed bundle through the supplied-install transaction (account canary 2026-11-26).
func TestUpdateCheckAndUpdateWorkWithoutAnUpdater(t *testing.T) {
	oldVersion := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = oldVersion })
	buildinfo.Version = "2026.09.01.1"
	missing := filepath.Join(t.TempDir(), "updater.sock")
	var installed pendingInstallRecord
	ctx := withUpdateDependencies(pendingUpdateContext(t, &updateApprovalControlFixture{socket: missing}, &installed, false), func(deps *updateDependencies) {
		deps.releaseVersion = func(context.Context) (string, error) { return updateApprovalCandidateVersion, nil }
	})
	var stdout, stderr bytes.Buffer
	if code := run(ctx, []string{"update", "check", "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("check without an updater failed: %d %q %q", code, stdout.String(), stderr.String())
	}
	var envelope struct {
		Data updateCheckResult `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil || envelope.Data.LatestVersion != updateApprovalCandidateVersion || !envelope.Data.UpdateAvailable {
		t.Fatalf("check result %+v (%v)", envelope, err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(ctx, []string{"update", "--force"}, &stdout, &stderr); code != 0 {
		t.Fatalf("update without an updater failed: %d %q %q", code, stdout.String(), stderr.String())
	}
	if installed.calls != 1 || !installed.force || installed.bundle != installed.exportedTo {
		t.Fatalf("supplied install = %+v", installed)
	}
}

// An explicit update while an activation holds the installation returns at once and names the finishing update instead
// of waiting out its stability window (smoke 11-26, removed machine .8 to .9).
func TestUpdateWhileAnActivationFinishesSaysSoAtOnce(t *testing.T) {
	oldVersion := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = oldVersion })
	buildinfo.Version = "2026.09.01.1"
	fixture := startUpdateApprovalControlFixture(t)
	fixture.setPending()
	var installed pendingInstallRecord
	ctx := withUpdateDependencies(pendingUpdateContext(t, fixture, &installed, false), func(deps *updateDependencies) {
		deps.install = func(context.Context, string, installsource.Source, string, bool, string, string) (string, error) {
			return "", hostdproto.ErrMaintenanceBusy
		}
		deps.releaseVersion = func(context.Context) (string, error) { return "2026.09.03.1", nil }
	})
	var stdout, stderr bytes.Buffer
	if code := run(ctx, []string{"update", "--force"}, &stdout, &stderr); code == 0 {
		t.Fatalf("update during an activation succeeded: %q", stdout.String())
	}
	if want := "An update to " + updateApprovalCandidateVersion + " is in progress: verifying the new version until "; !strings.Contains(stderr.String(), want) || !strings.Contains(stderr.String(), "(about 5 minutes left). Run `pb update status` to follow it, and `pb update` again once it has finished.") {
		t.Fatalf("stderr %q lacks %q", stderr.String(), want)
	}
}

// Update matrix S8 P3: `pb update --force` killed after the activation started; the rerun (same signed release) reports
// that activation, installed and verifying until its deadline, instead of update_busy for the whole stability window.
func TestUpdateRerunDuringItsOwnActivationReportsIt(t *testing.T) {
	fixture := startUpdateApprovalControlFixture(t)
	fixture.setActivating()
	ctx := withUpdateDependencies(t.Context(), func(deps *updateDependencies) {
		deps.socket = func() (string, error) { return fixture.socket, nil }
		deps.releaseVersion = func(context.Context) (string, error) { return updateApprovalCandidateVersion, nil }
	})
	var stdout, stderr bytes.Buffer
	if code := run(ctx, []string{"update", "--force", "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("rerun of the activating update failed: %q %q", stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), `"ok":true`) || !strings.Contains(stdout.String(), `"version":"`+updateApprovalCandidateVersion+`"`) {
		t.Fatalf("rerun result = %q", stdout.String())
	}
	var approve bytes.Buffer
	if code := run(ctx, []string{"update", "--approve", updateApprovalCandidateID, "--json"}, &approve, &approve); code == 0 {
		t.Fatalf("an explicit approval during an activation was not refused: %q", approve.String())
	}
}

// A rerun while the same release's activation is failing (TO failed its health check; the helper rolls back) is no
// success: it gets the busy refusal, never "ok" with activation_pending.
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

// Smoke rehearsal (removed machine, .10→.11): during the approved activation `pb update` printed "available", --force
// --json returned ok with an empty result, and later forms waited 36 s on the updater's lock and failed generically.
// Every update form now reads status first and refuses at once while the activation finishes.
func TestUpdateDuringAnActivationRefusesAtOnceAsBusy(t *testing.T) {
	for _, args := range [][]string{
		{"update"}, {"update", "--json"}, {"update", "--force"}, {"update", "--force", "--json"},
		{"update", "--approve", updateApprovalCandidateID, "--json"}, {"update", "download", "--json"},
		{"update", "check"}, {"update", "check", "--json"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			fixture := startUpdateApprovalControlFixture(t)
			fixture.setActivating()
			ctx := withUpdateDependencies(t.Context(), func(deps *updateDependencies) {
				deps.socket = func() (string, error) { return fixture.socket, nil }
				deps.inputIsTerminal = func(*cobra.Command) bool { return true }
				deps.releaseVersion = func(context.Context) (string, error) { return "2026.09.03.1", nil } // a newer release than the activation's
			})
			var stdout, stderr bytes.Buffer
			started := time.Now()
			code := run(ctx, args, &stdout, &stderr)
			output := stdout.String() + stderr.String()
			if code == 0 || time.Since(started) > 10*time.Second {
				t.Fatalf("exit %d after %v: %q", code, time.Since(started), output)
			}
			want := "An update to " + updateApprovalCandidateVersion + " is in progress: verifying the new version (up to 10 minutes). Run `pb update status` to follow it, and `pb update` again once it has finished."
			if !strings.Contains(output, want) || strings.Contains(output, `"ok":true`) {
				t.Fatalf("busy refusal missing: %q", output)
			}
			if slices.Contains(args, "--json") && !strings.Contains(output, `"code":"update_busy"`) {
				t.Fatalf("JSON code is not update_busy: %q", output)
			}
			requireUpdateRequests(t, fixture)
		})
	}
}

// Smoke rehearsal: after the .11 activation committed, status showed latest .10 and check_failed from checks made
// during the activation. The installed release is the latest known; only a check after the install keeps its failure.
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

// An updater that drops the request while it restarts after a commit gets the same retry answer from check as from
// status, not the generic failure (linuxpool .20 to .21, 2026-11-26: check --json was fine, text check was generic).
func TestUpdateCheckWhileTheUpdaterRestartsSaysRetry(t *testing.T) {
	fixture := startUpdateApprovalControlFixture(t)
	fixture.mu.Lock()
	fixture.drop = true
	fixture.mu.Unlock()
	var installed pendingInstallRecord
	ctx := pendingUpdateContext(t, fixture, &installed, false)
	for _, args := range [][]string{{"update", "check"}, {"update", "status"}} {
		var stdout, stderr bytes.Buffer
		if code := run(ctx, args, &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), "The Paperboat updater is not answering") {
			t.Fatalf("%v while the updater restarts: %d %q %q", args, code, stdout.String(), stderr.String())
		}
	}
}

// Windows: while the activator switches services nothing answers on the updater's pipe; the activator service
// itself runs, and check and status say an update is in progress (winpool 12-02: check said "available", status
// "updater is not answering" for the first ~35 s of an activation).
func TestUpdateCheckAndStatusWhileTheActivatorRunsSayInProgress(t *testing.T) {
	fixture := startUpdateApprovalControlFixture(t)
	fixture.mu.Lock()
	fixture.drop = true
	fixture.mu.Unlock()
	var installed pendingInstallRecord
	ctx := withUpdateDependencies(pendingUpdateContext(t, fixture, &installed, false), func(deps *updateDependencies) {
		deps.activating = func() (bool, error) { return true, nil }
	})
	for _, args := range [][]string{{"update", "check"}, {"update", "status"}, {"update", "--json"}} {
		var stdout, stderr bytes.Buffer
		code := run(ctx, args, &stdout, &stderr)
		if out := stdout.String() + stderr.String(); code == 0 || !strings.Contains(out, "is in progress") || strings.Contains(out, "not answering") {
			t.Fatalf("%v while the activator runs: %d %q %q", args, code, stdout.String(), stderr.String())
		}
	}
}
