package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/puddle/v2"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	pbgithub "github.com/pinksaucepasta/paperboat/server/internal/github"
	"github.com/pinksaucepasta/paperboat/server/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
)

func TestNewRejectsInjectedCertificateRuntimeWhenManagedCertificatesAreDisabled(t *testing.T) {
	cfg := config.Default()
	cfg.Certificates.Enabled = false

	application, err := New(Options{Config: cfg, CertificateRuntime: &tunnelv1.CertificateRuntime{}})
	if application != nil {
		t.Fatal("application created with a certificate runtime while managed certificates are disabled")
	}
	if !errors.Is(err, tunnelv1.ErrCertificateRuntimeUnavailable) {
		t.Fatalf("error = %v, want %v", err, tunnelv1.ErrCertificateRuntimeUnavailable)
	}
}

func TestNewAllowsInjectedCertificateRuntimeWhenManagedCertificatesAreEnabled(t *testing.T) {
	cfg := config.Default()
	configureAppTestDatabase(t, &cfg)
	cfg.Certificates.Enabled = true
	runtime := &tunnelv1.CertificateRuntime{}

	application, err := New(Options{Config: cfg, CertificateRuntime: runtime})
	if err != nil {
		t.Fatalf("New rejected an injected runtime with managed certificates enabled: %v", err)
	}
	if application == nil || application.certificateRuntime != runtime {
		t.Fatal("injected certificate runtime was not transferred to the application")
	}
	if err := application.db.Close(); err != nil {
		t.Fatalf("close application database: %v", err)
	}
}

func TestCertificateRuntimePreservesSecretResolutionCancellation(t *testing.T) {
	cfg := config.Default()
	cfg.Certificates = config.Certificates{
		Enabled:                         true,
		DirectoryURL:                    "https://acme.example/directory",
		Issuer:                          "test-issuer",
		AccountKeyReference:             "secret://test/account",
		MasterKeyReference:              "secret://test/master",
		DNSProvider:                     "cloudflare",
		DNSZoneID:                       "zone-test",
		PublicDNSZoneID:                 "zone-test",
		DNSTokenReference:               "secret://test/dns",
		ChallengeZone:                   "challenge.example",
		CAAResolver:                     "127.0.0.1:53",
		DistributionCredentialReference: "secret://test/distribution",
		OwnerID:                         "owner-test",
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runtime, err := newCertificateRuntime(ctx, &db.DB{}, cfg)
	if runtime != nil {
		t.Fatal("runtime created without a distribution credential")
	}
	if !errors.Is(err, tunnelv1.ErrCertificateRuntimeUnavailable) || !errors.Is(err, context.Canceled) {
		t.Fatalf("certificate setup lost secret-resolution cancellation: %v", err)
	}
}

// F21-16: a worker that keeps failing is restarted; the server keeps running until it is stopped.
func TestRunKeepsRunningThroughAFailingWorker(t *testing.T) {
	failures := make(chan struct{}, 8)
	application := &App{
		cfg:               config.Config{HTTP: config.HTTPConfig{ShutdownTimeout: time.Second}},
		logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		server:            &http.Server{Addr: "127.0.0.1:0"},
		worker:            workers.NewSupervisor(func(context.Context) error { failures <- struct{}{}; return syscall.EIO }),
		telemetryHTTP:     &telemetry.HTTPObserver{},
		telemetryProducer: &telemetry.Producer{},
	}
	runCtx, cancelRun := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- application.Run(runCtx) }()
	for range 3 {
		select {
		case <-failures:
		case err := <-runDone:
			t.Fatalf("server stopped on a worker failure: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("failing worker was not restarted")
		}
	}
	cancelRun()
	if err := <-runDone; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("run = %v, want a clean stop", err)
	}
}

