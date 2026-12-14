//go:build darwin || linux

package availability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

type tokenStub struct{}

func (tokenStub) Token(context.Context) (string, error) { return "identity", nil }

type proofStub struct{ body []byte }

func (p *proofStub) Proof(_ context.Context, operationID, method, path string, body []byte) ([]byte, error) {
	if operationID != "operation" || method != http.MethodPost || path != "/v1/helper-runtime-policies/resolve" {
		return nil, errors.New("wrong proof binding")
	}
	p.body = append([]byte(nil), body...)
	return []byte("proof"), nil
}

func TestResolverUsesExactProofAndStrictResponse(t *testing.T) {
	proofs := &proofStub{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer identity" || r.Header.Get("X-Paperboat-Machine-Proof") == "" {
			t.Error("missing helper authentication")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": Resolution{Schema: PolicySchemaV1, UserMachineID: "um_1", Mode: "keep_awake", Version: 0}})
	}))
	defer server.Close()
	client := server.Client()
	client.Timeout = time.Second
	resolver, err := NewResolver(server.URL+"/v1/helper-runtime-policies/resolve", tokenStub{}, proofs, func() (string, error) { return "operation", nil }, client)
	if err != nil {
		t.Fatal(err)
	}
	result, err := resolver.Resolve(context.Background())
	if err != nil || result.Version != 0 || result.Mode != "keep_awake" {
		t.Fatalf("resolution=%+v err=%v", result, err)
	}
	if !bytes.Equal(proofs.body, []byte("{}")) {
		t.Fatalf("proof body=%q", proofs.body)
	}
}

// A server field added later must not break machines (AGENTS.md: clients ignore unknown response fields), while
// the schema and required values are still checked.
func TestResolverIgnoresUnknownResponseFields(t *testing.T) {
	for _, test := range []struct {
		name, body string
		wantErr    bool
	}{
		{name: "extra fields", body: `{"data":{"schema":"` + PolicySchemaV1 + `","machine_id":"um_1","mode":"keep_awake","version":3,"added_later":true},"added_top":1}`},
		{name: "wrong schema", body: `{"data":{"schema":"other","machine_id":"um_1","mode":"keep_awake","version":3,"added_later":true}}`, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()
			client := server.Client()
			client.Timeout = time.Second
			resolver, err := NewResolver(server.URL+"/v1/helper-runtime-policies/resolve", tokenStub{}, &proofStub{}, func() (string, error) { return "operation", nil }, client)
			if err != nil {
				t.Fatal(err)
			}
			result, err := resolver.Resolve(context.Background())
			if (err != nil) != test.wantErr || (err == nil && (result.Version != 3 || result.UserMachineID != "um_1")) {
				t.Fatalf("resolution=%+v err=%v wantErr=%v", result, err, test.wantErr)
			}
		})
	}
}

func TestResolverPreservesTypedSafeStatusAndDecodeCauses(t *testing.T) {
	for _, test := range []struct {
		name        string
		status      int
		body        string
		wantStatus  int
		wantInvalid bool
	}{
		{name: "upstream status", status: http.StatusServiceUnavailable, body: "private-response-value", wantStatus: http.StatusServiceUnavailable},
		{name: "malformed response", status: http.StatusOK, body: `{"data":{"schema":"private-response-value`, wantInvalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()
			client := server.Client()
			client.Timeout = time.Second
			resolver, err := NewResolver(server.URL+"/v1/helper-runtime-policies/resolve", tokenStub{}, &proofStub{}, func() (string, error) { return "operation", nil }, client)
			if err != nil {
				t.Fatal(err)
			}
			_, err = resolver.Resolve(context.Background())
			if err == nil || strings.Contains(err.Error(), "private-response-value") {
				t.Fatalf("unsafe or missing resolver error: %v", err)
			}
			var diagnostic interface {
				DiagnosticStage() string
				DiagnosticCode() string
				DiagnosticStatus() int
			}
			if !errors.As(err, &diagnostic) || diagnostic.DiagnosticStage() != controlRequestStage || diagnostic.DiagnosticCode() != controlRequestCode || diagnostic.DiagnosticStatus() != test.wantStatus {
				t.Fatalf("diagnostic classification=%v", err)
			}
			if test.wantInvalid && !errors.Is(err, ErrInvalid) {
				t.Fatalf("malformed response lost invalid-contract sentinel: %v", err)
			}
			if test.wantInvalid {
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("malformed response lost decode cause: %v", err)
				}
			}
		})
	}
}

