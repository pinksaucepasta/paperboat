package privatetunnelproxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

type accessConfiguratorStub struct {
	mu          sync.Mutex
	calls       []string
	recoverErr  error
	installErr  error
	removeErr   error
	refreshErr  error
	refreshHook func(context.Context, string) error
}

func (s *accessConfiguratorStub) Recover(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, "recover")
	return s.recoverErr
}

func (s *accessConfiguratorStub) Install(_ context.Context, pacURL string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, "install:"+pacURL)
	return s.installErr
}

func (s *accessConfiguratorStub) Refresh(ctx context.Context, pacURL string) error {
	s.mu.Lock()
	s.calls = append(s.calls, "refresh:"+pacURL)
	hook, err := s.refreshHook, s.refreshErr
	s.mu.Unlock()
	if hook != nil {
		return hook(ctx, pacURL)
	}
	return err
}

func (s *accessConfiguratorStub) Remove(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, "remove")
	return s.removeErr
}

func (s *accessConfiguratorStub) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

func TestAccessServiceOwnsPACAndProxyLifecycle(t *testing.T) {
	configurator := &accessConfiguratorStub{}
	source := &accessTestSource{routes: []AccessRoute{{Hostname: "private.example.test"}}}
	service, err := NewAccessService(AccessServiceConfig{Proxy: AccessProxyConfig{Source: source}, Configurator: configurator, PollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	pacURL, ok := service.PACURL()
	if !ok || pacURL == "" {
		t.Fatalf("PAC URL = %q, %v", pacURL, ok)
	}
	if got := configurator.snapshot(); len(got) != 2 || got[0] != "recover" || got[1] != "install:"+pacURL {
		t.Fatalf("startup calls = %v", got)
	}
	if err := service.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := configurator.snapshot(); !reflect.DeepEqual(got, []string{"recover", "install:" + pacURL, "remove"}) {
		t.Fatalf("lifecycle calls = %v", got)
	}
	if _, ok := service.PACURL(); ok {
		t.Fatal("PAC remained published after shutdown")
	}
}

func TestAccessServiceFailsClosedBeforePublishingPAC(t *testing.T) {
	recoverFailure := errors.New("recover failed")
	configurator := &accessConfiguratorStub{recoverErr: recoverFailure}
	service, err := NewAccessService(AccessServiceConfig{
		Proxy: AccessProxyConfig{Source: &accessTestSource{routes: []AccessRoute{{Hostname: "private.example.test"}}}}, Configurator: configurator,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(context.Background()); !errors.Is(err, recoverFailure) {
		t.Fatalf("start error = %v", err)
	}
	if got := configurator.snapshot(); !reflect.DeepEqual(got, []string{"recover"}) {
		t.Fatalf("calls = %v", got)
	}
	if _, ok := service.PACURL(); ok {
		t.Fatal("PAC published after failed recovery")
	}
}

func TestAccessServiceClosesListenerWhenPACInstallFails(t *testing.T) {
	installFailure := errors.New("install failed")
	configurator := &accessConfiguratorStub{installErr: installFailure}
	service, err := NewAccessService(AccessServiceConfig{
		Proxy: AccessProxyConfig{Source: &accessTestSource{routes: []AccessRoute{{Hostname: "private.example.test"}}}}, Configurator: configurator,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(context.Background()); !errors.Is(err, installFailure) {
		t.Fatalf("start error = %v", err)
	}
	if _, ok := service.PACURL(); ok {
		t.Fatal("PAC published after failed install")
	}
	if got := configurator.snapshot(); len(got) != 2 || got[0] != "recover" || got[1] == "" {
		t.Fatalf("calls = %v", got)
	}
}

func TestAccessServiceDiscoversNewHostWithoutRestart(t *testing.T) {
	configurator := &accessConfiguratorStub{}
	source := &accessTestSource{routes: []AccessRoute{{Hostname: "first.example.test"}}}
	service, err := NewAccessService(AccessServiceConfig{Proxy: AccessProxyConfig{Source: source}, Configurator: configurator, PollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer service.Shutdown(context.Background())
	initial, _ := service.PACURL()
	source.mu.Lock()
	source.routes = append(source.routes, AccessRoute{Hostname: "second.example.test"})
	source.mu.Unlock()
	deadline := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(deadline) {
		current, _ := service.PACURL()
		if current != initial {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("new private host did not automatically revise the installed PAC URL")
}

func waitServiceCondition(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("private access condition did not converge")
}

func readServicePAC(t *testing.T, url string) string {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	response, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("PAC status=%d err=%v", response.StatusCode, err)
	}
	return string(body)
}

func TestAccessServiceRefreshFailureRetainsUsablePACAndRetries(t *testing.T) {
	faults := make(chan errorreport.Fault, 4)
	restore := errorreport.InstallFaultObserver(func(_ context.Context, fault errorreport.Fault) { faults <- fault })
	defer restore()
	reference := supportref.New()
	recorder := diagnostics.NewMemoryRecorder()
	runCtx := diagnostics.WithRecorder(supportref.WithContext(t.Context(), reference), recorder)
	configurator := &accessConfiguratorStub{refreshErr: syscall.EIO}
	source := &accessTestSource{routes: []AccessRoute{{Hostname: "first.example.test"}}}
	service, err := NewAccessService(AccessServiceConfig{Proxy: AccessProxyConfig{Source: source}, Configurator: configurator, PollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	defer service.Shutdown(context.Background())
	first, _ := service.PACURL()
	source.mu.Lock()
	source.routes = append(source.routes, AccessRoute{Hostname: "second.example.test"})
	source.mu.Unlock()
	waitServiceCondition(t, func() bool { return len(configurator.snapshot()) >= 5 })
	select {
	case fault := <-faults:
		if fault.SupportReference != reference || fault.Errno != int(syscall.EIO) {
			t.Fatal("proxy attempt lost cause/reference")
		}
	case <-time.After(time.Second):
		t.Fatal("consumed proxy attempt was not observed")
	}
	select {
	case <-faults:
		t.Fatal("repeated retry duplicated observation")
	default:
	}
	current, _ := service.PACURL()
	if current != first {
		t.Fatal("failed refresh replaced installed PAC")
	}
	if body := readServicePAC(t, first); !strings.Contains(body, "first.example.test") || strings.Contains(body, "second.example.test") {
		t.Fatal("installed revision changed")
	}
	candidate := strings.TrimPrefix(configurator.snapshot()[2], "refresh:")
	if body := readServicePAC(t, candidate); !strings.Contains(body, "second.example.test") {
		t.Fatal("candidate body unavailable for partial apply")
	}
	configurator.mu.Lock()
	configurator.refreshErr = nil
	configurator.mu.Unlock()
	waitServiceCondition(t, func() bool { current, _ := service.PACURL(); return current == candidate })
	if body := readServicePAC(t, candidate); !strings.Contains(body, "second.example.test") {
		t.Fatal("new host missing from live PAC")
	}
	waitServiceCondition(t, func() bool { return len(recorder.Recent()) == 1 })
	recovered := recorder.Recent()[0]
	if recovered.Code != "recovered" || recovered.SupportReference != reference {
		t.Fatal("proxy recovery lost reference")
	}
}

func TestAccessServiceUnchangedHostSetDoesNotRefresh(t *testing.T) {
	configurator := &accessConfiguratorStub{}
	source := &accessTestSource{routes: []AccessRoute{{Hostname: "second.example.test"}, {Hostname: "first.example.test"}}}
	service, err := NewAccessService(AccessServiceConfig{Proxy: AccessProxyConfig{Source: source}, Configurator: configurator, PollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer service.Shutdown(context.Background())
	first, _ := service.PACURL()
	source.mu.Lock()
	source.routes[0], source.routes[1] = source.routes[1], source.routes[0]
	source.mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	current, _ := service.PACURL()
	if current != first || len(configurator.snapshot()) != 2 {
		t.Fatalf("unchanged hosts churned settings: %v", configurator.snapshot())
	}
}

func TestAccessServiceShutdownCancelsAndJoinsRefresh(t *testing.T) {
	entered, exited := make(chan struct{}), make(chan struct{})
	configurator := &accessConfiguratorStub{refreshHook: func(ctx context.Context, _ string) error {
		close(entered)
		<-ctx.Done()
		close(exited)
		return ctx.Err()
	}}
	source := &accessTestSource{routes: []AccessRoute{{Hostname: "first.example.test"}}}
	service, err := NewAccessService(AccessServiceConfig{Proxy: AccessProxyConfig{Source: source}, Configurator: configurator, PollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	source.mu.Lock()
	source.routes = append(source.routes, AccessRoute{Hostname: "second.example.test"})
	source.mu.Unlock()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("refresh never entered")
	}
	stopped := make(chan error, 1)
	go func() { stopped <- service.Shutdown(context.Background()) }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown did not cancel and join monitor")
	}
	select {
	case <-exited:
	default:
		t.Fatal("shutdown returned before refresh exited")
	}
	calls := configurator.snapshot()
	if calls[len(calls)-1] != "remove" {
		t.Fatalf("shutdown ordering=%v", calls)
	}
}

func TestPACRevisionDependsOnlyOnNormalizedRoutingTuples(t *testing.T) {
	source := &accessTestSource{routes: []AccessRoute{{Hostname: "second.example.test"}, {Hostname: "first.example.test"}}}
	first, err := StartAccessProxy(context.Background(), AccessProxyConfig{Source: source})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := StartAccessProxy(context.Background(), AccessProxyConfig{Source: source})
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	initial, err := first.publishPAC(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := second.publishPAC(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimPrefix(initial, "http://"+first.ProxyAddress) != strings.TrimPrefix(other, "http://"+second.ProxyAddress) {
		t.Fatal("listener port affected routing revision")
	}
	source.mu.Lock()
	source.routes = []AccessRoute{{Hostname: "FIRST.EXAMPLE.TEST."}, {Hostname: "second.example.test"}}
	source.mu.Unlock()
	unchanged, err := first.publishPAC(context.Background(), initial)
	if err != nil || unchanged != initial {
		t.Fatalf("equivalent routing tuples changed revision: %q %v", unchanged, err)
	}
	source.mu.Lock()
	source.routes[0].MatchType = AccessMatchManagedExact
	source.mu.Unlock()
	changed, err := first.publishPAC(context.Background(), initial)
	if err != nil || changed == initial {
		t.Fatalf("changed match type did not revise tuple digest: %q %v", changed, err)
	}
}

// This source exercises a real HTTP discovery outage through the service's
// existing AccessSource boundary; no routes are invented during the outage.
type accessHTTPDiscoverySource struct {
	*accessTestSource
	endpoint string
}

func (s *accessHTTPDiscoverySource) Snapshot(ctx context.Context) ([]AccessRoute, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.endpoint, nil)
	if err != nil {
		return nil, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusUnauthorized:
		return nil, ErrAccessAuthentication
	case http.StatusForbidden:
		return nil, ErrAccessForbidden
	case http.StatusOK:
		var routes []AccessRoute
		err := json.NewDecoder(response.Body).Decode(&routes)
		return routes, err
	default:
		return nil, ErrAccessTemporarilyUnavailable
	}
}

func TestAccessServiceInitialDiscovery503RecoversWithoutRestart(t *testing.T) {
	var calls atomic.Int64
	var status atomic.Int64
	status.Store(http.StatusServiceUnavailable)
	backend := &accessTestSource{routes: []AccessRoute{{Hostname: "first.example.test"}}}
	discovery := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		code := int(status.Load())
		if code != http.StatusOK {
			w.WriteHeader(code)
			return
		}
		routes, _ := backend.Snapshot(r.Context())
		json.NewEncoder(w).Encode(routes)
	}))
	defer discovery.Close()
	source := &accessHTTPDiscoverySource{accessTestSource: backend, endpoint: discovery.URL}
	configurator := &accessConfiguratorStub{}
	service, err := NewAccessService(AccessServiceConfig{Proxy: AccessProxyConfig{Source: source}, Configurator: configurator, PollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer service.Shutdown(context.Background())
	waitServiceCondition(t, func() bool { return calls.Load() >= 3 })
	if url, ok := service.PACURL(); ok || url != "" {
		t.Fatal("discovery outage published a PAC")
	}
	if got := configurator.snapshot(); !reflect.DeepEqual(got, []string{"recover"}) {
		t.Fatalf("changed OS proxy before discovery: %v", got)
	}
	// Requests during authentication/authorization failures must not reach Open.
	service.mu.Lock()
	address := service.proxy.ProxyAddress
	service.mu.Unlock()
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		status.Store(int64(code))
		request, _ := http.NewRequest(http.MethodConnect, "http://"+address, nil)
		request.Host = "first.example.test:443"
		response, err := (&http.Client{Transport: &http.Transport{Proxy: nil}}).Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != code {
			t.Fatalf("denied CONNECT status=%d want=%d", response.StatusCode, code)
		}
	}
	backend.mu.Lock()
	opened := len(backend.hosts)
	backend.mu.Unlock()
	if opened != 0 {
		t.Fatal("denied discovery forwarded a private request")
	}
	status.Store(http.StatusOK)
	waitServiceCondition(t, func() bool { _, ok := service.PACURL(); return ok })
	first, _ := service.PACURL()
	if !strings.Contains(readServicePAC(t, first), "first.example.test") {
		t.Fatal("recovered PAC omitted discovered host")
	}
	backend.mu.Lock()
	backend.routes = append(backend.routes, AccessRoute{Hostname: "second.example.test"})
	backend.mu.Unlock()
	waitServiceCondition(t, func() bool { current, ok := service.PACURL(); return ok && current != first })
	current, _ := service.PACURL()
	if !strings.Contains(readServicePAC(t, current), "second.example.test") {
		t.Fatal("later host did not refresh recovered PAC")
	}
}

func TestAccessServiceInitialInstallRetryRequiresSuccessfulRecovery(t *testing.T) {
	source := &accessTestSource{snapshot: ErrAccessTemporarilyUnavailable, routes: []AccessRoute{{Hostname: "private.example.test"}}}
	configurator := &accessConfiguratorStub{installErr: errors.New("platform unavailable")}
	service, err := NewAccessService(AccessServiceConfig{Proxy: AccessProxyConfig{Source: source}, Configurator: configurator, PollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer service.Shutdown(context.Background())
	// Freeze recovery before making discovery valid so a failed installation
	// cannot overwrite any settings while ownership remains unresolved.
	configurator.mu.Lock()
	configurator.recoverErr = errors.New("ownership conflict")
	configurator.mu.Unlock()
	source.mu.Lock()
	source.snapshot = nil
	source.mu.Unlock()
	waitServiceCondition(t, func() bool { return len(configurator.snapshot()) >= 4 })
	calls := configurator.snapshot()
	installs := 0
	for _, call := range calls {
		if strings.HasPrefix(call, "install:") {
			installs++
		}
	}
	if installs != 1 {
		t.Fatalf("retried mutation before recovery: %v", calls)
	}
	if _, ok := service.PACURL(); ok {
		t.Fatal("failed install appeared published")
	}
	configurator.mu.Lock()
	configurator.recoverErr = nil
	configurator.installErr = nil
	configurator.mu.Unlock()
	waitServiceCondition(t, func() bool { _, ok := service.PACURL(); return ok })
	current, _ := service.PACURL()
	if !strings.Contains(readServicePAC(t, current), "private.example.test") {
		t.Fatal("recovery did not produce a usable PAC")
	}
}

type accessWaitingDiscoverySource struct {
	*accessTestSource
	calls   atomic.Int64
	entered chan struct{}
}

func (s *accessWaitingDiscoverySource) Snapshot(ctx context.Context) ([]AccessRoute, error) {
	if s.calls.Add(1) == 1 {
		return nil, ErrAccessTemporarilyUnavailable
	}
	close(s.entered)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestAccessServiceShutdownJoinsUnpublishedDiscovery(t *testing.T) {
	source := &accessWaitingDiscoverySource{accessTestSource: &accessTestSource{}, entered: make(chan struct{})}
	configurator := &accessConfiguratorStub{}
	service, err := NewAccessService(AccessServiceConfig{Proxy: AccessProxyConfig{Source: source}, Configurator: configurator, PollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-source.entered:
	case <-time.After(time.Second):
		t.Fatal("discovery retry never entered")
	}
	stopped := make(chan error, 1)
	go func() { stopped <- service.Shutdown(context.Background()) }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown did not join unpublished discovery")
	}
	if got := configurator.snapshot(); !reflect.DeepEqual(got, []string{"recover", "remove"}) {
		t.Fatalf("unpublished lifecycle mutated PAC: %v", got)
	}
}

func TestFailedPrivateAccessPollsBackOffAndRecover(t *testing.T) {
	base := 2 * time.Second
	delay := base
	var seen []time.Duration
	for range 8 {
		delay = nextPollDelay(delay, base, true)
		seen = append(seen, delay)
	}
	want := []time.Duration{4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute, time.Minute, time.Minute}
	for i := range want {
		if seen[i] != want[i] {
			t.Fatalf("delays %v, want %v", seen, want)
		}
	}
	if got := nextPollDelay(time.Minute, base, false); got != base {
		t.Fatalf("a success returned to %v, want %v", got, base)
	}
}

// A Linux host whose user has no desktop session yet: the proxy serves anyway (ssh and explicit proxy users need
// no PAC), and installing is retried, after a recovery, until the session appears.
func TestAccessServiceServesWithoutADesktopAndInstallsWhenOneAppears(t *testing.T) {
	noDesktop := errors.New("no desktop session")
	configurator := &accessConfiguratorStub{recoverErr: noDesktop, installErr: noDesktop}
	service, err := NewAccessService(AccessServiceConfig{
		Proxy: AccessProxyConfig{Source: &accessTestSource{routes: []AccessRoute{{Hostname: "private.example.test"}}}}, Configurator: configurator, PollInterval: 10 * time.Millisecond,
		NoDesktop: func(err error) bool { return errors.Is(err, noDesktop) },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := service.Start(ctx); err != nil {
		t.Fatalf("start error = %v", err)
	}
	if _, ok := service.PACURL(); ok {
		t.Fatal("PAC reported installed without a desktop")
	}
	service.mu.Lock()
	proxy := service.proxy
	service.mu.Unlock()
	if response, err := http.Get(proxy.PACURL); err != nil {
		t.Fatalf("proxy not serving: %v", err)
	} else {
		_ = response.Body.Close()
	}
	configurator.mu.Lock()
	configurator.recoverErr, configurator.installErr = nil, nil
	configurator.mu.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if pacURL, ok := service.PACURL(); ok {
			calls := configurator.snapshot()
			if calls[len(calls)-2] != "recover" || calls[len(calls)-1] != "install:"+pacURL {
				t.Fatalf("install was not preceded by a recovery: %v", calls)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("PAC never installed: %v", configurator.snapshot())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := service.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// A proxy that starts while neither the daemon nor the server answers still keeps browsers on the exit node chosen
// before: they are sent here and refused. Turning the exit node off is remembered as well.
func TestAccessServiceKeepsTheExitRuleAcrossARestart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "proxy-address")
	start := func(source AccessSource, lan LANSource) (*AccessService, *accessConfiguratorStub) {
		t.Helper()
		configurator := &accessConfiguratorStub{}
		service, err := NewAccessService(AccessServiceConfig{Proxy: AccessProxyConfig{Source: source, LAN: lan, AddressFile: file}, Configurator: configurator, PollInterval: 10 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if err := service.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		return service, configurator
	}
	stop := func(service *AccessService) {
		t.Helper()
		if err := service.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	service, _ := start(&accessTestSource{}, &lanTestSource{routes: lanroute.Routes{Exit: "  return proxy;\n"}})
	stop(service)

	down := &lanTestSource{err: errors.New("daemon starting")}
	service, configurator := start(&accessTestSource{snapshot: ErrAccessTemporarilyUnavailable}, down)
	url, ok := service.PACURL()
	if !ok || !strings.Contains(readServicePAC(t, url), "return proxy;") {
		t.Fatalf("browsers go direct while the exit node cannot be asked: %q %v", url, ok)
	}
	if got := configurator.snapshot(); !reflect.DeepEqual(got, []string{"recover", "install:" + url}) {
		t.Fatalf("system setting: %v", got)
	}
	stop(service)

	// A server that never answers, and a kept rule that cannot be read.
	rule := exitRulePath(file)
	if err := errors.Join(os.Remove(rule), os.Mkdir(rule, 0o700)); err != nil {
		t.Fatal(err)
	}
	service, _ = start(&hangingSource{}, down)
	if url, ok := service.PACURL(); !ok || !strings.Contains(readServicePAC(t, url), "return proxy;") {
		t.Fatalf("browsers go direct while the server hangs: %q %v", url, ok)
	}
	stop(service)
	if err := os.Remove(rule); err != nil {
		t.Fatal(err)
	}

	service, _ = start(&accessTestSource{}, &lanTestSource{})
	stop(service)
	service, _ = start(&accessTestSource{snapshot: ErrAccessTemporarilyUnavailable}, down)
	if url, ok := service.PACURL(); ok {
		t.Fatalf("an exit node that was turned off came back: %s", readServicePAC(t, url))
	}
	stop(service)
}

// The system setting is there only while something goes through the proxy: turning the exit node off puts back what was there.
func TestAccessServicePutsTheSettingBackWithTheExitNodeOff(t *testing.T) {
	configurator, lan := &accessConfiguratorStub{}, &lanTestSource{}
	service, err := NewAccessService(AccessServiceConfig{Proxy: AccessProxyConfig{Source: &accessTestSource{}, LAN: lan}, Configurator: configurator, PollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer service.Shutdown(context.Background())
	want := []string{"recover", "remove"} // what a hostd before this one left
	waitServiceCondition(t, func() bool { return reflect.DeepEqual(configurator.snapshot(), want) })
	for range 2 {
		for _, exit := range []string{"  return proxy;\n", ""} {
			lan.mu.Lock()
			lan.routes = lanroute.Routes{Exit: exit}
			lan.mu.Unlock()
			waitServiceCondition(t, func() bool { return len(configurator.snapshot()) > len(want) })
			time.Sleep(50 * time.Millisecond) // and no further call
			if url, ok := service.PACURL(); ok {
				want = append(want, "install:"+url)
			} else {
				want = append(want, "remove")
			}
			if got := configurator.snapshot(); !reflect.DeepEqual(got, want) || strings.HasPrefix(want[len(want)-1], "install:") != (exit != "") {
				t.Fatalf("exit %q: calls %v, want %v", exit, got, want)
			}
		}
	}
}

// A server that could not be asked at the start does not keep what a hostd before this one left.
func TestAccessServiceWithdrawsAfterAFailedStart(t *testing.T) {
	source, configurator := &failingOnceSource{}, &accessConfiguratorStub{}
	service, err := NewAccessService(AccessServiceConfig{Proxy: AccessProxyConfig{Source: source}, Configurator: configurator, PollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer service.Shutdown(context.Background())
	waitServiceCondition(t, func() bool { return reflect.DeepEqual(configurator.snapshot(), []string{"recover", "remove"}) })
}

// failingOnceSource is a server that is away for its first request, and then has nothing.
type failingOnceSource struct {
	accessTestSource
	asked atomic.Bool
}

func (s *failingOnceSource) Snapshot(ctx context.Context) ([]AccessRoute, error) {
	if !s.asked.Swap(true) {
		return nil, errors.New("away")
	}
	return s.accessTestSource.Snapshot(ctx)
}

// hangingSource is a server that takes a request and never answers.
type hangingSource struct{ accessTestSource }

func (*hangingSource) Snapshot(ctx context.Context) ([]AccessRoute, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// While the server fails its polls back off to a minute; choosing an exit node must not wait for the next one.
func TestAccessServicePublishesANewExitDuringTheBackoff(t *testing.T) {
	source, lan := &accessTestSource{}, &lanTestSource{}
	service, err := NewAccessService(AccessServiceConfig{Proxy: AccessProxyConfig{Source: source, LAN: lan}, Configurator: &accessConfiguratorStub{}, PollInterval: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer service.Shutdown(context.Background())
	source.mu.Lock()
	source.snapshot = ErrAccessTemporarilyUnavailable
	source.mu.Unlock()
	time.Sleep(1400 * time.Millisecond) // the next poll is now a second away
	lan.mu.Lock()
	lan.routes = lanroute.Routes{Exit: "  return proxy; // exit\n"}
	lan.mu.Unlock()
	for deadline := time.Now().Add(800 * time.Millisecond); ; time.Sleep(5 * time.Millisecond) {
		if url, ok := service.PACURL(); ok && strings.Contains(readServicePAC(t, url), "// exit") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the exit node waits for the server's next poll")
		}
	}
}
