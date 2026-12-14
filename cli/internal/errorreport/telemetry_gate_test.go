package errorreport

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// choiceEnv gives the test its own config file and a build with a reporting address, and returns a setter for
// `pb config set telemetry`.
func choiceEnv(t *testing.T) func(value string) {
	t.Helper()
	t.Setenv("PAPERBOAT_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("PB_TELEMETRY", "")
	t.Setenv("PB_SENTRY_ENABLED", "")
	oldDSN := buildinfo.DefaultSentryDSN
	buildinfo.DefaultSentryDSN = "https://public@example.test/1"
	t.Cleanup(func() { buildinfo.DefaultSentryDSN = oldDSN })
	return func(value string) {
		t.Helper()
		cfg, err := config.Load("")
		if err != nil {
			t.Fatal(err)
		}
		cfg.Diagnostics.Telemetry = value
		if err := cfg.Save(); err != nil {
			t.Fatal(err)
		}
	}
}

func countingServer(t *testing.T, hold <-chan struct{}, entered chan<- struct{}) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if hold != nil {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-hold
		}
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

func serverDSN(server *httptest.Server) string {
	return strings.Replace(server.URL, "http://", "http://public@", 1) + "/1"
}

// Flipping the choice off in a running reporter stops events, logs, spans, metrics and failure counts (nothing reaches
// the server) while local diagnostics keep recording; flipping it on sends again.
func TestRuntimeChoiceStopsAndResumesEverySignal(t *testing.T) {
	set := choiceEnv(t)
	server, requests := countingServer(t, nil, nil)
	reporter := newSignalReporter(serverDSN(server), "test-release", sentry.NewHTTPTransport(), true, true, 1)
	defer reporter.Flush(context.Background())
	var local atomic.Int32
	defer InstallFaultObserver(func(context.Context, Fault) { local.Add(1) })()
	value := 0.0
	reporter.RegisterMetrics(func() []MetricSample {
		value++
		return []MetricSample{{Name: "paperboat_runtime_restart_total_snapshot", Value: value}}
	}, []MetricDescriptor{{Name: "paperboat_runtime_restart_total_snapshot"}})
	ctx := context.Background()
	emit := func(classification string) {
		reporter.Capture(ctx, "pb", classification)
		reporter.CaptureFailure(ctx, "pb", "login", "local_gateway", "local_gateway_failed", errors.New("x"))
		spanCtx, end := reporter.Start(ctx, "paperboat-cli", "login")
		reporter.Observe(spanCtx, "paperboat-cli", "login", "failed", time.Second)
		end("failed")
		reporter.sampleMetrics()
		reporter.failureTick(true)
		reporter.client.Flush(2 * time.Second)
	}
	emit("first_report")
	sent := requests.Load()
	if sent == 0 {
		t.Fatal("an enabled reporter sent nothing")
	}
	set("off")
	reporter.ApplyChoice()
	locallyBefore := local.Load()
	emit("second_report")
	if requests.Load() != sent {
		t.Fatalf("requests after off = %d, want %d: a signal reached the transport", requests.Load(), sent)
	}
	if local.Load() == locallyBefore {
		t.Fatal("local diagnostics stopped recording when telemetry went off")
	}
	set("on")
	reporter.ApplyChoice()
	emit("third_report")
	if requests.Load() == sent {
		t.Fatal("telemetry on again sent nothing")
	}
}

// Signals the SDK had queued when the choice went off are dropped, not sent.
func TestRuntimeOffDropsTheQueue(t *testing.T) {
	set := choiceEnv(t)
	hold, entered := make(chan struct{}), make(chan struct{}, 1)
	server, requests := countingServer(t, hold, entered)
	transport := sentry.NewHTTPTransport()
	transport.BufferSize = 8
	reporter := newSignalReporter(serverDSN(server), "test-release", transport, false, false, 0)
	defer reporter.Flush(context.Background())
	reporter.Capture(context.Background(), "pb", "first_report")
	<-entered // the worker is stuck in this request; the next two wait in the SDK queue
	reporter.Capture(context.Background(), "pb", "second_report")
	reporter.Capture(context.Background(), "pb", "third_report")
	set("off")
	reporter.ApplyChoice()
	close(hold)
	reporter.client.Flush(2 * time.Second)
	if requests.Load() != 1 {
		t.Fatalf("requests=%d, want only the one already in flight", requests.Load())
	}
}

// The sampler tick re-reads the saved choice (the safety net when the daemon was not told), both ways.
func TestSamplerTickPicksUpAChangedChoice(t *testing.T) {
	set := choiceEnv(t)
	old := samplerInterval
	samplerInterval = 5 * time.Millisecond
	t.Cleanup(func() { samplerInterval = old })
	server, _ := countingServer(t, nil, nil)
	reporter := newSignalReporter(serverDSN(server), "test-release", sentry.NewHTTPTransport(), false, false, 0) // metrics off: the tick still runs
	defer reporter.Flush(context.Background())
	waitDisabled := func(want bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			if reporter.disabled.Load() == want {
				return
			}
		}
		t.Fatalf("disabled never became %v", want)
	}
	set("off")
	waitDisabled(true)
	set("on")
	waitDisabled(false)
}