type panicUnwrapCause struct{}

func (panicUnwrapCause) Error() string { return "private identity failure" }
func (panicUnwrapCause) Unwrap() error { panic("broken cause chain") }

func TestResolverDoesNotPanicWhenCauseUnwrapPanics(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("unexpected request")
	}))
	defer server.Close()
	client := server.Client()
	client.Timeout = time.Second
	resolver, err := NewResolver(server.URL+"/v1/helper-runtime-policies/resolve", tokenStub{}, &proofStub{}, func() (string, error) {
		return "", panicUnwrapCause{}
	}, client)
	if err != nil {
		t.Fatal(err)
	}
	_, err = resolver.Resolve(context.Background())
	if err == nil || err.Error() != "availability policy request failed" || strings.Contains(err.Error(), "private identity failure") {
		t.Fatalf("unsafe or missing resolver failure: %v", err)
	}
	var cause panicUnwrapCause
	if !errors.As(err, &cause) {
		t.Fatalf("resolver failure lost original cause: %T", err)
	}
	var diagnostic interface {
		DiagnosticStage() string
		DiagnosticCode() string
		DiagnosticStatus() int
	}
	if !errors.As(err, &diagnostic) || diagnostic.DiagnosticStage() != controlRequestStage || diagnostic.DiagnosticCode() != controlRequestCode || diagnostic.DiagnosticStatus() != 0 {
		t.Fatalf("resolver failure classification=%v", err)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type closeFailureBody struct {
	*strings.Reader
	err error
}

func (b closeFailureBody) Close() error { return b.err }

type readFailureBody struct {
	sent bool
	err  error
}

func (b *readFailureBody) Read(buffer []byte) (int, error) {
	if b.sent {
		return 0, b.err
	}
	b.sent = true
	return copy(buffer, "private response prefix"), nil
}

func (*readFailureBody) Close() error { return nil }

func TestResolverPreservesResponseCloseFailure(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	closeErr := errors.New("private response body close failure")
	body := `{"data":{"schema":"paperboat.availability-policy/v1","machine_id":"um_1","mode":"keep_awake","version":3}}`
	client := server.Client()
	client.Timeout = time.Second
	client.Transport = roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       closeFailureBody{Reader: strings.NewReader(body), err: closeErr},
			Request:    request,
		}, nil
	})
	resolver, err := NewResolver(server.URL+"/v1/helper-runtime-policies/resolve", tokenStub{}, &proofStub{}, func() (string, error) {
		return "operation", nil
	}, client)
	if err != nil {
		t.Fatal(err)
	}
	resolution, err := resolver.Resolve(context.Background())
	if !errors.Is(err, closeErr) || resolution != (Resolution{}) {
		t.Fatalf("close failure was discarded or accepted: resolution=%+v err=%v", resolution, err)
	}
	if strings.Contains(err.Error(), closeErr.Error()) {
		t.Fatalf("private close detail escaped: %v", err)
	}
}

func TestResolverPreservesStatusWhenBoundedDrainFails(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	readErr := errors.New("private response transport path")
	client := server.Client()
	client.Timeout = time.Second
	client.Transport = roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Header:     make(http.Header),
			Body:       &readFailureBody{err: readErr},
			Request:    request,
		}, nil
	})
	resolver, err := NewResolver(server.URL+"/v1/helper-runtime-policies/resolve", tokenStub{}, &proofStub{}, func() (string, error) {
		return "operation", nil
	}, client)
	if err != nil {
		t.Fatal(err)
	}
	_, err = resolver.Resolve(context.Background())
	if !errors.Is(err, readErr) || strings.Contains(err.Error(), readErr.Error()) {
		t.Fatalf("bounded drain cause was lost or exposed: %v", err)
	}
	var diagnostic interface{ DiagnosticStatus() int }
	if !errors.As(err, &diagnostic) || diagnostic.DiagnosticStatus() != http.StatusServiceUnavailable {
		t.Fatalf("HTTP status classification was lost: %v", err)
	}
}

