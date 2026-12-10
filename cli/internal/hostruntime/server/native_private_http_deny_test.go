package server

import (
	"context"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/shared/base64url/base64urltest"
)

type denyingHTTP3Session struct {
	authorizeErr error
	denied       []string
}

func (s *denyingHTTP3Session) AuthorizeHTTP3(context.Context, streamauth.Header, func(context.Context, streamauth.Header) (string, error)) error {
	return s.authorizeErr
}
func (s *denyingHTTP3Session) MeterIncoming(conn net.Conn, _ streamauth.Header, _ string, _ bool) net.Conn {
	return conn
}
func (s *denyingHTTP3Session) Deny(header streamauth.Header, reason string) {
	s.denied = append(s.denied, header.Consumer+"/"+reason)
}

func privateHTTPHeader(t *testing.T, protocol string, deadline time.Time) string {
	t.Helper()
	scheme := protocol
	binding := `{"schema":"paperboat.native-private-target/v1","resource_kind":"tunnel","resource_id":"tunnel_1","resource_generation":1,"route_id":"route_1","route_generation":1,"target_generation":1,"owner_endpoint_id":"machine_1","protocol":"` + protocol + `","target_scheme":"` + scheme + `","target_address":"127.0.0.1:3000","expires_at":"2030-01-01T00:00:00Z"}`
	header := streamauth.Header{Version: streamauth.Version, OperationID: "operation_1", Consumer: "private_http", StreamID: "stream_1", Credential: "credential", DeadlineUnix: deadline.Unix(), MaximumBytes: 1 << 20, Target: binding}
	encoded, err := header.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(encoded)
}

// Every access refusal of the private HTTP/3 CONNECT handler is exactly one flow-log denial with its reason; a refusal
// AuthorizeHTTP3 decided is recorded there, and a request that merely ended is none.
func TestPrivateHTTP3RefusalsRecordOneDenial(t *testing.T) {
	future := time.Now().Add(time.Hour)
	valid := privateHTTPHeader(t, "http", future)
	currentReturns := func(until time.Time, err error) NativePrivateTCPCurrent {
		return func(context.Context, nativeprivate.Binding) (time.Time, <-chan struct{}, error) {
			return until, nil, err
		}
	}
	type refusal struct {
		name         string
		method       string
		header       string
		authorizeErr error
		current      NativePrivateTCPCurrent
		status       int
		want         []string
	}
	cases := []refusal{
		{"not a CONNECT", http.MethodGet, valid, nil, nil, http.StatusBadRequest, []string{"private_http/header_invalid"}},
		{"unreadable header", http.MethodConnect, "!!", nil, nil, http.StatusForbidden, []string{"private_http/header_invalid"}},
		{"late header", http.MethodConnect, privateHTTPHeader(t, "http", time.Now().Add(-time.Minute)), nil, nil, http.StatusForbidden, []string{"private_http/deadline_passed"}},
		{"credential refused", http.MethodConnect, valid, tailnet.ErrAdmission, nil, http.StatusForbidden, nil},
		{"tcp binding on an http stream", http.MethodConnect, privateHTTPHeader(t, "tcp", future), nil, nil, http.StatusForbidden, []string{"private_http/header_invalid"}},
		{"route no longer current", http.MethodConnect, valid, nil, currentReturns(time.Time{}, ErrNativePrivateBinding), http.StatusForbidden, []string{"private_http/scope"}},
		{"route state unavailable", http.MethodConnect, valid, nil, currentReturns(time.Time{}, errors.New("state store down")), http.StatusServiceUnavailable, []string{"private_http/unavailable"}},
		{"access expired", http.MethodConnect, valid, nil, currentReturns(time.Now().Add(-time.Second), nil), http.StatusForbidden, []string{"private_http/deadline_passed"}},
		{"request ended", http.MethodConnect, valid, nil, currentReturns(time.Time{}, context.Canceled), http.StatusForbidden, nil},
	}
	// The same header bytes spelled non-canonically (a CR/LF, a flipped unused trailing bit) are refused.
	headers := base64urltest.NonCanonical(valid)
	if len(headers) != 2 {
		t.Fatalf("header has no unused trailing bits: %d variants", len(headers))
	}
	for i, header := range headers {
		cases = append(cases, refusal{"non-canonical header " + strconv.Itoa(i), http.MethodConnect, header, nil, nil, http.StatusForbidden, []string{"private_http/header_invalid"}})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			session := &denyingHTTP3Session{authorizeErr: tc.authorizeErr}
			current := tc.current
			if current == nil {
				current = currentReturns(future, nil)
			}
			handler := nativePrivateHTTP3Handler(session, func(context.Context, streamauth.Header) (string, error) { return "access_1", nil }, current, func(context.Context, nativeprivate.Binding) (net.Conn, error) {
				return nil, errors.New("no origin in this test")
			}, nil)
			request := httptest.NewRequest(tc.method, "/", nil)
			request.Host, request.Proto = "private-http.paperboat", nativeprivate.HTTP3ConnectProtocol
			request.Header.Set("X-Paperboat-Native-Authorization", tc.header)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tc.status || len(session.denied) != len(tc.want) || len(tc.want) == 1 && session.denied[0] != tc.want[0] {
				t.Fatalf("status %d denied %v, want %d %v", response.Code, session.denied, tc.status, tc.want)
			}
		})
	}
}

var _ nativePrivateHTTP3Session = (*native.Session)(nil)