// F21-09: shutdown marks the server draining before HTTP stops, so a held wait is answered (the host
// waits again elsewhere) instead of being reset, and readiness reports not-ready from then on.
func TestShutdownAnswersHeldWaitBeforeHTTPStops(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	draining := new(atomic.Bool)
	held := make(chan struct{})
	application := &App{
		cfg:    config.Config{HTTP: config.HTTPConfig{ShutdownTimeout: 2 * time.Second}},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		server: &http.Server{Addr: address, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(held)
			for !draining.Load() {
				time.Sleep(time.Millisecond)
			}
			w.WriteHeader(http.StatusNoContent)
		})},
		draining:          draining,
		worker:            workers.NewSupervisor(),
		telemetryHTTP:     &telemetry.HTTPObserver{},
		telemetryProducer: &telemetry.Producer{},
	}
	runCtx, cancelRun := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- application.Run(runCtx) }()
	answer := make(chan error, 1)
	go func() {
		for {
			response, err := http.Get("http://" + address + "/v1/machine-events/wait")
			if err == nil {
				_ = response.Body.Close()
				if response.StatusCode != http.StatusNoContent {
					err = fmt.Errorf("status %d", response.StatusCode)
				}
				answer <- err
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	<-held
	cancelRun()
	if err := <-answer; err != nil {
		t.Fatalf("held wait was not answered: %v", err)
	}
	if err := (readinessChecker{draining: draining}).Ready(context.Background()); err == nil {
		t.Fatal("readiness reported ready while shutting down")
	}
	if err := <-runDone; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("run = %v", err)
	}
}

func TestRunDoesNotCloseWorkerDependenciesBeforeJoin(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	configureAppTestDatabase(t, &cfg)
	cfg.HTTP.Address = address
	cfg.HTTP.ShutdownTimeout = 20 * time.Millisecond
	application, err := New(Options{Config: cfg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	application.worker = workers.NewSupervisor(func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		<-release
		return nil
	})

	runCtx, cancelRun := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- application.Run(runCtx) }()
	<-started
	cancelRun()
	err = <-runDone
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("run error = %v, want worker join deadline", err)
	}
	acquireCtx, cancelAcquire := context.WithTimeout(context.Background(), 10*time.Millisecond)
	connection, acquireErr := application.db.Pool().Acquire(acquireCtx)
	cancelAcquire()
	if connection != nil {
		connection.Release()
	}
	if errors.Is(acquireErr, puddle.ErrClosedPool) {
		t.Fatal("database closed before worker joined")
	}

	close(release)
	if err := application.worker.Wait(context.Background()); err != nil {
		t.Fatalf("join released worker: %v", err)
	}
	if application.certificateRuntime != nil {
		_ = application.certificateRuntime.Close()
	}
	if err := application.db.Close(); err != nil {
		t.Fatalf("close retained database: %v", err)
	}
}

