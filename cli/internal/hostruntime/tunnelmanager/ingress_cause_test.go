package tunnelmanager

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hoststate"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

type ingressErrorSpy struct{}

func (*ingressErrorSpy) Error() string { panic("private ingress error formatted") }

type ingressFailedDialer struct{ cause error }

func (d ingressFailedDialer) DialContext(context.Context, string, string) (net.Conn, error) {
	return nil, d.cause
}

func TestIngressLookupPreservesOperationalCauseAndFreshAdmission(t *testing.T) {
	const reference = "support_01234567-89ab-4def-8123-456789abcdef"
	ctx := supportref.WithContext(t.Context(), reference)
	var faults []errorreport.Fault
	restoreFaults := errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) { faults = append(faults, f) })
	defer restoreFaults()
	decision, open := browserDecisionFixture(time.Now().UTC())
	route := hoststate.TunnelConfigRoute{ID: decision.Binding.RouteID, Protocol: "http", OriginScheme: "http", OriginAddress: decision.Binding.OriginAddress, TLSVerification: "not_applicable"}
	spy := &ingressErrorSpy{}
	cause := errors.Join(syscall.EIO, spy)
	var fail atomic.Bool
	fail.Store(true)
	f := OriginStreamForwarder{IngressAuthority: func(context.Context, connectorprotocol.StreamOpen, connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error) {
		if fail.Load() {
			return connectorprotocol.IngressDecision{}, cause
		}
		return decision, nil
	}}
	admit := func() (context.Context, context.CancelFunc, error) {
		input, output := net.Pipe()
		defer output.Close()
		written := make(chan error, 1)
		go func() {
			written <- connectorprotocol.WriteIngressDecision(input, decision, time.Now().UTC())
			input.Close()
		}()
		admitted, release, err := f.admitIngress(ctx, output, open, route)
		if writeErr := <-written; writeErr != nil {
			t.Fatal("decision write failed")
		}
		return admitted, release, err
	}
	_, _, err := admit()
	if !errors.Is(err, syscall.EIO) || !errors.Is(err, spy) || errors.Is(err, connectorprotocol.ErrIngressDenied) {
		t.Fatal("lookup cause became denial")
	}
	if err.Error() != "Tunnel ingress operation failed." {
		t.Fatal("unsafe operational presentation")
	}
	if len(faults) != 1 || faults[0].Errno != int(syscall.EIO) || faults[0].SupportReference != reference {
		t.Fatal("correlated original local fault missing")
	}

	fail.Store(false)
	admitted, release, err := admit()
	if err != nil || admitted == nil || release == nil {
		t.Fatal("fresh authority did not recover")
	}
	release()
	if len(faults) != 1 {
		t.Fatal("healthy recovery duplicated fault")
	}
}

// The deleted ingressTermination owned the close/capture half of this flow; what remains live is
// refreshIngress itself: a failed lookup keeps its operational cause, and a fresh lookup recovers.
func TestIngressRefreshPreservesLookupCauseAndRecovers(t *testing.T) {
	decision, open := browserDecisionFixture(time.Now().UTC())
	cause := errors.Join(connectorprotocol.ErrIngressDenied, syscall.EIO, &ingressErrorSpy{})
	f := OriginStreamForwarder{IngressAuthority: func(context.Context, connectorprotocol.StreamOpen, connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error) {
		return connectorprotocol.IngressDecision{}, cause
	}}
	var faults []errorreport.Fault
	restore := errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) { faults = append(faults, f) })
	defer restore()
	_, err := f.refreshIngress(t.Context(), open, decision, decision)
	if !errors.Is(err, syscall.EIO) {
		t.Fatal("refresh lost operational cause")
	}
	f.IngressAuthority = func(context.Context, connectorprotocol.StreamOpen, connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error) {
		return decision, nil
	}
	if _, err := f.refreshIngress(t.Context(), open, decision, decision); err != nil {
		t.Fatal("fresh refresh did not recover")
	}
	if len(faults) != 0 {
		t.Fatal("refresh emitted failure")
	}
}

type ingressCycle struct{}

func (*ingressCycle) Error() string   { panic("cycle formatted") }
func (c *ingressCycle) Unwrap() error { return c }
func TestIngressDenialRequiresCompleteCauseProof(t *testing.T) {
	shared := fmt.Errorf("private: %w", connectorprotocol.ErrIngressDenied)
	if !ingressDenialOnly(errors.Join(shared, shared)) {
		t.Fatal("pure repeated denial lost")
	}
	var typedNil *ingressCycle
	for _, err := range []error{errors.Join(connectorprotocol.ErrIngressDenied, syscall.EIO), errors.Join(connectorprotocol.ErrIngressDenied, &ingressCycle{}), errors.Join(connectorprotocol.ErrIngressDenied, typedNil)} {
		if ingressDenialOnly(err) {
			t.Fatal("independent or unresolved cause became denial")
		}
	}
}

func TestIngressTCPDialPreservesOriginalCause(t *testing.T) {
	cause := errors.Join(syscall.ECONNREFUSED, &ingressErrorSpy{})
	f := OriginStreamForwarder{Transport: &OriginHTTPTransport{Dialer: ingressFailedDialer{cause: cause}}, IngressAuthority: func(context.Context, connectorprotocol.StreamOpen, connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error) {
		return connectorprotocol.IngressDecision{}, nil
	}}
	input, output := net.Pipe()
	defer input.Close()
	defer output.Close()
	err := f.serveTCP(t.Context(), output, hoststate.TunnelConfigRoute{Protocol: "tcp", OriginScheme: "tcp", OriginAddress: "127.0.0.1:1"})
	if !errors.Is(err, ErrOriginUnavailable) || !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatal("TCP dial lost cause")
	}
	if err.Error() != "Tunnel ingress operation failed." {
		t.Fatal("TCP dial exposed cause text")
	}
}

func TestIngressTerminationExpectedLeavesAreLifecycleScoped(t *testing.T) {
	for _, err := range []error{net.ErrClosed, os.ErrClosed, context.Canceled, errors.Join(net.ErrClosed, connectorprotocol.ErrIngressDenied)} {
		if !ingressExpectedOnly(err, true) {
			t.Fatal("pure expected lifecycle cause rejected")
		}
		if ingressDenialOnly(err) {
			t.Fatal("lifecycle-only closed error hid initial failure")
		}
	}
	var typedNil *ingressCycle
	for _, err := range []error{errors.Join(net.ErrClosed, syscall.EIO), errors.Join(os.ErrClosed, &ingressCycle{}), errors.Join(context.Canceled, typedNil)} {
		if ingressExpectedOnly(err, true) {
			t.Fatal("mixed/unresolved lifecycle failure became quiet")
		}
	}
}
