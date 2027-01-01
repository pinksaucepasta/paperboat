package errorreport

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/clientreport"
)

const personsServer = "https://api.boat.example.test"

// fakeOwnServer is the person's own server at personsServer.
type fakeOwnServer struct {
	features string
	status   int
	mu       sync.Mutex
	asked    int
	reports  []string
	strays   []string
}

func (s *fakeOwnServer) RoundTrip(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer := func(status int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	switch r.Method + " " + r.URL.String() {
	case "GET " + personsServer + "/v1/client-configuration":
		s.asked++
		if r.Header.Get("Authorization") != "" {
			s.strays = append(s.strays, "a sign-in with the configuration")
		}
		return answer(http.StatusOK, `{"data":{"features":[`+s.features+`]}}`)
	case "POST " + personsServer + clientreport.Path:
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer theirs" {
			s.strays = append(s.strays, "a report without a sign-in")
		}
		s.reports = append(s.reports, string(body))
		return answer(s.status, "")
	}
	s.strays = append(s.strays, r.URL.String())
	return answer(http.StatusNotFound, "")
}

func (s *fakeOwnServer) got(t *testing.T) (asked int, reports []string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.strays) != 0 {
		t.Fatalf("unexpected requests: %q", s.strays)
	}
	return s.asked, append([]string(nil), s.reports...)
}

// useOwnServer installs a fake server of the person's own; the returned function is a sign-in to server with that telemetry setting.
func useOwnServer(t *testing.T, features string, status int) (*fakeOwnServer, func(server, telemetry string)) {
	t.Helper()
	choiceEnv(t)
	t.Setenv("PB_SENTRY_DSN", "")
	own := &fakeOwnServer{features: features, status: status}
	UseServerAccess(ServerAccess{Transport: own, Sign: func(_ context.Context, server string, request *http.Request, _ []byte) error {
		if server != personsServer {
			return fmt.Errorf("signed for %s", server)
		}
		request.Header.Set("Authorization", "Bearer theirs")
		return nil
	}})
	t.Cleanup(func() { serverAccess.Store(nil) })
	return own, func(server, telemetry string) {
		t.Helper()
		cfg, err := config.Load("")
		if err != nil {
			t.Fatal(err)
		}
		cfg.SetServer(server)
		cfg.Diagnostics.Telemetry = telemetry
		if err := cfg.Save(); err != nil {
			t.Fatal(err)
		}
	}
}

// pb with a server that is not Paperboat's sent no reports at all. They go to that server, whatever turned them on,
// and none of them, nor any log, metric or trace, ever goes to us.
func TestReportsGoToThePersonsOwnServerAndNeverToOurs(t *testing.T) {
	own, use := useOwnServer(t, `"own_accounts","client_reports"`, http.StatusNoContent)
	ours, oursGot := countingServer(t, nil, nil)
	use(personsServer, "")
	reporter := newSignalReporter(serverDSN(ours), "paperboat:2026.12.26.0", sentry.NewHTTPTransport(), true, true, 1)
	defer reporter.Flush(context.Background())
	emit := func(operation string) {
		t.Helper()
		ctx, end := reporter.Start(context.Background(), "pb", operation)
		reporter.CaptureFailure(ctx, "pb", operation, "peer_connect", "transport_failed", fmt.Errorf("open /home/ada/secret.txt: %w", syscall.EIO))
		reporter.Observe(ctx, "pb", operation, "failed", time.Second)
		end("failed")
		reporter.sampleMetrics()
		reporter.client.Flush(2 * time.Second)
	}
	reporter.ApplyChoice()
	emit("connect")
	_, reports := own.got(t)
	if len(reports) != 1 {
		t.Fatalf("their server got %d reports, want 1", len(reports))
	}
	var report clientreport.Report
	if err := json.Unmarshal([]byte(reports[0]), &report); err != nil || !report.Valid() || report.Component != clientreport.CLI || report.Operation != "connect" ||
		report.Code != "transport_failed" || report.Cause != "system_error" || report.Release != "paperboat:2026.12.26.0" {
		t.Fatalf("report %s, %v", reports[0], err)
	}
	if strings.Contains(reports[0], "/home/") || strings.Contains(reports[0], "secret") {
		t.Fatalf("the report holds the error's text: %s", reports[0])
	}
	use(personsServer, "on")
	reporter.ApplyChoice()
	emit("login")
	if _, reports = own.got(t); len(reports) != 2 {
		t.Fatalf("turned on by hand, their server has %d reports, want 2", len(reports))
	}
	use(personsServer, "off")
	reporter.ApplyChoice()
	emit("send")
	if _, reports = own.got(t); len(reports) != 2 {
		t.Fatal("turned off, a report was sent")
	}
	if n := oursGot.Load(); n != 0 {
		t.Fatalf("%d requests came to us from a computer with a server of its own", n)
	}
	use(buildinfo.DefaultServerURL, "")
	reporter.ApplyChoice()
	emit("exec")
	if _, reports = own.got(t); len(reports) != 2 || oursGot.Load() == 0 {
		t.Fatalf("back on our server: theirs has %d reports, we got %d requests", len(reports), oursGot.Load())
	}
}

