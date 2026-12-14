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

// paperboatd restarting the host child (pb pair, set-user) closes the supervisor pipe: EOF is its designed stop
// (contract A1), so the child exits cleanly instead of reporting a failure the user sees as "could not finish the
// command" (container e2e, 2026-12-10). A read that fails is still a failure.
func TestHostChildSupervisorEOFIsACleanStop(t *testing.T) {
	hostd := func(ctx context.Context) error { <-ctx.Done(); return errors.New("hostd was stopped while it served") }
	pipe := func(readErr error) hostComponent {
		return hostComponent{name: "supervisor pipe", run: func(ctx context.Context) error {
			return runSupervisorPipe(ctx, readFailingPipe{readErr}, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, nil)
		}}
	}
	if err := runHostComponents(t.Context(), time.Second, []hostComponent{{name: "hostd", run: hostd}, pipe(io.EOF)}); err != nil {
		t.Fatalf("EOF from paperboatd: err = %v, want a clean stop", err)
	}
	broken := errors.New("connection reset")
	err := runHostComponents(t.Context(), time.Second, []hostComponent{{name: "hostd", run: hostd}, pipe(broken)})
	var ended *hostComponentError
	if !errors.Is(err, broken) || !errors.As(err, &ended) || ended.name != "supervisor pipe" {
		t.Fatalf("failed read: err = %v, want the supervisor pipe failure", err)
	}
}

type readFailingPipe struct{ err error }

func (p readFailingPipe) Read([]byte) (int, error)  { return 0, p.err }
func (readFailingPipe) Write(b []byte) (int, error) { return len(b), nil }
func (readFailingPipe) Close() error                { return nil }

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
		}, nil)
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
	enroll := func(_ context.Context, offer hostEnrollment) error {
		if offer.Credential != "pbe_secret" {
			t.Errorf("credential %q", offer.Credential)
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

// win-diff-1 W3: "ready" used to mean only that the work socket listened, so paperboatd dropped the enrollment
// before it was used; an enrollment that then failed left the machine signed out for good. Offered an enrollment,
// the host child is ready only once enrolled; a failed enrollment is never ready (the next child gets the offer).
func TestHostChildIsReadyOnlyOnceTheOfferedEnrollmentWorked(t *testing.T) {
	listening := func(context.Context) error { return nil }
	failed := errors.New("server unreachable")
	enrolls := 0
	enrolled := func(context.Context) error { enrolls++; return failed }
	offer := hostEnrollment{Credential: "pbe_secret"}
	if err := hostChildReady(t.Context(), offer, listening, enrolled); !errors.Is(err, failed) || enrolls != 1 {
		t.Fatalf("a failed enrollment reported ready: %v (%d enrolls)", err, enrolls)
	}
	if err := hostChildReady(t.Context(), offer, listening, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("an enrolled child was not ready: %v", err)
	}
	if err := hostChildReady(t.Context(), hostEnrollment{}, listening, enrolled); err != nil || enrolls != 1 {
		t.Fatalf("without an offer the child waited for enrollment: %v (%d enrolls)", err, enrolls)
	}
}

// Windows pb pair --name travels with the enrollment (root\enrollment.json, paperboatd's offer on stdin): the host child
// enrolls with that name, and without one it leaves the name to bootstrap (the computer's name).
func TestHostChildEnrollsWithTheNamePairChose(t *testing.T) {
	offer := readEnrollmentCredential(strings.NewReader(`{"enrollment_credential":"pbe_secret","name":"build-box"}`), time.Second)
	got := strings.Join(enrollArguments("https://control.example.test", "/state", offer), " ")
	if offer.Name != "build-box" || !strings.HasSuffix(got, "--state-root /state --name build-box") {
		t.Fatalf("offer %+v enrolled with %q", offer, got)
	}
	offer = readEnrollmentCredential(strings.NewReader(`{"enrollment_credential":"pbe_secret"}`), time.Second)
	if got := strings.Join(enrollArguments("https://control.example.test", "/state", offer), " "); strings.Contains(got, "--name") {
		t.Fatalf("no chosen name enrolled with %q", got)
	}
}