// The host child hands the policy to paperboatd as OpKeepAwake; a refusal or an unreachable service is a local
// failure, never an applied observation.
func TestHostClientSendsTheKeepAwakeOp(t *testing.T) {
	var got adminapi.Request
	var refusal *adminapi.Response
	saved := callAdmin
	t.Cleanup(func() { callAdmin = saved })
	callAdmin = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		got = request
		if refusal != nil {
			return *refusal, nil
		}
		return keepAwakeAnswer(request, nil), nil
	}
	client, err := NewHostClient("", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	observation, err := client.Apply(context.Background(), Resolution{Schema: PolicySchemaV1, UserMachineID: "um_1", Mode: "keep_awake", Version: 0})
	if err != nil || observation.Version != 0 || observation.Mode != "keep_awake" || observation.Status != "applied" {
		t.Fatalf("observation=%+v err=%v", observation, err)
	}
	var args adminapi.KeepAwakeArgs
	if got.Op != adminapi.OpKeepAwake || json.Unmarshal(got.Args, &args) != nil || !args.On {
		t.Fatalf("request = %+v (%+v)", got, args)
	}
	if _, err := client.Apply(context.Background(), Resolution{Schema: PolicySchemaV1, UserMachineID: "um_1", Mode: "allow_sleep", Version: 1}); err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal(got.Args, &args) != nil || args.On {
		t.Fatalf("allow_sleep sent %+v", args)
	}
	refusal = &adminapi.Response{Code: "unavailable", Error: "unavailable: the service does not run as root"}
	if _, err := client.Apply(context.Background(), Resolution{Schema: PolicySchemaV1, UserMachineID: "um_1", Mode: "keep_awake", Version: 2}); err == nil {
		t.Fatal("a refusal was reported as applied")
	}
	callAdmin = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		return adminapi.Response{}, adminapi.ErrUnavailable
	}
	if _, err := client.Apply(context.Background(), Resolution{Schema: PolicySchemaV1, UserMachineID: "um_1", Mode: "keep_awake", Version: 2}); !errors.Is(err, adminapi.ErrUnavailable) {
		t.Fatalf("unreachable service: %v", err)
	}
}

// keepAwakeAnswer is paperboatd's OpKeepAwake answer for request, changed by change.
func keepAwakeAnswer(request adminapi.Request, change func(*adminapi.Observation)) adminapi.Response {
	var args adminapi.KeepAwakeArgs
	_ = json.Unmarshal(request.Args, &args)
	seen := adminapi.Observation{On: args.On, Version: args.Version, Status: "applied", ObservedAt: time.Now(), HostServiceVersion: "2026.1.1", UpdateHealth: "unknown"}
	if change != nil {
		change(&seen)
	}
	result, _ := json.Marshal(seen)
	return adminapi.Response{OK: true, Result: result}
}