// A server that fails, or takes no reports, is asked once and then left alone: no retry, and what comes next is dropped.
func TestAServerThatFailsIsNotAskedAgain(t *testing.T) {
	for _, c := range []struct {
		name, features string
		posts          int
	}{{"failing", `"client_reports"`, 1}, {"without the feature", `"own_accounts"`, 0}} {
		t.Run(c.name, func(t *testing.T) {
			own, use := useOwnServer(t, c.features, http.StatusServiceUnavailable)
			use(personsServer, "")
			reporter := newReporter("https://public@example.invalid/1", "test", &recordingTransport{})
			defer reporter.Flush(context.Background())
			reporter.ApplyChoice()
			for _, operation := range []string{"connect", "login", "send", "exec"} {
				reporter.CaptureFailure(context.Background(), "pb", operation, "peer_connect", "transport_failed", syscall.EIO)
				reporter.client.Flush(2 * time.Second)
			}
			if asked, reports := own.got(t); asked != 1 || len(reports) != c.posts {
				t.Fatalf("asked %d times, %d reports; want 1 and %d", asked, len(reports), c.posts)
			}
		})
	}
}

// What a command held for our tracker is not handed to the daemon once its server is another, and such a daemon
// takes nothing for our tracker either.
func TestNothingIsHandedOverForOurTrackerWithAnotherServer(t *testing.T) {
	_, use := useOwnServer(t, `"client_reports"`, http.StatusNoContent)
	exporter := newExporter(t, 0, nil)
	var envelopes [][]byte
	keep := func(_ context.Context, held [][]byte) error { envelopes = held; return nil }
	ours := processReporter(exporter)
	processReports(ours)
	ours.FlushHandingOff(context.Background(), keep)
	if len(envelopes) == 0 {
		t.Fatal("with our server nothing was handed over")
	}
	held := processReporter(exporter)
	processReports(held)
	use(personsServer, "")
	held.ApplyChoice()
	handed := false
	held.FlushHandingOff(context.Background(), func(context.Context, [][]byte) error { handed = true; return nil })
	daemon := productionReporter(exporter)
	defer daemon.Flush(context.Background())
	daemon.ApplyChoice()
	if err := daemon.AcceptHandoff(envelopes); err == nil || handed {
		t.Fatalf("handed over %t, taken by the daemon: %v", handed, err)
	}
	if got := exporter.received(); len(got) != 0 {
		t.Fatalf("%d envelopes came to us", len(got))
	}
}

// An error of the app's own code goes out with its type and place.
func TestAppErrorsHoldTypeAndPlace(t *testing.T) {
	own, use := useOwnServer(t, `"client_reports"`, http.StatusNoContent)
	use(personsServer, "")
	reporter := newReporter("https://public@example.invalid/1", "test", &recordingTransport{})
	defer reporter.Flush(context.Background())
	reporter.ApplyChoice()
	const reference = "support_01234567-89ab-4def-8123-456789abcdef"
	reporter.CaptureApp(context.Background(), reference, "_TypeError", "lib/ui/files_screen.dart", "FilesScreen.build", 12)
	reporter.client.Flush(2 * time.Second)
	_, reports := own.got(t)
	var report clientreport.Report
	if len(reports) != 1 || json.Unmarshal([]byte(reports[0]), &report) != nil || report.Component != clientreport.App || report.SupportReference != reference ||
		report.ErrorType != "TypeError" || report.SourceFile != "lib/ui/files_screen.dart" || report.SourceLine != 12 {
		t.Fatalf("reports %q", reports)
	}
}
