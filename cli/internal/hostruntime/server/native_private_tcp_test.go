package server

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/bandwidth"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
)

func TestServeNativePrivateTCPForwardsHalfClose(t *testing.T) {
	now := time.Now().UTC()
	originListener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer originListener.Close()
	originDone := make(chan struct{})
	go func() {
		connection, acceptErr := originListener.Accept()
		if acceptErr == nil {
			payload, _ := io.ReadAll(connection)
			_, _ = connection.Write(append([]byte("postgres:"), payload...))
			_ = connection.Close()
		}
		close(originDone)
	}()
	clientListener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer clientListener.Close()
	user, err := net.Dial("tcp4", clientListener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	host, err := clientListener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	binding := fencedBinding(nativeprivate.Binding{Schema: nativeprivate.SchemaV1, ResourceKind: "machine_service", ResourceID: "tun_1", ResourceGeneration: 2, RouteID: "route_1", RouteGeneration: 3, TargetGeneration: 4, OwnerEndpointID: "machine_1", Protocol: "tcp", TargetScheme: "tcp", TargetAddress: originListener.Addr().String(), ExpiresAt: now.Add(time.Minute)})
	target, _ := json.Marshal(binding)
	header, err := streamauth.NewNativePrivate("operation_1", "private_tcp", "stream_1", "credential", binding.ExpiresAt, 1<<20, target)
	if err != nil {
		t.Fatal(err)
	}
	revoked := make(chan struct{})
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- ServeNativePrivateTCP(context.Background(), header, host, func(context.Context, nativeprivate.Binding) (time.Time, <-chan struct{}, error) {
			return binding.ExpiresAt, revoked, nil
		}, func(ctx context.Context, network, address string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, address)
		})
	}()
	var ready [1]byte
	if _, err = io.ReadFull(user, ready[:]); err != nil || ready[0] != 0 {
		t.Fatalf("ready=%v err=%v", ready, err)
	}
	if _, err = user.Write([]byte("query")); err != nil {
		t.Fatal(err)
	}
	if err = user.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	response, err := io.ReadAll(user)
	if err != nil || string(response) != "postgres:query" {
		t.Fatalf("response=%q err=%v", response, err)
	}
	_ = user.Close()
	if err = <-serveDone; err != nil {
		t.Fatal(err)
	}
	<-originDone
	close(revoked)
}

func TestServeNativePrivateTCPClassifiesAuthorityAndTargetFailures(t *testing.T) {
	binding := fencedBinding(nativeprivate.Binding{Schema: nativeprivate.SchemaV1, ResourceKind: "machine_service", ResourceID: "tun_1", ResourceGeneration: 1, RouteID: "route_1", RouteGeneration: 1, TargetGeneration: 1, OwnerEndpointID: "machine_1", Protocol: "tcp", TargetScheme: "tcp", TargetAddress: "127.0.0.1:5432", ExpiresAt: time.Now().UTC().Add(time.Minute)})
	target, _ := json.Marshal(binding)
	header, err := streamauth.NewNativePrivate("operation_failure", "private_tcp", "stream_failure", "credential", binding.ExpiresAt, 1024, target)
	if err != nil {
		t.Fatal(err)
	}

	for _, testCase := range []struct {
		name  string
		stage string
		code  string
		serve func(net.Conn, error) error
	}{
		{name: "authority", stage: "peer_authority", code: "peer_authority_failed", serve: func(client net.Conn, cause error) error {
			return ServeNativePrivateTCP(context.Background(), header, client, func(context.Context, nativeprivate.Binding) (time.Time, <-chan struct{}, error) {
				return time.Time{}, nil, cause
			}, func(context.Context, string, string) (net.Conn, error) {
				t.Fatal("dial ran after failed authority check")
				return nil, nil
			})
		}},
		{name: "target dial", stage: "target_connect", code: "native_private_failed", serve: func(client net.Conn, cause error) error {
			return ServeNativePrivateTCP(context.Background(), header, client, func(context.Context, nativeprivate.Binding) (time.Time, <-chan struct{}, error) {
				return binding.ExpiresAt, nil, nil
			}, func(context.Context, string, string) (net.Conn, error) { return nil, cause })
		}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			client, peer := net.Pipe()
			defer client.Close()
			defer peer.Close()
			cause := errors.New("private network detail")
			got := testCase.serve(client, cause)
			var staged interface{ DiagnosticStage() string }
			var coded interface{ DiagnosticCode() string }
			if !errors.Is(got, cause) || !errors.As(got, &staged) || staged.DiagnosticStage() != testCase.stage ||
				!errors.As(got, &coded) || coded.DiagnosticCode() != testCase.code || got.Error() != "native private operation failed" {
				t.Fatalf("classified failure = %T %v", got, got)
			}
		})
	}
}

