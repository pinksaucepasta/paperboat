package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// The exit hand-off through the path `pb` really takes: the production reporter (FromEnvironment) started and
// finished by runWithReporter, openProcessDiagnostics' cleanup, a fake local daemon on the real local API, and a
// fake HTTPS exporter that answers after 500 ms. The child process isolates TLS roots and the reporter, like
// TestCommandAPIFinalCaptureExactlyOnce.

const exitExporterDelay = 500 * time.Millisecond

type reportingDaemonFake struct {
	mu     sync.Mutex
	got    []string
	refuse bool
	delay  time.Duration
}

func (*reportingDaemonFake) Diagnostics(context.Context) (localapi.DiagnosticSnapshot, error) {
	return localapi.DiagnosticSnapshot{}, errors.New("unused")
}
func (*reportingDaemonFake) RecordBugreportMarker(context.Context, string) error { return nil }
func (*reportingDaemonFake) CreateBugreport(context.Context) (diagnostics.Bundle, error) {
	return diagnostics.Bundle{}, errors.New("unused")
}
func (d *reportingDaemonFake) AcceptReports(envelopes [][]byte) error {
	time.Sleep(d.delay)
	if d.refuse {
		return errorreport.ErrHandoffRefused
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, envelope := range envelopes {
		d.got = append(d.got, string(envelope))
	}
	return nil
}

func (d *reportingDaemonFake) received() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return strings.Join(d.got, "\n")
}

type exitChildResult struct {
	Code      int `json:"code"`
	CloseNano int `json:"close_nano"`
}

// runExitScenario runs one pb process (see TestExitHandOffChild) against daemon (nil: no daemon is listening) and a
// slow exporter. It returns how long the process cleanup took and what the exporter received in-process.
func runExitScenario(t *testing.T, daemon *reportingDaemonFake) (time.Duration, string) {
	t.Helper()
	localDaemonReadinessTestConfig(t, false)
	paths, err := hostDependenciesOf(t.Context()).daemonPaths()
	if err != nil {
		t.Fatal(err)
	}
	if daemon != nil {
		store, err := localapi.NewSnapshotStore(&localapi.Snapshot{Schema: localapi.SnapshotSchemaV1, Generation: 1, ObservedAt: time.Now().UTC(), DaemonState: "ready", DaemonVersion: "dev"})
		if err != nil {
			t.Fatal(err)
		}
		serverConfig, err := commandLocalAPIServerConfig(paths.SocketPath, store)
		if err != nil {
			t.Fatal(err)
		}
		serverConfig.Diagnostics = daemon
		server, err := localapi.NewServer(serverConfig)
		if err != nil {
			t.Fatal(err)
		}
		serverCtx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- server.Run(serverCtx) }()
		defer stopLocalDaemonReadinessServer(t, cancel, done)
		waitForCommandSocket(t, paths.SocketPath)
	}
	var mu sync.Mutex
	var exported []string
	exporter := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var reader io.Reader = r.Body
		if r.Header.Get("Content-Encoding") == "gzip" {
			gz, err := gzip.NewReader(r.Body)
			if err != nil {
				http.Error(w, "invalid compression", http.StatusBadRequest)
				return
			}
			defer gz.Close()
			reader = gz
		}
		data, _ := io.ReadAll(io.LimitReader(reader, 1<<20))
		mu.Lock()
		exported = append(exported, string(data))
		mu.Unlock()
		time.Sleep(exitExporterDelay)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer exporter.Close()
	roots := filepath.Join(t.TempDir(), "sdk-test-roots.pem")
	if err := os.WriteFile(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: exporter.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	resultPath := filepath.Join(t.TempDir(), "result.json")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, executable, "-test.run=^TestExitHandOffChild$", "-test.timeout=15s")
	child.Env = append(os.Environ(), "PB_EXIT_CHILD=1", "PB_EXIT_SOCKET="+paths.SocketPath, "PB_EXIT_RESULT="+resultPath,
		"SSL_CERT_FILE="+roots, "SSL_CERT_DIR="+filepath.Dir(roots), "PB_SENTRY_ENABLED=true",
		"PB_SENTRY_DSN=https://public@"+strings.TrimPrefix(exporter.URL, "https://")+"/1", "PB_SENTRY_RELEASE=exit-handoff-test",
		"PB_SENTRY_LOGS_ENABLED=true", "PB_SENTRY_METRICS_ENABLED=true", "PB_SENTRY_TRACES_SAMPLE_RATE=0")
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("exit fixture failed: %s", output)
	}
	var result exitChildResult
	data, err := os.ReadFile(resultPath)
	if err != nil || json.Unmarshal(data, &result) != nil || result.Code != 0 {
		t.Fatalf("exit fixture result %q err=%v", data, err)
	}
	mu.Lock()
	defer mu.Unlock()
	return time.Duration(result.CloseNano), strings.Join(exported, "\n")
}

