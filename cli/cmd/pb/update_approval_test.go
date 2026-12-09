//go:build darwin || linux

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workerupdate"
)

const updateApprovalCandidateVersion = "2026.09.30.9"

type updateApprovalControlFixture struct {
	listener *net.UnixListener
	socket   string
	done     chan struct{}
	mu       sync.Mutex
	requests []updated.ControlRequest
	pending  bool // answer as an install whose enrollment is not committed; guarded by mu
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
	response := updated.ControlResponse{Schema: updated.ControlProtocolV1, Status: "ok", Version: updateApprovalCandidateVersion}
	if decodeErr != nil {
		response = updated.ControlResponse{Schema: updated.ControlProtocolV1, Status: "error", ErrorCode: "invalid_request", ErrorMessage: "invalid local test request"}
	} else if request.Operation == "check" {
		response.Pending = f.isPending()
	} else if request.Operation == "status" && f.isPending() {
		// A pending updater reports the activation it is finishing, as control_unix.go does.
		response.Pending = true
		response.Transaction = workerupdate.TransactionState{CandidateVersion: updateApprovalCandidateVersion, HealthDeadline: time.Now().Add(5 * time.Minute)}
	} else if f.isPending() {
		response = updated.ControlResponse{Schema: updated.ControlProtocolV1, Status: "error", ErrorCode: "installation_pending"}
	}
	_ = json.NewEncoder(connection).Encode(response)
	_ = connection.CloseWrite()
}

func (f *updateApprovalControlFixture) recordedRequests() []updated.ControlRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]updated.ControlRequest(nil), f.requests...)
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