// A config of "on" never enables what the build or environment disables, and a reporter built while the config said
// off can be switched on later.
func TestRuntimeChoiceObeysEnvironmentAndBuild(t *testing.T) {
	set := choiceEnv(t)
	t.Setenv("PB_SENTRY_DSN", "https://public@example.test/1") // FromEnvironment accepts https only; nothing is sent
	t.Setenv("PB_SENTRY_RELEASE", "test-release")
	set("off")
	reporter := FromEnvironment()
	defer reporter.Flush(context.Background())
	if reporter.client == nil || reporter.Enabled() {
		t.Fatal("a reporter built with telemetry off should exist, gated")
	}
	set("on")
	reporter.ApplyChoice()
	if !reporter.Enabled() {
		t.Fatal("telemetry on did not reach a reporter built while off")
	}
	t.Setenv("PB_TELEMETRY", "0")
	reporter.ApplyChoice()
	if reporter.Enabled() {
		t.Fatal("config on enabled what PB_TELEMETRY=0 disables")
	}
	t.Setenv("PB_TELEMETRY", "")
	buildinfo.DefaultSentryDSN = ""
	t.Setenv("PB_SENTRY_DSN", "")
	if on, source := ReportingChoice(); on || source != "config" {
		t.Fatalf("config on enabled a build without a reporting address: %v %s", on, source)
	}
}

// A reporter's sampler re-reads the choice for the build it was made for: a later change of the package variable
// (a test's, as choiceEnv makes while an earlier test's reporter still runs) races with nothing.
func TestSamplerChoiceUsesTheBuildTheReporterWasMadeFor(t *testing.T) {
	set := choiceEnv(t)
	set("on")
	old := samplerInterval
	samplerInterval = time.Millisecond
	reporter := newReporter("https://public@example.invalid/1", "paperboat-test", &recordingTransport{})
	samplerInterval = old
	defer reporter.Flush(context.Background())
	time.Sleep(10 * time.Millisecond) // the sampler ticks and re-reads the choice
	buildinfo.DefaultSentryDSN = ""
	time.Sleep(10 * time.Millisecond)
	if !reporter.Enabled() {
		t.Fatal("the reporter's choice followed a later change of the build variable")
	}
}

// A config that cannot be read reads as "no choice" (on in release builds); it must not turn a running daemon's
// telemetry back on.
func TestUnreadableConfigKeepsTheLastAppliedChoice(t *testing.T) {
	set := choiceEnv(t)
	reporter := newSignalReporter("https://public@example.test/1", "test-release", sentry.NewHTTPTransport(), false, false, 0)
	defer reporter.Flush(context.Background())
	set("off")
	reporter.ApplyChoice()
	if reporter.Enabled() {
		t.Fatal("telemetry off did not apply")
	}
	if err := os.WriteFile(os.Getenv("PAPERBOAT_CONFIG"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	reporter.ApplyChoice()
	if reporter.Enabled() {
		t.Fatal("a broken config file turned telemetry back on")
	}
}

// The off gate sits below the exit hold, so what the hold sends later (its timed release, an exit without a daemon)
// and what the daemon forwards for CLI processes (forwardLoop) are refused while telemetry is off.
func TestOffGateAlsoRefusesWhatTheHoldAndForwardingSend(t *testing.T) {
	set := choiceEnv(t)
	exporter := newExporter(t, 0, nil)
	reporter := productionReporter(exporter)
	defer reporter.Flush(context.Background())
	post := func() error {
		request, err := http.NewRequest(http.MethodPost, exporter.URL, strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		response, err := (&http.Client{Transport: reporter.hold}).Do(request)
		if err == nil {
			response.Body.Close()
		}
		return err
	}
	send := func() {
		reporter.hold.mu.Lock()
		reporter.hold.sending++
		reporter.hold.mu.Unlock()
		reporter.hold.send(context.Background(), []heldRequest{{url: exporter.URL, header: http.Header{}, body: []byte("x")}})
	}
	set("off")
	reporter.ApplyChoice()
	if err := post(); err == nil {
		t.Fatal("a request through the hold's transport reached the network while off")
	}
	send()
	if got := exporter.received(); len(got) != 0 {
		t.Fatalf("%d held requests were sent while off", len(got))
	}
	set("on")
	reporter.ApplyChoice()
	if err := post(); err != nil {
		t.Fatal(err)
	}
	send()
	if got := exporter.received(); len(got) != 2 {
		t.Fatalf("on again sent %d requests, want 2", len(got))
	}
}

// A CLI process that held reports while telemetry was on does not hand them to the daemon, nor send them, once it is
// off at exit.
func TestExitDoesNotHandOverReportsHeldBeforeTelemetryWentOff(t *testing.T) {
	set := choiceEnv(t)
	exporter := newExporter(t, 0, nil)
	reporter := processReporter(exporter)
	processReports(reporter)
	set("off")
	reporter.ApplyChoice()
	handedOver := false
	reporter.FlushHandingOff(context.Background(), func(context.Context, [][]byte) error {
		handedOver = true
		return nil
	})
	if handedOver {
		t.Fatal("held reports were handed to the daemon while telemetry was off")
	}
	if got := exporter.received(); len(got) != 0 {
		t.Fatalf("%d envelopes were posted while off", len(got))
	}
}

// A reporter's sampler reads its interval when the reporter is built: a later change of samplerInterval (the next
// test, as TestSamplerTickPicksUpAChangedChoice does while an earlier test's reporter still runs) races with nothing.
func TestSamplerIntervalIsReadWhenTheReporterIsBuilt(t *testing.T) {
	reporter := newReporter("https://public@example.invalid/1", "paperboat-test", &recordingTransport{})
	defer reporter.Flush(context.Background())
	old := samplerInterval
	samplerInterval = time.Hour
	time.Sleep(10 * time.Millisecond) // the sampler goroutine has started
	samplerInterval = old
}

func newReporter(dsn, release string, transport sentry.Transport) *Reporter {
	return newSignalReporter(dsn, release, transport, false, false, 0)
}
