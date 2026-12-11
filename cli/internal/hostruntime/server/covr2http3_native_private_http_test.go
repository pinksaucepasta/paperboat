package server

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
)

// Every nil argument is refused as an incomplete binding before the session is
// touched; a non-nil zero session would otherwise fail later as stream_open.
func TestCovR2Http3ServeNativePrivateHTTP3WithBindingDialRefusesIncomplete(t *testing.T) {
	validAuthorize := func(context.Context, streamauth.Header) (string, error) { return "access_1", nil }
	validCurrent := NativePrivateTCPCurrent(func(context.Context, nativeprivate.Binding) (time.Time, <-chan struct{}, error) {
		return time.Now().Add(time.Hour), nil, nil
	})
	validDial := func(context.Context, nativeprivate.Binding) (net.Conn, error) {
		return nil, errors.New("covR2Http3 origin must not be dialed for an incomplete binding")
	}
	zeroSession := &native.Session{}

	cases := []struct {
		name      string
		ctx       context.Context
		session   *native.Session
		authorize func(context.Context, streamauth.Header) (string, error)
		current   NativePrivateTCPCurrent
		dial      func(context.Context, nativeprivate.Binding) (net.Conn, error)
	}{
		{"nil context", nil, zeroSession, validAuthorize, validCurrent, validDial},
		{"nil session", context.Background(), nil, validAuthorize, validCurrent, validDial},
		{"nil authorize", context.Background(), zeroSession, nil, validCurrent, validDial},
		{"nil current", context.Background(), zeroSession, validAuthorize, nil, validDial},
		{"nil dial", context.Background(), zeroSession, validAuthorize, validCurrent, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ServeNativePrivateHTTP3WithBindingDial(tc.ctx, tc.session, tc.authorize, tc.current, tc.dial, nil)
			if !errors.Is(err, ErrNativePrivateBinding) {
				t.Fatalf("err = %v; want ErrNativePrivateBinding", err)
			}
			if errors.Is(err, native.ErrInvalid) {
				t.Fatalf("err = %v; incomplete binding classified as a session failure", err)
			}
		})
	}
}

// A session with no HTTP/3 connection fails as stream_open wrapping
// native.ErrInvalid, before authorize, current-state or the origin dial run.
func TestCovR2Http3ServeNativePrivateHTTP3WithBindingDialStreamOpenClassification(t *testing.T) {
	authorizeCalls, currentCalls, dialCalls := 0, 0, 0
	authorize := func(context.Context, streamauth.Header) (string, error) {
		authorizeCalls++
		return "access_1", nil
	}
	current := NativePrivateTCPCurrent(func(context.Context, nativeprivate.Binding) (time.Time, <-chan struct{}, error) {
		currentCalls++
		return time.Now().Add(time.Hour), nil, nil
	})
	dial := func(context.Context, nativeprivate.Binding) (net.Conn, error) {
		dialCalls++
		return nil, errors.New("covR2Http3 origin must not be dialed without an HTTP/3 connection")
	}

	err := ServeNativePrivateHTTP3WithBindingDial(context.Background(), &native.Session{}, authorize, current, dial, nil)
	if err == nil {
		t.Fatal("err = nil; want stream_open failure")
	}
	if errors.Is(err, ErrNativePrivateBinding) {
		t.Fatalf("err = %v; stream_open classified as an incomplete binding", err)
	}
	if !errors.Is(err, native.ErrInvalid) {
		t.Fatalf("err = %v; want it to wrap native.ErrInvalid", err)
	}
	var staged interface{ DiagnosticStage() string }
	if !errors.As(err, &staged) || staged.DiagnosticStage() != "stream_open" {
		t.Fatalf("err = %v; want diagnostic stage stream_open", err)
	}
	var coded interface{ DiagnosticCode() string }
	if !errors.As(err, &coded) || coded.DiagnosticCode() != "native_private_failed" {
		t.Fatalf("err = %v; want diagnostic code native_private_failed", err)
	}
	if authorizeCalls != 0 || currentCalls != 0 || dialCalls != 0 {
		t.Fatalf("authorize=%d current=%d dial=%d calls; want none before the HTTP/3 connection opens", authorizeCalls, currentCalls, dialCalls)
	}
}