func TestServeNativePrivateTCPRevocationClosesActiveStream(t *testing.T) {
	now := time.Now().UTC()
	originListener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer originListener.Close()
	originAccepted := make(chan net.Conn, 1)
	go func() {
		connection, acceptErr := originListener.Accept()
		if acceptErr == nil {
			originAccepted <- connection
		}
	}()
	clientListener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer clientListener.Close()
	user, err := net.Dial("tcp4", clientListener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer user.Close()
	host, err := clientListener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	binding := fencedBinding(nativeprivate.Binding{Schema: nativeprivate.SchemaV1, ResourceKind: "machine_service", ResourceID: "tun_1", ResourceGeneration: 2, RouteID: "route_1", RouteGeneration: 3, TargetGeneration: 4, OwnerEndpointID: "machine_1", Protocol: "tcp", TargetScheme: "tcp", TargetAddress: originListener.Addr().String(), ExpiresAt: now.Add(time.Second)})
	target, _ := json.Marshal(binding)
	header, err := streamauth.NewNativePrivate("operation_2", "private_tcp", "stream_2", "credential", binding.ExpiresAt, 1<<20, target)
	if err != nil {
		t.Fatal(err)
	}
	revoked := make(chan struct{})
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- ServeNativePrivateTCP(context.Background(), header, host, func(context.Context, nativeprivate.Binding) (time.Time, <-chan struct{}, error) {
			return binding.ExpiresAt, revoked, nil
		}, func(ctx context.Context, network, address string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, address)
		})
	}()
	var ready [1]byte
	if _, err = io.ReadFull(user, ready[:]); err != nil || ready[0] != 0 {
		t.Fatalf("ready=%v err=%v", ready, err)
	}
	origin := <-originAccepted
	defer origin.Close()
	time.Sleep(time.Until(binding.ExpiresAt) + 20*time.Millisecond)
	user.SetDeadline(time.Now().Add(time.Second))
	origin.SetDeadline(time.Now().Add(time.Second))
	// No HTTP request begins with this byte, so it is passed on at once.
	if _, err := user.Write([]byte{1}); err != nil {
		t.Fatal("credential expiry closed admitted private TCP", err)
	}
	if _, err := io.ReadFull(origin, ready[:]); err != nil || ready[0] != 1 {
		t.Fatal("credential expiry stopped private TCP delivery", err)
	}
	close(revoked)
	_ = user.SetReadDeadline(time.Now().Add(time.Second))
	if _, err = user.Read(ready[:]); err == nil {
		t.Fatal("active stream remained open after revocation")
	}
	select {
	case <-serveDone:
	case <-time.After(time.Second):
		t.Fatal("handler did not stop after revocation")
	}
}

func TestServeNativePrivateTCPCancelsBeforeReadiness(t *testing.T) {
	for _, stage := range []string{"dial", "readiness"} {
		t.Run(stage, func(t *testing.T) {
			binding := fencedBinding(nativeprivate.Binding{Schema: nativeprivate.SchemaV1, ResourceKind: "machine_service", ResourceID: "tun_1", ResourceGeneration: 1, RouteID: "route_1", RouteGeneration: 1, TargetGeneration: 1, OwnerEndpointID: "machine_1", Protocol: "tcp", TargetScheme: "tcp", TargetAddress: "127.0.0.1:3000", ExpiresAt: time.Now().Add(time.Minute)})
			target, _ := json.Marshal(binding)
			header, err := streamauth.NewNativePrivate("operation_1", "private_tcp", "stream_1", "credential", binding.ExpiresAt, 1<<20, target)
			if err != nil {
				t.Fatal(err)
			}
			host, user := net.Pipe()
			defer host.Close()
			defer user.Close()
			origin, remote := net.Pipe()
			defer origin.Close()
			defer remote.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			dialed := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				done <- ServeNativePrivateTCP(ctx, header, host, func(context.Context, nativeprivate.Binding) (time.Time, <-chan struct{}, error) {
					return binding.ExpiresAt, nil, nil
				}, func(ctx context.Context, _, _ string) (net.Conn, error) {
					close(dialed)
					if stage == "dial" {
						<-ctx.Done()
						return nil, ctx.Err()
					}
					return origin, nil
				})
			}()
			<-dialed
			cancel()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("canceled setup reported success")
				}
			case <-time.After(time.Second):
				t.Fatal("cancellation did not interrupt setup")
			}
		})
	}
}

