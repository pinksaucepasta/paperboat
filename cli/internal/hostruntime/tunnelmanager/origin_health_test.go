package tunnelmanager

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hoststate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/originhealth"
	sharedprotocol "github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

type switchableProber struct {
	mu  sync.Mutex
	err error
}

func (p *switchableProber) set(err error) { p.mu.Lock(); p.err = err; p.mu.Unlock() }
func (p *switchableProber) ProbeOrigin(context.Context, hoststate.TunnelConfigRoute) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

type recordingReporter struct {
	reports chan OriginHealthReport
}

func (r *recordingReporter) ReportOriginHealth(_ context.Context, report OriginHealthReport) error {
	r.reports <- report
	return nil
}

func nextReport(t *testing.T, reporter *recordingReporter) OriginHealthReport {
	t.Helper()
	select {
	case report := <-reporter.reports:
		return report
	case <-time.After(3 * time.Second):
		t.Fatal("no origin health report")
		return OriginHealthReport{}
	}
}

// A stopped local app is reported as unreachable (with why) after consecutive failed probes and
// as ready again when it returns; the first success is not reported.
func TestOriginHealthReportsAStoppedAndRestartedApp(t *testing.T) {
	prober := &switchableProber{}
	reporter := &recordingReporter{reports: make(chan OriginHealthReport, 8)}
	routes := []hoststate.TunnelConfigRoute{{ID: "route_1", DesiredState: "active"}, {ID: "route_off", DesiredState: "paused"}}
	stop := StartOriginHealth(t.Context(), "tun_1", routes, prober, reporter, 10*time.Millisecond, false)
	defer stop()

	time.Sleep(60 * time.Millisecond)
	select {
	case report := <-reporter.reports:
		t.Fatalf("a healthy app was reported: %+v", report)
	default:
	}

	prober.set(&originProbeError{syscall.ECONNREFUSED})
	down := nextReport(t, reporter)
	if len(down.Routes) != 1 || down.Routes[0].RouteID != "route_1" || down.Routes[0].State != "unreachable" || down.Routes[0].Code != "refused" {
		t.Fatalf("down report %+v", down)
	}
	if down.TunnelID != "tun_1" {
		t.Fatalf("report not bound to its tunnel: %+v", down)
	}

	prober.set(nil)
	up := nextReport(t, reporter)
	if up.Routes[0].State != "reachable" || up.Routes[0].Code != "" {
		t.Fatalf("recovery report %+v", up)
	}

	// A UDP route served over TCP is up; the report says why it is slower, and takes it back.
	prober.set(ErrUDPOverTCP)
	if slow := nextReport(t, reporter).Routes[0]; slow.State != "reachable" || slow.Code != sharedprotocol.OriginUDPOverTCP {
		t.Fatalf("slow report %+v", slow)
	}
	prober.set(nil)
	if fast := nextReport(t, reporter).Routes[0]; fast.State != "reachable" || fast.Code != "" {
		t.Fatalf("report after UDP works again %+v", fast)
	}
}

type originProbeError struct{ error }

func (e *originProbeError) Unwrap() error { return e.error }

func TestOriginHealthCodeNamesTheFailure(t *testing.T) {
	cases := []struct {
		reason originhealth.Reason
		err    error
		want   string
	}{
		{originhealth.ReasonRefused, syscall.ECONNREFUSED, "refused"},
		{originhealth.ReasonTimeout, context.DeadlineExceeded, "timeout"},
		{originhealth.ReasonUnreachable, syscall.EHOSTUNREACH, "unreachable"},
		{originhealth.ReasonOther, errors.New("boom"), "unreachable"},
		{originhealth.ReasonOther, x509.UnknownAuthorityError{}, "tls"},
		{originhealth.ReasonOther, &CertificateChangedError{}, "certificate_changed"},
		{originhealth.ReasonOther, errors.Join(ErrOriginUnavailable, ErrOriginBlocked), "blocked"},
	}
	for _, tc := range cases {
		got := originHealthCode(tc.reason, tc.err)
		if got != tc.want {
			t.Errorf("%v: %q, want %q", tc.err, got, tc.want)
		}
		// The edge's page table (edge/internal/edgehttp) is keyed by the producer codes in
		// shared/connectorprotocol/origin_failure.go; the shared list var was deleted, so the
		// test keeps the same enumeration from the live constants.
		producerCodes := []string{sharedprotocol.OriginRefused, sharedprotocol.OriginTimeout, sharedprotocol.OriginTLS, sharedprotocol.OriginCertificateChanged, sharedprotocol.OriginBlocked, sharedprotocol.OriginUnreachable}
		if !slices.Contains(producerCodes, got) {
			t.Errorf("%v: code %q is not a connectorprotocol origin-failure code", tc.err, got)
		}
	}
}

// With checkNow (temporary tunnels) an app that is dead at the start is reported before a second probe is due, and its
// return at the first success.
func TestOriginHealthChecksAtOnceWhenAsked(t *testing.T) {
	prober := &switchableProber{}
	prober.set(&originProbeError{syscall.ECONNREFUSED})
	reporter := &recordingReporter{reports: make(chan OriginHealthReport, 8)}
	stop := StartOriginHealth(t.Context(), "tun_1", []hoststate.TunnelConfigRoute{{ID: "route_1", DesiredState: "active"}}, prober, reporter, time.Second, true)
	defer stop()
	select {
	case report := <-reporter.reports:
		if report.Routes[0].State != "unreachable" || report.Routes[0].Code != "refused" {
			t.Fatalf("down report %+v", report)
		}
	case <-time.After(700 * time.Millisecond):
		t.Fatal("a dead app was not reported at once")
	}
	prober.set(nil)
	if up := nextReport(t, reporter); up.Routes[0].State != "reachable" {
		t.Fatalf("recovery report %+v", up)
	}
}

// The report of a certificate nobody vouches for carries what the owner can pin, and that pin is then accepted.
func TestAnUntrustedCertificateIsReportedWithItsPin(t *testing.T) {
	device := httptest.NewTLSServer(http.NotFoundHandler())
	defer device.Close()
	route := hoststate.TunnelConfigRoute{ID: "r", Protocol: "http", OriginScheme: "https", OriginAddress: device.Listener.Addr().String(), TLSVerification: "system", ConnectTimeoutMs: 4000, DesiredState: "active"}
	pin := untrustedCertificate(NetworkOriginProber{}.ProbeOrigin(t.Context(), route))
	if pin != CertificateFingerprint(device.Certificate()) {
		t.Fatalf("reported %q", pin)
	}
	route.TLSVerification, route.TLSPin = "pinned", &pin
	if err := (NetworkOriginProber{}).ProbeOrigin(t.Context(), route); err != nil {
		t.Fatalf("pinned: %v", err)
	}
}