// What paperboatd observed is the observation: an error status, its own version and its rollbacks come through as
// they are, and an answer about another policy or a malformed one is refused.
func TestHostClientReturnsPaperboatdsObservation(t *testing.T) {
	var change func(*adminapi.Observation)
	saved := callAdmin
	t.Cleanup(func() { callAdmin = saved })
	callAdmin = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		return keepAwakeAnswer(request, change), nil
	}
	client, err := NewHostClient("", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	policy := Resolution{Schema: PolicySchemaV1, UserMachineID: "um_1", Mode: "keep_awake", Version: 7}
	change = func(o *adminapi.Observation) {
		o.Status, o.ErrorCode, o.HostServiceVersion, o.UpdateRollbacks, o.UpdateHealth = "error", "availability_apply_failed", "2026.2.2", 3, "recovery_required"
	}
	got, err := client.Apply(context.Background(), policy)
	if err != nil || got.Status != "error" || got.ErrorCode != "availability_apply_failed" || got.HostServiceVersion != "2026.2.2" ||
		got.UpdateRollbacks != 3 || got.UpdateHealth != "recovery_required" || got.Version != 7 || got.Mode != "keep_awake" {
		t.Fatalf("observation = %+v, %v", got, err)
	}
	for name, bad := range map[string]func(*adminapi.Observation){
		"another version":    func(o *adminapi.Observation) { o.Version = 8 },
		"another mode":       func(o *adminapi.Observation) { o.On = false },
		"error with no code": func(o *adminapi.Observation) { o.Status = "error" },
		"unknown status":     func(o *adminapi.Observation) { o.Status = "pending" },
		"unknown health":     func(o *adminapi.Observation) { o.UpdateHealth = "great" },
		"no version":         func(o *adminapi.Observation) { o.HostServiceVersion = "" },
		"no time":            func(o *adminapi.Observation) { o.ObservedAt = time.Time{} },
	} {
		change = bad
		if _, err := client.Apply(context.Background(), policy); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

type flakyResolver struct {
	mu    sync.Mutex
	calls int
}

func (r *flakyResolver) Resolve(context.Context) (Resolution, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.calls == 1 {
		return Resolution{}, errors.New("offline")
	}
	return Resolution{Schema: PolicySchemaV1, UserMachineID: "um_1", Mode: "keep_awake", Version: 2}, nil
}

type hostStub struct{ applied chan Resolution }

func (h hostStub) Apply(_ context.Context, resolution Resolution) (Observation, error) {
	h.applied <- resolution
	return Observation{Schema: PolicySchemaV1, Mode: resolution.Mode, Version: resolution.Version, Status: "applied", ObservedAt: time.Now().UTC(), HostServiceVersion: "test", HostServiceScope: "system", UpdateHealth: "healthy"}, nil
}

type immediateResolver struct{}

func (immediateResolver) Resolve(context.Context) (Resolution, error) {
	return Resolution{Schema: PolicySchemaV1, UserMachineID: "um_1", Mode: "keep_awake", Version: 3}, nil
}

func TestServicePublishesInitialObservationBeforeStartReturns(t *testing.T) {
	host := hostStub{applied: make(chan Resolution, 2)}
	service, err := NewService(immediateResolver{}, host, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	observation := service.Observation()
	if observation == nil || observation.Version != 3 || observation.Status != "applied" {
		t.Fatalf("initial observation=%+v", observation)
	}
	cancel()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Second)
	defer shutdownCancel()
	if err := service.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}
}

func TestServiceStartsOfflineAndEventuallyPublishesObservation(t *testing.T) {
	resolver := &flakyResolver{}
	host := hostStub{applied: make(chan Resolution, 1)}
	service, err := NewService(resolver, host, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := service.Start(ctx); err != nil {
		t.Fatalf("offline start: %v", err)
	}
	select {
	case policy := <-host.applied:
		if policy.Version != 2 {
			t.Fatalf("policy=%+v", policy)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("policy was not retried")
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if observation := service.Observation(); observation != nil {
			if observation.Version != 2 {
				t.Fatalf("observation=%+v", observation)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("observation=%+v", service.Observation())
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Second)
	defer shutdownCancel()
	if err := service.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}
}

func TestServiceRejectsAlreadyCanceledStart(t *testing.T) {
	service, err := NewService(immediateResolver{}, hostStub{applied: make(chan Resolution, 1)}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := service.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled start error=%v", err)
	}
	if observation := service.Observation(); observation != nil {
		t.Fatalf("canceled start installed work: %+v", observation)
	}
}

type blockingSecondResolver struct {
	mu      sync.Mutex
	calls   int
	started chan struct{}
	release chan struct{}
}

func (r *blockingSecondResolver) Resolve(context.Context) (Resolution, error) {
	r.mu.Lock()
	r.calls++
	call := r.calls
	r.mu.Unlock()
	if call == 2 {
		close(r.started)
		<-r.release
	}
	return Resolution{Schema: PolicySchemaV1, UserMachineID: "um_1", Mode: "keep_awake", Version: int64(call)}, nil
}

func TestServiceShutdownTimeoutCanBeWaitedAndRestarted(t *testing.T) {
	resolver := &blockingSecondResolver{started: make(chan struct{}), release: make(chan struct{})}
	service, err := NewService(resolver, hostStub{applied: make(chan Resolution, 4)}, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		select {
		case <-resolver.release:
		default:
			close(resolver.release)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = service.Shutdown(ctx)
	}()
	if err := service.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-resolver.started:
	case <-time.After(time.Second):
		t.Fatal("background reconciliation did not reach its blocked request")
	}
	shortCtx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	err = service.Shutdown(shortCtx)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown with blocked request error=%v", err)
	}
	if err := service.Start(context.Background()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("start overlapped an unfinished shutdown: %v", err)
	}
	close(resolver.release)
	waitCtx, waitCancel := context.WithTimeout(context.Background(), time.Second)
	if err := service.Shutdown(waitCtx); err != nil {
		waitCancel()
		t.Fatalf("waiting for canceled reconciliation: %v", err)
	}
	waitCancel()
	if err := service.Start(context.Background()); err != nil {
		t.Fatalf("restart after shutdown completed: %v", err)
	}
	stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
	defer stopCancel()
	if err := service.Shutdown(stopCtx); err != nil {
		t.Fatalf("shutdown after restart: %v", err)
	}
}

func TestServiceObservesLocalGatewayOutageOnceAndRecovers(t *testing.T) {
	type observedFault struct {
		ctx   context.Context
		fault errorreport.Fault
	}
	var mu sync.Mutex
	var faults []observedFault
	restoreObserver := errorreport.InstallFaultObserver(func(ctx context.Context, fault errorreport.Fault) {
		mu.Lock()
		faults = append(faults, observedFault{ctx: ctx, fault: fault})
		mu.Unlock()
	})
	defer restoreObserver()

	// paperboatd's admin socket is missing at first (the dial fails as a missing socket would), then answers.
	var reachable atomic.Bool
	served := make(chan struct{}, 1)
	saved := callAdmin
	t.Cleanup(func() { callAdmin = saved })
	callAdmin = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		if !reachable.Load() {
			return adminapi.Response{}, &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.ENOENT)}
		}
		if request.Op == adminapi.OpKeepAwake {
			select {
			case served <- struct{}{}:
			default:
			}
		}
		return keepAwakeAnswer(request, nil), nil
	}
	host, err := NewHostClient("", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewService(immediateResolver{}, host, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	reference := supportref.New()
	ctx, cancel := context.WithCancel(supportref.WithContext(context.Background(), reference))
	defer cancel()
	if err := service.Start(ctx); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(time.Second)
	for {
		mu.Lock()
		observed := len(faults) > 0
		mu.Unlock()
		if observed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("local gateway outage was not observed")
		}
		time.Sleep(time.Millisecond)
	}
	reachable.Store(true)
	serveDone := served

	deadline = time.Now().Add(4 * time.Second)
	for {
		if observation := service.Observation(); observation != nil {
			if observation.Version != 3 || observation.Status != "applied" {
				t.Fatalf("recovered availability observation=%+v", observation)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("availability did not recover after local gateway returned")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-serveDone:
	case <-time.After(time.Second):
		t.Fatal("host service did not complete the recovery request")
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Second)
	defer shutdownCancel()
	if err := service.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(faults) != 1 {
		t.Fatalf("repeated local outage observations=%d, want one", len(faults))
	}
	fault := faults[0].fault
	if fault.Stage != localGatewayStage || fault.Code != localGatewayCode || fault.Cause != "not_found" || fault.SupportReference != reference || supportref.FromContext(faults[0].ctx) != reference {
		t.Fatalf("local gateway fault=%+v", fault)
	}
}

func TestServiceDoesNotDuplicateOwnedControlAttempt(t *testing.T) {
	type observedFault struct {
		fault errorreport.Fault
	}
	var mu sync.Mutex
	var faults []observedFault
	restoreObserver := errorreport.InstallFaultObserver(func(_ context.Context, fault errorreport.Fault) {
		mu.Lock()
		faults = append(faults, observedFault{fault: fault})
		mu.Unlock()
	})
	defer restoreObserver()

	var requests int
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		if requests == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("private-response-value"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": Resolution{Schema: PolicySchemaV1, UserMachineID: "um_1", Mode: "keep_awake", Version: 3}})
	}))
	defer server.Close()
	client := server.Client()
	client.Timeout = time.Second
	client.Transport = errorreport.TransportOperation(client.Transport, server.URL, "runtime_observation")
	resolver, err := NewResolver(server.URL+"/v1/helper-runtime-policies/resolve", tokenStub{}, &proofStub{}, func() (string, error) { return "operation", nil }, client)
	if err != nil {
		t.Fatal(err)
	}
	host := hostStub{applied: make(chan Resolution, 1)}
	service, err := NewService(resolver, host, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-host.applied:
	case <-time.After(time.Second):
		t.Fatal("control request did not recover")
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Second)
	defer shutdownCancel()
	if err := service.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(faults) != 1 {
		t.Fatalf("owned control attempt was reported %d times, want once", len(faults))
	}
	fault := faults[0].fault
	if fault.Stage != controlRequestStage || fault.Code != controlRequestCode || fault.HTTPStatus != http.StatusServiceUnavailable {
		t.Fatalf("owned control attempt fault=%+v", fault)
	}
	if strings.Contains(faults[0].fault.Cause, "private-response-value") {
		t.Fatalf("response body escaped in fault: %+v", fault)
	}
}

type countingResolver struct{ calls atomic.Int64 }

func (r *countingResolver) Resolve(context.Context) (Resolution, error) {
	r.calls.Add(1)
	return Resolution{Schema: PolicySchemaV1, UserMachineID: "um_1", Mode: "keep_awake", Version: 3}, nil
}

type policyEvents struct {
	changed chan struct{}
	healthy atomic.Bool
}

func (e *policyEvents) Changed() <-chan struct{} { return e.changed }
func (e *policyEvents) Healthy() bool            { return e.healthy.Load() }

// PR-03: while policy changes are delivered, the host applies locally every interval but asks the
// server only at start and on a change; when delivery is down it asks every interval again.
func TestServiceAsksForPolicyOnlyOnChangeWhileEventsAreHealthy(t *testing.T) {
	resolver := &countingResolver{}
	host := hostStub{applied: make(chan Resolution, 64)}
	events := &policyEvents{changed: make(chan struct{}, 1)}
	events.healthy.Store(true)
	service, err := NewService(resolver, host, 5*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	service.WatchPolicy(events)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		<-host.applied
	}
	if calls := resolver.calls.Load(); calls != 1 {
		t.Fatalf("idle host asked for its policy %d times, want once at start", calls)
	}
	events.changed <- struct{}{}
	deadline := time.Now().Add(5 * time.Second)
	for resolver.calls.Load() < 2 && time.Now().Before(deadline) {
		<-host.applied
	}
	if calls := resolver.calls.Load(); calls != 2 {
		t.Fatalf("policy change: %d requests, want 2", calls)
	}
	events.healthy.Store(false)
	for resolver.calls.Load() < 5 && time.Now().Before(deadline) {
		<-host.applied
	}
	if calls := resolver.calls.Load(); calls < 5 {
		t.Fatalf("with event delivery down the host stopped polling: %d requests", calls)
	}
	cancel()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Second)
	defer shutdownCancel()
	if err := service.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}
}