// An admitted private TCP stream refused for its route turns into exactly one denied flow: scope for a binding or
// route this host does not serve now, unavailable when the route state cannot be read; a dial failure is no refusal.
func TestServeNativePrivateTCPRefusalsMarkTheFlowDenied(t *testing.T) {
	binding := fencedBinding(nativeprivate.Binding{Schema: nativeprivate.SchemaV1, ResourceKind: "machine_service", ResourceID: "tun_1", ResourceGeneration: 1, RouteID: "route_1", RouteGeneration: 1, TargetGeneration: 1, OwnerEndpointID: "machine_1", Protocol: "tcp", TargetScheme: "tcp", TargetAddress: "127.0.0.1:5432", ExpiresAt: time.Now().UTC().Add(time.Minute)})
	target, _ := json.Marshal(binding)
	header, err := streamauth.NewNativePrivate("operation_1", "private_tcp", "stream_1", "credential", binding.ExpiresAt, 1024, target)
	if err != nil {
		t.Fatal(err)
	}
	httpBinding := binding
	httpBinding.Protocol, httpBinding.TargetScheme = "http", "http"
	httpTarget, _ := json.Marshal(httpBinding)
	wrongProtocol, _ := streamauth.NewNativePrivate("operation_1", "private_tcp", "stream_1", "credential", binding.ExpiresAt, 1024, httpTarget)
	current := func(until time.Time, err error) NativePrivateTCPCurrent {
		return func(context.Context, nativeprivate.Binding) (time.Time, <-chan struct{}, error) {
			return until, nil, err
		}
	}
	for _, tc := range []struct {
		name    string
		header  streamauth.Header
		current NativePrivateTCPCurrent
		want    []string
	}{
		{"http binding on a tcp stream", wrongProtocol, current(binding.ExpiresAt, nil), []string{"header_invalid"}},
		{"route no longer current", header, current(time.Time{}, ErrNativePrivateBinding), []string{"scope"}},
		{"route state unavailable", header, current(time.Time{}, errors.New("state store down")), []string{"unavailable"}},
		{"access expired", header, current(time.Now().Add(-time.Second), nil), []string{"deadline_passed"}},
		{"stream ended", header, current(time.Time{}, context.Canceled), nil},
		{"origin refused", header, current(binding.ExpiresAt, nil), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var marked []string
			markFlowDenied = func(_ net.Conn, reason string) bool { marked = append(marked, reason); return true }
			t.Cleanup(func() { markFlowDenied = bandwidth.MarkDenied })
			client, peer := net.Pipe()
			defer client.Close()
			defer peer.Close()
			// The far end sees the refusal byte, which a carrier's ObservePrivateTCPRefusal turns into the same reason.
			var observed []string
			sent := make(chan struct{})
			go func() {
				defer close(sent)
				_, _ = io.Copy(io.Discard, ObservePrivateTCPRefusal(peer, func(reason string) { observed = append(observed, reason) }))
			}()
			_ = ServeNativePrivateTCP(context.Background(), tc.header, client, tc.current, func(context.Context, string, string) (net.Conn, error) {
				return nil, errors.New("connection refused")
			})
			_ = client.Close()
			<-sent
			if len(marked) != len(tc.want) || len(tc.want) == 1 && marked[0] != tc.want[0] {
				t.Fatalf("marked %v, want %v", marked, tc.want)
			}
			if len(observed) != len(tc.want) || len(tc.want) == 1 && observed[0] != tc.want[0] {
				t.Fatalf("carrier observed %v, want %v", observed, tc.want)
			}
		})
	}
}