// requireOperationReports: what every command queues, the operation log and its two metrics.
func requireOperationReports(t *testing.T, where, bodies string) {
	t.Helper()
	for _, want := range []string{`"type":"event"`, "command_failed", `"type":"log"`, "paperboat.operation", `"type":"trace_metric"`, "paperboat.operation.count", "paperboat.operation.duration"} {
		if !strings.Contains(bodies, want) {
			t.Fatalf("%s did not receive %s", where, want)
		}
	}
}

func TestExitHandsReportsToTheDaemonAndDoesNotWaitForTheNetwork(t *testing.T) {
	daemon := &reportingDaemonFake{}
	closed, exported := runExitScenario(t, daemon)
	if closed > exitExporterDelay/2 {
		t.Fatalf("process cleanup took %v with a daemon taking the reports (exporter answers in %v)", closed, exitExporterDelay)
	}
	if exported != "" {
		t.Fatal("the process posted to the exporter itself")
	}
	requireOperationReports(t, "the daemon", daemon.received())
}

// Nothing is lost when the daemon is missing, refuses or is too slow: the process sends its reports itself.
func TestExitSendsReportsInProcessWhenNoDaemonTakesThem(t *testing.T) {
	for name, daemon := range map[string]*reportingDaemonFake{
		"no daemon":       nil,
		"daemon refuses":  {refuse: true},
		"daemon too slow": {delay: time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			closed, exported := runExitScenario(t, daemon)
			requireOperationReports(t, "the exporter", exported)
			if closed < exitExporterDelay {
				t.Fatalf("cleanup returned in %v, before the in-process send finished", closed)
			}
		})
	}
}

func TestExitHandOffChild(t *testing.T) {
	if os.Getenv("PB_EXIT_CHILD") != "1" {
		t.Skip("isolated subprocess fixture")
	}
	reporter := errorreport.FromEnvironment()
	if !reporter.Enabled() {
		t.Fatal("production reporter did not enable")
	}
	restore := errorreport.Install(reporter)
	defer restore()
	root := t.TempDir()
	ctx := withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.daemonPaths = func() (localapi.Paths, error) {
			return localapi.Paths{StateRoot: root, SocketPath: os.Getenv("PB_EXIT_SOCKET")}, nil
		}
		d.euid = func() int { return 1000 }
	})
	args := []string{"--no-customization", "version"}
	var stdout, stderr bytes.Buffer
	ctx, closeDiagnostics := openProcessDiagnostics(ctx, args, reporter, &stderr)
	// An error event is sent by the SDK at once, long before exit: it must be held for the hand-off too.
	reporter.CaptureFailure(ctx, "pb", "version", "command", "command_failed", errors.New("fixture failure"))
	code := runWithReporter(ctx, args, &stdout, &stderr, reporter)
	start := time.Now()
	closeDiagnostics()
	result, _ := json.Marshal(exitChildResult{Code: code, CloseNano: int(time.Since(start))})
	if err := os.WriteFile(os.Getenv("PB_EXIT_RESULT"), result, 0o600); err != nil {
		t.Fatal(err)
	}
}
