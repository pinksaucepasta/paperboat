package daemoncmd

import (
	"bufio"
	"context"
	"errors"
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
