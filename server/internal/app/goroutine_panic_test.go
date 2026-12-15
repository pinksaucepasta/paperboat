package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// A panic in a server goroutine that is not a supervised worker reached no tracker: the process died with only a
// stderr trace. Now it is one event with the panic's stack, sent before the process still crashes (status 2), even
// with the report loop (Service.Run) not running to drain the queue: the crash flushes it (Service.Flush).
func TestGoroutinePanicIsReportedOnceAndStillCrashes(t *testing.T) {
	if os.Getenv("PAPERBOAT_SERVER_GOROUTINE_PANIC_CHILD") == "1" {
		events := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), `"exception"`) {
				fmt.Fprintln(os.Stderr, "tracker received the panic event")
			}
		}))
		host := strings.TrimPrefix(events.URL, "http://")
		reporter, err := supportreport.New(reportingTestStore{}, supportreport.Config{Enabled: true, DSN: "http://public@" + host + "/1", Release: "test", Environment: "test"})
		if err != nil {
			os.Exit(3)
		}
		reportGoroutinePanics(reporter)
		go func() {
			defer safego.Report()
			panic("boom-in-server-goroutine")
		}()
		time.Sleep(time.Minute) // the panic ends the process first
		os.Exit(0)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestGoroutinePanicIsReportedOnceAndStillCrashes$")
	command.Env = append(os.Environ(), "PAPERBOAT_SERVER_GOROUTINE_PANIC_CHILD=1", "GOTRACEBACK=single")
	var output strings.Builder
	command.Stdout, command.Stderr = &output, &output
	err := command.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(output.String(), "boom-in-server-goroutine") {
		t.Fatalf("exit = %v, want the status 2 of the unrecovered panic\n%s", err, output.String())
	}
	if got := strings.Count(output.String(), "tracker received the panic event"); got != 1 {
		t.Fatalf("panic events = %d, want 1\n%s", got, output.String())
	}
}
