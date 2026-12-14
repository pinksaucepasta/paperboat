package daemoncmd

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// A missing sessions process is asked of paperboatd on the supervisor pipe and the request waits for its answer: a
// failed start comes back at once with paperboatd's step and cause (not after hostd's 30 s wait), and paperboatd
// going away ends the wait too. Run by hand there is nobody to ask, and the error says so.
func TestHostChildAsksPaperboatdForTheSessionsProcess(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	sessions := &sessionsRequests{pipe: writer}
	ask := func() (<-chan error, string) {
		result := make(chan error, 1)
		go func() { result <- sessions.request(t.Context()) }()
		line, err := bufio.NewReader(reader).ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		return result, line
	}
	answered := func(result <-chan error) error {
		select {
		case err := <-result:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("the request was not answered")
			return nil
		}
	}

	result, line := ask()
	if line != "sessions\n" {
		t.Fatalf("the supervisor pipe carried %q; want the sessions request", line)
	}
	if _, err := readSupervisorAnswers(strings.NewReader("ready\nsessions failed starting the sessions process failed: Access is denied.\n"), sessions.answer); err != nil {
		t.Fatal(err)
	}
	if err := answered(result); err == nil || !strings.Contains(err.Error(), "starting the sessions process failed: Access is denied.") {
		t.Fatalf("a failed start reached hostd as %v; want paperboatd's step and cause", err)
	}

	result, _ = ask()
	if _, err := readSupervisorAnswers(strings.NewReader("sessions ok\n"), sessions.answer); err != nil {
		t.Fatal(err)
	}
	if err := answered(result); err != nil {
		t.Fatalf("a started sessions process reached hostd as %v", err)
	}

	result, _ = ask()
	sessions.answer(errSupervisorGone) // the pipe ended
	if err := answered(result); !errors.Is(err, errSupervisorGone) {
		t.Fatalf("paperboatd going away reached hostd as %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := (&sessionsRequests{}).request(ctx); err == nil || !strings.Contains(err.Error(), "no Paperboat service") {
		t.Fatalf("a host child without paperboatd answered %v", err)
	}
}

// The pipe reader hands paperboatd's answers to the waiting requests (one answer wakes them all), a cancelled request
// stops waiting, and once paperboatd's lines end a new request fails at once instead of waiting out hostd's 30 s.
func TestSupervisorPipeAnswersEverySessionsWaiter(t *testing.T) {
	requests, requestWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer requests.Close()
	defer requestWriter.Close()
	sessions := &sessionsRequests{pipe: requestWriter}
	answers, answerWriter := io.Pipe()
	supervisorEnd := struct {
		io.Reader
		io.Writer
		io.Closer
	}{answers, io.Discard, answers}
	ended := make(chan error, 1)
	go func() {
		ended <- runSupervisorPipe(t.Context(), supervisorEnd, func(context.Context) error { return nil }, sessions.answer)
	}()

	results := make(chan error, 2)
	for range 2 {
		go func() { results <- sessions.request(t.Context()) }()
	}
	lines := bufio.NewReader(requests)
	for range 2 { // both are waiting once their requests are on the pipe
		if line, err := lines.ReadString('\n'); err != nil || line != "sessions\n" {
			t.Fatalf("request line %q, %v", line, err)
		}
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancelledResult := make(chan error, 1)
	go func() { cancelledResult <- sessions.request(cancelled) }()
	if _, err := lines.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-cancelledResult; !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled request ended with %v", err)
	}
	if _, err := io.WriteString(answerWriter, "sessions failed starting the sessions process failed: boom\n"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case err := <-results:
			if err == nil || !strings.Contains(err.Error(), "boom") {
				t.Fatalf("a waiter got %v; want paperboatd's cause", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("one answer did not wake every waiter")
		}
	}

	_ = answerWriter.Close() // paperboatd's lines end
	if err := <-ended; !errors.Is(err, errSupervisorGone) {
		t.Fatalf("the pipe ended with %v", err)
	}
	start := time.Now()
	if err := sessions.request(t.Context()); !errors.Is(err, errSupervisorGone) || time.Since(start) > time.Second {
		t.Fatalf("a request after the pipe ended got %v after %s; want errSupervisorGone at once", err, time.Since(start))
	}
}