func TestRunDoesNotCloseHandlerDependenciesBeforeHTTPDrain(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	configureAppTestDatabase(t, &cfg)
	cfg.HTTP.Address = address
	cfg.HTTP.ShutdownTimeout = 20 * time.Millisecond
	application, err := New(Options{Config: cfg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	application.worker = workers.NewSupervisor(func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	handlerStarted := make(chan struct{})
	releaseHandler := make(chan struct{})
	application.server.Handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(handlerStarted)
		<-releaseHandler
	})

	runCtx, cancelRun := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- application.Run(runCtx) }()
	requestDone := make(chan struct{})
	go func() {
		defer close(requestDone)
		deadline := time.Now().Add(time.Second)
		for {
			response, requestErr := http.Get("http://" + address)
			if response != nil {
				_ = response.Body.Close()
			}
			if requestErr == nil || time.Now().After(deadline) {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	select {
	case <-handlerStarted:
	case <-time.After(time.Second):
		t.Fatal("HTTP handler did not start")
	}
	cancelRun()
	err = <-runDone
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("run error = %v, want HTTP drain deadline", err)
	}
	acquireCtx, cancelAcquire := context.WithTimeout(context.Background(), 10*time.Millisecond)
	connection, acquireErr := application.db.Pool().Acquire(acquireCtx)
	cancelAcquire()
	if connection != nil {
		connection.Release()
	}
	if errors.Is(acquireErr, puddle.ErrClosedPool) {
		t.Fatal("database closed before HTTP handler drained")
	}

	close(releaseHandler)
	<-requestDone
	_ = application.server.Close()
	if application.certificateRuntime != nil {
		_ = application.certificateRuntime.Close()
	}
	if err := application.db.Close(); err != nil {
		t.Fatalf("close retained database: %v", err)
	}
}

func TestNormalizeHelperIssuer(t *testing.T) {
	tests := map[string]string{
		"  https://paperboat.example///  ":              "https://paperboat.example",
		"HTTPS://PAPERBOAT.EXAMPLE:443/path/?ignored=1": "https://paperboat.example/path",
		"http://PAPERBOAT.EXAMPLE:80/":                  "http://paperboat.example",
	}
	for input, want := range tests {
		if got := normalizeHelperIssuer(input); got != want {
			t.Errorf("normalizeHelperIssuer(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestGitHubClientRequiresCredentials(t *testing.T) {
	cfg := config.Default()
	if _, ok := githubClient(cfg).(pbgithub.HTTPClient); !ok {
		t.Fatal("default development config did not use the HTTP GitHub client")
	}
	service := pbgithub.NewService(nil, nil, githubClient(cfg), cfg)
	if _, err := service.OAuthAuthorizeURL("state", "https://dashboard.example/callback"); !errors.Is(err, pbgithub.ErrClientNotConfigured) {
		t.Fatalf("unconfigured GitHub OAuth = %v", err)
	}
}

// App construction owns the shared quota policy and therefore requires its real
// database boundary. Lifecycle tests run on the approved isolated PostgreSQL DB.
func configureAppTestDatabase(t *testing.T, cfg *config.Config) {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL for application initialization")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	cfg.Database = config.Database{Driver: "postgres", DSN: dsn}
	store, err := db.Open(cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	// Which edition ran on the database last is another test's business.
	if _, err = store.SQL().Exec(`DELETE FROM paperboat.installation_edition`); err != nil {
		t.Fatal(err)
	}
}

// A rollout sends SIGUSR1 to the retired server: its workers stop (worker leadership passes to the new
// version) while the server keeps running for its held connections, and a later stop is clean (F21-04).
// Its per-process listeners (machine events, mint withdrawals) keep running: the waits it still holds
// must be woken by a change, not by the 5 s recheck. A held sign-in poll ends on the same signal as the event waits.
func TestDrainSignalStopsWorkersButKeepsServing(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	configureAppTestDatabase(t, &cfg)
	cfg.Secrets.EncryptionKey, cfg.Secrets.SessionKeys = "drain-test-encryption-key", []string{"drain-test-session-key"}
	cfg.HTTP.Address = address
	application, err := New(Options{Config: cfg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	started, stopped := make(chan struct{}), make(chan struct{})
	application.worker = workers.NewSupervisor(func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		close(stopped)
		return ctx.Err()
	})
	listening, listenerStopped := make(chan struct{}), make(chan struct{})
	application.listeners = workers.NewSupervisor(func(ctx context.Context) error {
		close(listening)
		<-ctx.Done()
		close(listenerStopped)
		return ctx.Err()
	})
	runCtx, cancelRun := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- application.Run(runCtx) }()
	<-started
	<-listening
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) { // the workers start before the port opens
		conn, err := net.Dial("tcp", address)
		if err == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	signIn := func(path string, body map[string]any) (int, []byte) {
		raw, _ := json.Marshal(body)
		response, err := http.Post("http://"+address+path, "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Error(err)
			return 0, nil
		}
		defer response.Body.Close()
		answer, _ := io.ReadAll(response.Body)
		return response.StatusCode, answer
	}
	status, answer := signIn("/v1/auth/device/authorize", map[string]any{"client_id": cfg.CLIAuth.ClientID, "client_label": "drain", "device_type": "desktop", "os": "linux", "scopes": cfg.CLIAuth.AllowedScopes})
	var grant struct {
		Data struct {
			DeviceCode string `json:"device_code"`
		} `json:"data"`
	}
	if err := json.Unmarshal(answer, &grant); err != nil || status != http.StatusOK {
		t.Fatalf("sign-in status=%d err=%v", status, err)
	}
	heldPoll := make(chan string, 1)
	go func() {
		status, answer := signIn("/v1/auth/device/token", map[string]any{"client_id": cfg.CLIAuth.ClientID, "device_code": grant.Data.DeviceCode, "wait_seconds": 10})
		if status != http.StatusBadRequest || !bytes.Contains(answer, []byte("authorization_pending")) {
			heldPoll <- "status " + strconv.Itoa(status)
			return
		}
		heldPoll <- ""
	}()
	select {
	case <-heldPoll:
		t.Fatal("the sign-in poll was not held")
	case <-time.After(time.Second):
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	select {
	case failure := <-heldPoll:
		if failure != "" {
			t.Fatalf("held sign-in poll on drain: %s, want authorization_pending", failure)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("drain signal left a held sign-in poll on the retired server")
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("drain signal did not stop the workers")
	}
	if !application.machineEvents.Draining() {
		t.Fatal("drain signal left held machine event waits unanswered: hosts stay on the retired server")
	}
	select {
	case err := <-runDone:
		t.Fatalf("server stopped on drain: %v", err)
	case <-listenerStopped:
		t.Fatal("drain stopped the per-process listeners")
	case <-time.After(200 * time.Millisecond):
	}
	cancelRun()
	if err := <-runDone; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("run after drain = %v", err)
	}
	select {
	case <-listenerStopped:
	default:
		t.Fatal("stop did not join the per-process listeners")
	}
}

// A request in flight when shutdown starts finishes with its answer, and shutdown does not cancel its context:
// a draining server must never be what cuts an admitted request (2026-11-12: a 503 context_canceled on the old
// server during a swap was a client hang-up, not the drain, and this pins the drain half).
func TestRequestInFlightAtShutdownCompletesWithItsAnswer(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	configureAppTestDatabase(t, &cfg)
	cfg.HTTP.Address = address
	cfg.HTTP.ShutdownTimeout = 5 * time.Second
	application, err := New(Options{Config: cfg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	application.worker = workers.NewSupervisor(func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	handlerStarted, releaseHandler := make(chan struct{}), make(chan struct{})
	contextErr := make(chan error, 1)
	application.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(handlerStarted)
		<-releaseHandler
		contextErr <- r.Context().Err()
		w.WriteHeader(http.StatusOK)
	})
	runCtx, cancelRun := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- application.Run(runCtx) }()
	status := make(chan int, 1)
	go func() {
		deadline := time.Now().Add(2 * time.Second)
		for {
			response, requestErr := http.Get("http://" + address)
			if requestErr == nil {
				_ = response.Body.Close()
				status <- response.StatusCode
				return
			}
			if time.Now().After(deadline) {
				status <- 0
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	select {
	case <-handlerStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("HTTP handler did not start")
	}
	cancelRun()
	time.Sleep(100 * time.Millisecond) // shutdown is under way while the handler is held
	close(releaseHandler)
	if err := <-contextErr; err != nil {
		t.Fatalf("shutdown cancelled the in-flight request's context: %v", err)
	}
	if got := <-status; got != http.StatusOK {
		t.Fatalf("the in-flight request got %d, want 200", got)
	}
	if err := <-runDone; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("run error = %v", err)
	}
}

func TestOnlyAServerWithoutPlansTakesTheLogDays(t *testing.T) {
	cfg := config.Default()
	cfg.Business.AuditLog = 60 * 24 * time.Hour
	_, err := New(Options{Config: cfg, Edition: Edition{Parts: func(Core) (Parts, error) { return Parts{}, nil }}})
	if err == nil || !strings.Contains(err.Error(), "PAPERBOAT_AUDIT_LOG_DAYS") {
		t.Fatalf("a server with plans starts with the log days set: %v", err)
	}
}