// A failed target dial answers with a reply byte naming why, and is not a flow-log denial (access was allowed).
func TestServeNativePrivateTCPRepliesWhyTheTargetDialFailed(t *testing.T) {
	binding := fencedBinding(nativeprivate.Binding{Schema: nativeprivate.SchemaV1, ResourceKind: "machine_service", ResourceID: "tun_1", ResourceGeneration: 1, RouteID: "route_1", RouteGeneration: 1, TargetGeneration: 1, OwnerEndpointID: "machine_1", Protocol: "tcp", TargetScheme: "tcp", TargetAddress: "127.0.0.1:5432", ExpiresAt: time.Now().UTC().Add(time.Minute)})
	target, _ := json.Marshal(binding)
	header, err := streamauth.NewNativePrivate("operation_1", "private_tcp", "stream_1", "credential", binding.ExpiresAt, 1024, target)
	if err != nil {
		t.Fatal(err)
	}
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddress := closed.Addr().String()
	_ = closed.Close()
	for _, tc := range []struct {
		name   string
		dial   func(ctx context.Context) error
		want   nativeprivate.TargetFailure
		denied []string
	}{
		{"nothing listening", func(ctx context.Context) error {
			conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", closedAddress)
			if conn != nil {
				_ = conn.Close()
			}
			return err
		}, nativeprivate.TargetRefused, nil},
		{"timed out", func(context.Context) error {
			return &net.OpError{Op: "dial", Net: "tcp", Err: fmt.Errorf("i/o timeout: %w", context.DeadlineExceeded)}
		}, nativeprivate.TargetTimeout, nil},
		{"dial deadline", func(context.Context) error { return &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded} }, nativeprivate.TargetTimeout, nil},
		{"no route", func(context.Context) error {
			return &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.EHOSTUNREACH)}
		}, nativeprivate.TargetUnreachable, nil},
		{"name not found", func(context.Context) error {
			return &net.DNSError{Err: "no such host", Name: "nas.example.test", IsNotFound: true}
		}, nativeprivate.TargetUnreachable, nil},
		{"safety check", func(context.Context) error { return errors.Join(ErrNativePrivateBinding, ErrPrivateTargetBlocked) }, nativeprivate.TargetBlocked, []string{"scope"}},
		{"deny rule", func(context.Context) error { return ErrPrivateTargetDenied }, nativeprivate.TargetDenied, []string{"scope"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var marked, observed []string
			markFlowDenied = func(_ net.Conn, reason string) bool { marked = append(marked, reason); return true }
			t.Cleanup(func() { markFlowDenied = bandwidth.MarkDenied })
			client, peer := net.Pipe()
			defer peer.Close()
			done := make(chan error, 1)
			go func() {
				done <- ServeNativePrivateTCP(context.Background(), header, client, func(context.Context, nativeprivate.Binding) (time.Time, <-chan struct{}, error) {
					return binding.ExpiresAt, nil, nil
				}, func(ctx context.Context, _, _ string) (net.Conn, error) { return nil, tc.dial(ctx) })
				_ = client.Close()
			}()
			var reply [1]byte
			watched := ObservePrivateTCPRefusal(peer, func(reason string) { observed = append(observed, reason) })
			if _, err := io.ReadFull(watched, reply[:]); err != nil || nativeprivate.TargetFailure(reply[0]) != tc.want {
				t.Fatalf("reply = %d (%v), want %d", reply[0], err, tc.want)
			}
			if err := <-done; err == nil {
				t.Fatal("expected dial error")
			}
			if len(marked) != len(tc.denied) || len(tc.denied) == 1 && marked[0] != tc.denied[0] {
				t.Fatalf("marked=%v, want %v", marked, tc.denied)
			}
			if len(observed) != len(tc.denied) || len(tc.denied) == 1 && observed[0] != tc.denied[0] {
				t.Fatalf("observed=%v, want %v", observed, tc.denied)
			}
		})
	}
}

