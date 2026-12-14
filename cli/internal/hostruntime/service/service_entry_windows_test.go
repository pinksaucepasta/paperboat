//go:build windows

package service

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

func TestSystemServiceEntryDoesNotReportRunningBeforeReadiness(t *testing.T) {
	runStarted := make(chan struct{})
	allowReady := make(chan struct{})
	result := make(chan struct {
		failed bool
		code   uint32
	}, 1)
	requests := make(chan svc.ChangeRequest)
	statuses := make(chan svc.Status, 8)
	entry := &systemServiceEntry{
		waitReady: true,
		run: func(ctx context.Context, ready func() error) error {
			close(runStarted)
			select {
			case <-allowReady:
			case <-ctx.Done():
				return ctx.Err()
			}
			if err := ready(); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		},
	}
	go func() {
		failed, code := entry.Execute(nil, requests, statuses)
		result <- struct {
			failed bool
			code   uint32
		}{failed: failed, code: code}
	}()

	if status := <-statuses; status.State != svc.StartPending {
		t.Fatalf("initial service state=%d want start pending", status.State)
	}
	<-runStarted
	select {
	case status := <-statuses:
		t.Fatalf("service reported state=%d before readiness", status.State)
	default:
	}

	close(allowReady)
	if status := <-statuses; status.State != svc.Running {
		t.Fatalf("ready service state=%d want running", status.State)
	}
	requests <- svc.ChangeRequest{Cmd: svc.Stop}
	if status := <-statuses; status.State != svc.StopPending {
		t.Fatalf("stop service state=%d want stop pending", status.State)
	}
	noStoppedStatus(t, statuses)
	select {
	case outcome := <-result:
		if outcome.failed || outcome.code != 0 {
			t.Fatalf("service outcome failed=%v code=%d", outcome.failed, outcome.code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("service entry did not stop")
	}
}

func TestSystemServiceEntryFailsIfRunExitsBeforeReadiness(t *testing.T) {
	statuses := make(chan svc.Status, 8)
	requests := make(chan svc.ChangeRequest)
	entry := &systemServiceEntry{
		waitReady: true,
		run: func(context.Context, func() error) error {
			return errors.New("control listener failed")
		},
	}
	failed, code := entry.Execute(nil, requests, statuses)
	if !failed || code != 1 {
		t.Fatalf("service outcome failed=%v code=%d want failure", failed, code)
	}
	if status := <-statuses; status.State != svc.StartPending {
		t.Fatalf("initial service state=%d want start pending", status.State)
	}
	noStoppedStatus(t, statuses)
}

func TestSystemServiceEntryTreatsHandoffBeforeReadinessAsCleanStop(t *testing.T) {
	statuses := make(chan svc.Status, 8)
	requests := make(chan svc.ChangeRequest)
	entry := &systemServiceEntry{
		waitReady: true,
		run: func(context.Context, func() error) error {
			return ErrWindowsServiceHandoff
		},
	}

	failed, code := entry.Execute(nil, requests, statuses)
	if failed || code != 0 {
		t.Fatalf("service outcome failed=%v code=%d want clean handoff", failed, code)
	}
	if status := <-statuses; status.State != svc.StartPending {
		t.Fatalf("initial service state=%d want start pending", status.State)
	}
	noStoppedStatus(t, statuses)
}

func TestSystemServiceEntryDoesNotHideMixedStartupHandoffFailure(t *testing.T) {
	statuses := make(chan svc.Status, 8)
	requests := make(chan svc.ChangeRequest)
	entry := &systemServiceEntry{
		waitReady: true,
		run: func(context.Context, func() error) error {
			return errors.Join(ErrWindowsServiceHandoff, io.ErrUnexpectedEOF)
		},
	}

	failed, code := entry.Execute(nil, requests, statuses)
	if !failed || code != 1 {
		t.Fatalf("service outcome failed=%v code=%d want failure", failed, code)
	}
	if status := <-statuses; status.State != svc.StartPending {
		t.Fatalf("initial service state=%d want start pending", status.State)
	}
	noStoppedStatus(t, statuses)
}

func TestSystemServiceEntryDoesNotHideMixedFailureDuringStop(t *testing.T) {
	started := make(chan struct{})
	result := make(chan struct {
		failed bool
		code   uint32
	}, 1)
	requests := make(chan svc.ChangeRequest)
	statuses := make(chan svc.Status, 8)
	entry := &systemServiceEntry{run: func(ctx context.Context, _ func() error) error {
		close(started)
		<-ctx.Done()
		return errors.Join(ctx.Err(), io.ErrUnexpectedEOF)
	}}
	go func() {
		failed, code := entry.Execute(nil, requests, statuses)
		result <- struct {
			failed bool
			code   uint32
		}{failed: failed, code: code}
	}()

	if status := <-statuses; status.State != svc.StartPending {
		t.Fatalf("initial service state=%d want start pending", status.State)
	}
	<-started
	if status := <-statuses; status.State != svc.Running {
		t.Fatalf("service state=%d want running", status.State)
	}
	requests <- svc.ChangeRequest{Cmd: svc.Stop}
	if status := <-statuses; status.State != svc.StopPending {
		t.Fatalf("stop service state=%d want stop pending", status.State)
	}
	noStoppedStatus(t, statuses)
	select {
	case outcome := <-result:
		if !outcome.failed || outcome.code != 1 {
			t.Fatalf("service outcome failed=%v code=%d want failure", outcome.failed, outcome.code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("service entry did not stop")
	}
}

func TestOnlyContextCanceledDoesNotHideJoinedFailure(t *testing.T) {
	if !onlyContextCanceled(context.Canceled) || !onlyContextCanceled(errors.Join(context.Canceled, context.Canceled)) {
		t.Fatal("cancellation-only result was not recognized")
	}
	if onlyContextCanceled(nil) || onlyContextCanceled(errors.Join(context.Canceled, errors.New("sidecar failed"))) {
		t.Fatal("real sidecar failure was hidden by joined cancellation")
	}
}

func TestSessionPriority(t *testing.T) {
	cases := []struct {
		state uint32
		want  int
	}{
		{windows.WTSActive, 0},
		{windows.WTSConnected, 1},
		{windows.WTSDisconnected, 2},
		{windows.WTSIdle, 3},
	}
	for _, test := range cases {
		if got := sessionPriority(test.state); got != test.want {
			t.Errorf("sessionPriority(%d) = %d, want %d", test.state, got, test.want)
		}
	}
}

func TestLocalS4URequestUsesTheLocalAuthenticationSubmitType(t *testing.T) {
	pointer, length, keepAlive, err := localS4URequest("paperboat")
	if err != nil {
		t.Fatal(err)
	}
	if length <= uint32(unsafe.Sizeof(msvS4ULogonRequest{})) {
		t.Fatalf("request length = %d, want complete buffer larger than %d", length, unsafe.Sizeof(msvS4ULogonRequest{}))
	}
	request := (*msvS4ULogonRequest)(pointer)
	if request.MessageType != msvS4ULogon || windows.UTF16PtrToString(request.UserPrincipalName.Buffer) != "paperboat" || windows.UTF16PtrToString(request.DomainName.Buffer) != "." {
		t.Fatalf("unexpected local S4U request: %#v", request)
	}
	if keepAlive == nil {
		t.Fatal("S4U request backing storage is not retained")
	}
	start := uintptr(pointer)
	end := start + uintptr(length)
	for _, field := range []*uint16{request.UserPrincipalName.Buffer, request.DomainName.Buffer} {
		if field == nil || uintptr(unsafe.Pointer(field)) < start || uintptr(unsafe.Pointer(field)) >= end {
			t.Fatalf("S4U string pointer %p is outside request buffer [%#x, %#x)", field, start, end)
		}
	}
}

// noStoppedStatus: x/sys/windows/svc takes the exit code only from Execute's return value and sends the
// final Stopped itself; a Stopped sent through the channel earlier reaches the SCM with exit code 0, so a
// failed service looked like a clean stop and its recovery action never ran.
func noStoppedStatus(t *testing.T, statuses <-chan svc.Status) {
	t.Helper()
	for {
		select {
		case status := <-statuses:
			if status.State == svc.Stopped {
				t.Fatalf("Execute sent a Stopped status itself: %+v", status)
			}
		default:
			return
		}
	}
}

// A system service (paperboatd) whose workload does not return after Stop left SCM in StopPending for good: the stop
// is bounded, and a second Stop ends it at once, both as a clean exit (an error exit would make SCM's recovery start
// it again under the uninstall that stopped it).
func TestSystemServiceEntryStopIsBounded(t *testing.T) {
	previous := systemServiceStopLimit
	t.Cleanup(func() { systemServiceStopLimit = previous })
	for _, second := range []bool{false, true} {
		systemServiceStopLimit = time.Hour
		if !second {
			systemServiceStopLimit = 50 * time.Millisecond
		}
		release := make(chan struct{})
		result := make(chan bool, 1)
		requests := make(chan svc.ChangeRequest)
		statuses := make(chan svc.Status, 8)
		entry := &systemServiceEntry{run: func(context.Context, func() error) error { <-release; return nil }}
		go func() {
			failed, code := entry.Execute(nil, requests, statuses)
			result <- failed || code != 0
		}()
		if status := <-statuses; status.State != svc.StartPending {
			t.Fatalf("initial state=%d", status.State)
		}
		if status := <-statuses; status.State != svc.Running {
			t.Fatalf("state=%d want running", status.State)
		}
		requests <- svc.ChangeRequest{Cmd: svc.Stop}
		if status := <-statuses; status.State != svc.StopPending || status.WaitHint == 0 {
			t.Fatalf("stop status=%+v", status)
		}
		if second {
			requests <- svc.ChangeRequest{Cmd: svc.Stop}
		}
		select {
		case failed := <-result:
			if failed {
				t.Fatalf("second=%v: a requested stop ended as a failure", second)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("second=%v: the stop never ended", second)
		}
		close(release)
	}
}

// win-diff-1 W4: SCM was told 30 s while paperboatd's own stop allows the host child 60 s of drain plus 10 s, so a
// slow drain was cut off by the service process ending. The stop now lasts PaperboatdStopLimit and keeps SCM
// informed with advancing StopPending checkpoints until the workload returns.
func TestSystemServiceStopReportsProgressUntilTheWorkloadEnds(t *testing.T) {
	previousLimit, previousEvery := systemServiceStopLimit, stopCheckpointEvery
	t.Cleanup(func() { systemServiceStopLimit, stopCheckpointEvery = previousLimit, previousEvery })
	if PaperboatdStopLimit < 75*time.Second {
		t.Fatalf("PaperboatdStopLimit %s is shorter than paperboatd's own stop", PaperboatdStopLimit)
	}
	systemServiceStopLimit, stopCheckpointEvery = time.Hour, 20*time.Millisecond
	release := make(chan struct{})
	result := make(chan bool, 1)
	requests := make(chan svc.ChangeRequest)
	statuses := make(chan svc.Status, 64)
	entry := &systemServiceEntry{run: func(context.Context, func() error) error { <-release; return nil }}
	go func() {
		failed, code := entry.Execute(nil, requests, statuses)
		result <- failed || code != 0
	}()
	<-statuses // StartPending
	<-statuses // Running
	requests <- svc.ChangeRequest{Cmd: svc.Stop}
	last := uint32(0)
	for seen := 0; seen < 3; seen++ {
		status := <-statuses
		if status.State != svc.StopPending || status.WaitHint == 0 || status.CheckPoint <= last {
			t.Fatalf("stop report %d = %+v (previous checkpoint %d)", seen, status, last)
		}
		last = status.CheckPoint
	}
	close(release)
	select {
	case failed := <-result:
		if failed {
			t.Fatal("a requested stop ended as a failure")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stop did not end when the workload returned")
	}
}
