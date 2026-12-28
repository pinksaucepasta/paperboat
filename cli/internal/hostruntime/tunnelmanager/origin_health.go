package tunnelmanager

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hoststate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/originhealth"
	sharedprotocol "github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// OriginHealthRoute is the latest reachability of one route's local app: State is reachable or
// unreachable; Code says why it is unreachable, or that a reachable UDP route is served over TCP.
type OriginHealthRoute struct {
	RouteID string
	State   string
	Code    string
	// CertificatePin is the certificate the app showed when it could not be verified.
	CertificatePin string
}

// OriginHealthReport carries route reachability for one tunnel this machine's agent serves.
type OriginHealthReport struct {
	TunnelID string
	Routes   []OriginHealthRoute
}

// OriginHealthReporter delivers an OriginHealthReport to the control plane.
type OriginHealthReporter interface {
	ReportOriginHealth(context.Context, OriginHealthReport) error
}

const originHealthReportTimeout = 20 * time.Second

// StartOriginHealth probes every active route's local app and reports changes (and a repeat while
// it stays down) so `pb tunnel status` can say the app stopped. It stops when the returned
// function is called or ctx ends. Reports are best effort: the control plane ages an unreachable
// report out, so a lost one is repaired by the next repeat or by aging. With checkNow an app that does not answer at the
// start is reported at once, not after the usual failures.
func StartOriginHealth(ctx context.Context, tunnelID string, routes []hoststate.TunnelConfigRoute, prober OriginProber, reporter OriginHealthReporter, interval time.Duration, checkNow bool) func() {
	ctx, cancel := context.WithCancel(ctx)
	events := make(chan originhealth.Event, 64)
	var lastError sync.Map // route ID -> last probe error, to tell a TLS failure from a refused dial
	tracker := originhealth.New(func(event originhealth.Event) {
		select {
		case events <- event:
		default:
		}
	}, 0, nil)
	var group sync.WaitGroup
	for _, route := range routes {
		if route.DesiredState != "active" || route.ID == "" {
			continue
		}
		group.Add(1)
		go func() {
			defer group.Done()
			if checkNow {
				probeCtx, done := context.WithTimeout(ctx, cmp.Or(interval, originhealth.DefaultProbeInterval))
				err := prober.ProbeOrigin(probeCtx, route)
				done()
				if err != nil && ctx.Err() == nil {
					lastError.Store(route.ID, err)
					select {
					case events <- originhealth.Event{Key: route.ID, State: originhealth.Down, Reason: originhealth.Classify(err)}:
					case <-ctx.Done():
					}
				}
			}
			tracker.Probe(ctx, route.ID, interval, func(probeCtx context.Context) error {
				err := prober.ProbeOrigin(probeCtx, route)
				lastError.Store(route.ID, err)
				return err
			})
		}()
	}
	group.Add(1)
	go func() {
		defer safego.Report()
		defer group.Done()
		reportedDown := map[string]bool{}
		for {
			select {
			case <-ctx.Done():
				return
			case event := <-events:
				up := event.State == originhealth.Up
				if up && !reportedDown[event.Key] {
					continue // the first success is not news; only a recovery is
				}
				route := OriginHealthRoute{RouteID: event.Key, State: "reachable"}
				if !up {
					value, _ := lastError.Load(event.Key)
					err, _ := value.(error)
					route.State, route.Code, route.CertificatePin = "unreachable", originHealthCode(event.Reason, err), untrustedCertificate(err)
					if errors.Is(err, ErrUDPOverTCP) {
						route.State, route.Code = "reachable", sharedprotocol.OriginUDPOverTCP
					}
				}
				sendCtx, done := context.WithTimeout(ctx, originHealthReportTimeout)
				err := reporter.ReportOriginHealth(sendCtx, OriginHealthReport{TunnelID: tunnelID, Routes: []OriginHealthRoute{route}})
				done()
				if err == nil {
					reportedDown[event.Key] = !up
				}
			}
		}
	}()
	return func() {
		cancel()
		group.Wait()
	}
}

// ReportOriginDown reports one failed check of a route's app at once, without waiting for more failures.
func ReportOriginDown(ctx context.Context, reporter OriginHealthReporter, tunnelID, routeID string, cause error) error {
	ctx, cancel := context.WithTimeout(ctx, originHealthReportTimeout)
	defer cancel()
	return reporter.ReportOriginHealth(ctx, OriginHealthReport{TunnelID: tunnelID, Routes: []OriginHealthRoute{{RouteID: routeID, State: "unreachable", Code: originHealthCode(originhealth.Classify(cause), cause), CertificatePin: untrustedCertificate(cause)}}})
}

// untrustedCertificate is the pin of the certificate that failed verification in err, or "".
func untrustedCertificate(err error) string {
	var verification *tls.CertificateVerificationError
	if errors.As(err, &verification) && len(verification.UnverifiedCertificates) > 0 {
		return CertificateFingerprint(verification.UnverifiedCertificates[0])
	}
	return ""
}

// originHealthCode maps a probe failure to the finite code the control plane accepts.
func originHealthCode(reason originhealth.Reason, err error) string {
	var unknownAuthority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var verification *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var changed *CertificateChangedError
	if errors.As(err, &changed) {
		return sharedprotocol.OriginCertificateChanged
	}
	if errors.Is(err, ErrOriginBlocked) {
		return sharedprotocol.OriginBlocked
	}
	if errors.As(err, &unknownAuthority) || errors.As(err, &hostname) || errors.As(err, &invalid) || errors.As(err, &verification) || errors.As(err, &record) {
		return sharedprotocol.OriginTLS
	}
	switch reason {
	case originhealth.ReasonRefused:
		return sharedprotocol.OriginRefused
	case originhealth.ReasonTimeout:
		return sharedprotocol.OriginTimeout
	default:
		return sharedprotocol.OriginUnreachable
	}
}