// A private UDP stream whose target open answers TargetDenied or TargetBlocked is marked denied (scope), directly
// and through ObservePrivateTCPRefusal; an ordinary dial failure is not.
func TestServeNativePrivateUDPTargetRefusalsMarkTheFlowDenied(t *testing.T) {
	binding := fencedBinding(nativeprivate.Binding{Schema: nativeprivate.SchemaV1, ResourceKind: "machine_service", ResourceID: "tun_1", ResourceGeneration: 1, RouteID: "udp:5353", RouteGeneration: 1, TargetGeneration: 1, OwnerEndpointID: "machine_1", Protocol: "udp", TargetScheme: "udp", TargetAddress: "127.0.0.1:5353", ExpiresAt: time.Now().UTC().Add(time.Minute)})
	target, _ := json.Marshal(binding)
	header, err := streamauth.NewNativePrivate("operation_udp", "private_udp", "stream_udp", "credential", binding.ExpiresAt, 1024, target)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		err    error
		want   nativeprivate.TargetFailure
		denied []string
	}{
		{"deny rule", ErrPrivateTargetDenied, nativeprivate.TargetDenied, []string{"scope"}},
		{"safety check", errors.Join(ErrNativePrivateBinding, ErrPrivateTargetBlocked), nativeprivate.TargetBlocked, []string{"scope"}},
		{"no route", &net.OpError{Op: "dial", Net: "udp", Err: os.NewSyscallError("connect", syscall.EHOSTUNREACH)}, nativeprivate.TargetUnreachable, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var marked, observed []string
			markFlowDenied = func(_ net.Conn, reason string) bool { marked = append(marked, reason); return true }
			t.Cleanup(func() { markFlowDenied = bandwidth.MarkDenied })
			client, peer := net.Pipe()
			defer peer.Close()
			done := make(chan error, 1)
			go func() {
				done <- ServeNativePrivateUDP(context.Background(), header, client, nil, func(context.Context, nativeprivate.Binding) (time.Time, <-chan struct{}, error) {
					return binding.ExpiresAt, nil, nil
				}, func(context.Context, nativeprivate.Binding, net.Conn, *udpflow.Mux, udpflow.ID, PacketCount) (func() error, error) {
					return nil, tc.err
				}, nil)
				_ = client.Close()
			}()
			var reply [1]byte
			watched := ObservePrivateTCPRefusal(peer, func(reason string) { observed = append(observed, reason) })
			if _, err := io.ReadFull(watched, reply[:]); err != nil || nativeprivate.TargetFailure(reply[0]) != tc.want {
				t.Fatalf("reply = %d (%v), want %d", reply[0], err, tc.want)
			}
			if err := <-done; err == nil {
				t.Fatal("expected open error")
			}
			if len(marked) != len(tc.denied) || len(tc.denied) == 1 && marked[0] != tc.denied[0] {
				t.Fatalf("marked=%v, want %v", marked, tc.denied)
			}
			if len(observed) != len(tc.denied) || len(tc.denied) == 1 && observed[0] != tc.denied[0] {
				t.Fatalf("observed=%v, want %v", observed, tc.denied)
			}
		})
	}
}

// A private connection to one of this machine's apps names the person of the credential it was admitted with. One to a
// host behind this machine does not, because that host is somebody else's.
func TestServeNativePrivateTCPNamesThePersonOnlyToThisMachinesApps(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Header.Get("Paperboat-User-Email"))
	}))
	defer app.Close()
	credential := "h." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"user","email":"ada@example.test"}`)) + ".s"
	for kind, want := range map[string]string{"machine_service": "ada@example.test", nativeprivate.KindLANService: ""} {
		t.Run(kind, func(t *testing.T) {
			_, port, _ := net.SplitHostPort(app.Listener.Addr().String())
			binding := nativeprivate.Binding{Schema: nativeprivate.SchemaV1, ResourceKind: kind, ResourceID: "machine", ResourceGeneration: 1, RouteID: "tcp:" + port, RouteGeneration: 2, TargetGeneration: 3, OwnerEndpointID: "machine", Protocol: "tcp", TargetScheme: "tcp", TargetAddress: "127.0.0.1:" + port, ExpiresAt: time.Now().UTC().Add(time.Minute)}
			binding.InstallationGeneration, binding.BootID, binding.PolicyGeneration, binding.AnnouncementGeneration = 1, "boot", 2, 3
			binding.UserID, binding.CLIClientSessionID, binding.AccessSessionID = "user", "cli", "access"
			if kind != "machine_service" {
				binding.TargetAddress = "192.168.1.20:" + port
			}
			target, _ := json.Marshal(binding)
			header, err := streamauth.NewNativePrivate("operation_who", "private_tcp", "stream_who", credential, binding.ExpiresAt, 1<<20, target)
			if err != nil {
				t.Fatal(err)
			}
			user, host := net.Pipe()
			defer user.Close()
			go func() {
				_ = ServeNativePrivateTCP(context.Background(), header, host, func(context.Context, nativeprivate.Binding) (time.Time, <-chan struct{}, error) {
					return binding.ExpiresAt, make(chan struct{}), nil
				}, func(ctx context.Context, network, _ string) (net.Conn, error) {
					return new(net.Dialer).DialContext(ctx, network, app.Listener.Addr().String())
				})
			}()
			_ = user.SetDeadline(time.Now().Add(10 * time.Second))
			reader := bufio.NewReader(user)
			if ready, err := reader.ReadByte(); err != nil || ready != 0 {
				t.Fatalf("ready = %d, %v", ready, err)
			}
			if _, err := io.WriteString(user, "GET / HTTP/1.1\r\nHost: app\r\nConnection: close\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			response, err := http.ReadResponse(reader, nil)
			if err != nil {
				t.Fatal(err)
			}
			if body, _ := io.ReadAll(response.Body); string(body) != want {
				t.Fatalf("the app was told %q, want %q", body, want)
			}
		})
	}
}
