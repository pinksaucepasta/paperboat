package daemoncmd

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Every part of the host child starts, and a stop signal (ctx) stops them all cleanly with no error.
func TestHostChildStartsAllPartsAndStopsCleanly(t *testing.T) {
	var started, stopped atomic.Int32
	part := func(ctx context.Context) error {
		started.Add(1)
		<-ctx.Done()
		stopped.Add(1)
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runHostComponents(ctx, time.Second, []hostComponent{{name: "local daemon", run: part}, {name: "hostd", run: part}, {name: "config sync", run: part}})
	}()
	deadline := time.Now().Add(2 * time.Second)
	for started.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if started.Load() != 3 {
		t.Fatalf("started %d of 3 parts", started.Load())
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("clean stop returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("host child did not stop")
	}
	if stopped.Load() != 3 {
		t.Fatalf("stopped %d of 3 parts", stopped.Load())
	}
}

// One part ending stops the others and the child exits with that part named, so paperboatd restarts all of them.
func TestHostChildEndsAllPartsWhenOneFails(t *testing.T) {
	var stopped atomic.Int32
	waiting := func(ctx context.Context) error { <-ctx.Done(); stopped.Add(1); return ctx.Err() }
	failure := errors.New("listener lost")
	err := runHostComponents(t.Context(), time.Second, []hostComponent{
		{name: "local daemon", run: waiting},
		{name: "hostd", run: func(context.Context) error { return failure }},
		{name: "config sync", run: waiting},
	})
	if !errors.Is(err, failure) || !strings.Contains(err.Error(), "hostd") {
		t.Fatalf("err = %v, want the hostd failure", err)
	}
	if stopped.Load() != 2 {
		t.Fatalf("stopped %d of the 2 other parts", stopped.Load())
	}
	// A part that returns nil by itself is still an end of the child.
	err = runHostComponents(t.Context(), time.Second, []hostComponent{{name: "config sync", run: func(context.Context) error { return nil }}, {name: "hostd", run: waiting}})
	var ended *hostComponentError
	if !errors.As(err, &ended) || ended.name != "config sync" {
		t.Fatalf("err = %v, want config sync named", err)
	}
}

func TestHostChildReportsAPartThatDoesNotStop(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := runHostComponents(ctx, 50*time.Millisecond, []hostComponent{{name: "hostd", run: func(context.Context) error { <-release; return nil }}})
	if err == nil || !strings.Contains(err.Error(), "did not stop") {
		t.Fatalf("err = %v, want a stuck-part error", err)
	}
}

// The supervisor pipe (contract A1): "ready\n" only once the work socket listens; EOF from paperboatd ends the child.
func TestHostChildSupervisorPipeReadyThenEOF(t *testing.T) {
	childEnd, parentEnd, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	readyEnd, childWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	pipe := struct {
		io.Reader
		io.Writer
		io.Closer
	}{childEnd, childWrite, multiCloser{childEnd, childWrite}}
	listening := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- runSupervisorPipe(t.Context(), pipe, func(ctx context.Context) error {
			select {
			case <-listening:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	line := make(chan string, 1)
	go func() {
		buffer := make([]byte, 16)
		n, _ := readyEnd.Read(buffer)
		line <- string(buffer[:n])
	}()
	select {
	case got := <-line:
		t.Fatalf("ready before listening: %q", got)
	case <-time.After(100 * time.Millisecond):
	}
	close(listening)
	select {
	case got := <-line:
		if got != "ready\n" {
			t.Fatalf("line = %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no ready line")
	}
	_ = parentEnd.Close() // paperboatd died
	select {
	case err := <-done:
		if !errors.Is(err, errSupervisorGone) {
			t.Fatalf("err = %v, want errSupervisorGone", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("EOF did not end the child")
	}
}

type multiCloser []io.Closer

func (m multiCloser) Close() error {
	var errs []error
	for _, closer := range m {
		errs = append(errs, closer.Close())
	}
	return errors.Join(errs...)
}

func TestHostChildWaitsForEnrollment(t *testing.T) {
	old := hostChildEnrollmentPoll
	hostChildEnrollmentPoll = 5 * time.Millisecond
	defer func() { hostChildEnrollmentPoll = old }()
	var calls atomic.Int32
	err := waitHostChildEnrolled(t.Context(), func() (string, error) {
		if calls.Add(1) < 3 {
			return "", os.ErrNotExist
		}
		return "machine", nil
	})
	if err != nil || calls.Load() != 3 {
		t.Fatalf("err = %v after %d checks", err, calls.Load())
	}
	broken := errors.New("identity unreadable")
	if err := waitHostChildEnrolled(t.Context(), func() (string, error) { return "", broken }); !errors.Is(err, broken) {
		t.Fatalf("err = %v", err)
	}
}

// paperboatd's credential arrives on a pipe as P2's HostEnrollment JSON; a terminal or /dev/null (a hand run) is
// not waited for.
func TestEnrollmentCredentialIsReadFromAPipeAndNotWaitedForOnATerminal(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	_, _ = writer.WriteString(`{"enrollment_credential":" pbe_secret ","machine_id":"mach_1"}`)
	_ = writer.Close()
	if got := readEnrollmentCredential(reader, time.Second); got != (hostEnrollment{Credential: "pbe_secret", MachineID: "mach_1"}) {
		t.Fatalf("offer %+v", got)
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	started := time.Now()
	if got := readEnrollmentCredential(null, 5*time.Second); got != (hostEnrollment{}) || time.Since(started) > time.Second {
		t.Fatalf("null device: %q after %s", got, time.Since(started))
	}
}

// The offer enrolls a state with no machine, does nothing on a state enrolled as the named machine, and refuses a
// state enrolled as another one.
func TestEnrollmentOfferEnrollsOnceAndRefusesAnotherMachinesState(t *testing.T) {
	enrolls := 0
	enroll := func(_ context.Context, credential string) error {
		if credential != "pbe_secret" {
			t.Errorf("credential %q", credential)
		}
		enrolls++
		return nil
	}
	offer := hostEnrollment{Credential: "pbe_secret", MachineID: "mach_1"}
	none := func() (string, error) { return "", os.ErrNotExist }
	if err := enrollWithOffer(t.Context(), offer, none, enroll); err != nil || enrolls != 1 {
		t.Fatalf("fresh state: %v, %d enrolls", err, enrolls)
	}
	same := func() (string, error) { return "mach_1", nil }
	if err := enrollWithOffer(t.Context(), offer, same, enroll); err != nil || enrolls != 1 {
		t.Fatalf("same machine: %v, %d enrolls", err, enrolls)
	}
	other := func() (string, error) { return "mach_2", nil }
	if err := enrollWithOffer(t.Context(), offer, other, enroll); err == nil || enrolls != 1 {
		t.Fatalf("another machine's state: %v, %d enrolls", err, enrolls)
	}
	if err := enrollWithOffer(t.Context(), hostEnrollment{}, none, enroll); err != nil || enrolls != 1 {
		t.Fatalf("no offer: %v, %d enrolls", err, enrolls)
	}
}
