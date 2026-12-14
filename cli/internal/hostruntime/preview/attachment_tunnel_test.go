package preview

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	cryptorand "crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

const tunnelTestHost = "edge-tunnel.example.test"

func TestEdgeTunnelEndpointIsUsedOnlyWhenParseURLAccepts(t *testing.T) {
	stateRoot, store := newMachineAttachmentIdentity(t)
	now := time.Now().UTC().Truncate(time.Second)
	identityValue := testPreviewCarrierIdentity(1)
	identityValue.TunnelID, identityValue.ConnectorID = identityValue.HostID, identityValue.HostID
	good, err := carriertunnel.URL(tunnelTestHost, carriertunnel.TargetEdge)
	if err != nil {
		t.Fatal(err)
	}
	relay, err := carriertunnel.URL(tunnelTestHost, carriertunnel.TargetRelay)
	if err != nil {
		t.Fatal(err)
	}
	source, err := NewMachineAttachmentSessionSource(MachineAttachmentSessionSourceConfig{StateRoot: stateRoot, Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	// What the server signs for preview admissions too (CarrierAdmission.Validate).
	validate := func(endpoints []string) error {
		a := machineAttachmentAdmission(t, store, now, identityValue, endpoints)
		a.Schema, a.Kind, a.AttachmentGeneration, a.Endpoint = PreviewTunnelSchemaV1, PreviewCarrierAttachmentKind, 1, "https://api.example.test"
		a.ConfigContentHash = "sha256:" + strings.Repeat("ab", 32)
		b := &a.Binding
		b.PreviewID, b.OperationID, b.OwnerMachineID, b.OwnerSessionID, b.RouteID = "preview_1", "operation_1", b.HostID, "owner_session_1", "route_1"
		b.LeaseGeneration, b.RouteGeneration = 1, 1
		return a.Validate(now)
	}
	if err := validate([]string{"h3://edge.example.test:7272", "h2://edge.example.test:7272"}); err != nil {
		t.Fatalf("admission without a tunnel: %v", err) // so each refusal below is the tunnel entry's
	}
	for _, c := range []struct {
		name, tunnel string
		usable       bool
	}{
		{"valid", good, true},
		{"port", "wss://" + tunnelTestHost + ":8443" + carriertunnel.Path + "?to=edge", false},
		{"path", "wss://" + tunnelTestHost + "/other?to=edge", false},
		{"userinfo", "wss://user@" + tunnelTestHost + carriertunnel.Path + "?to=edge", false},
		{"relay target", relay, false},
		{"unknown target", "wss://" + tunnelTestHost + carriertunnel.Path + "?to=origin", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			endpoints := []string{"h3://edge.example.test:7272", "h2://edge.example.test:7272", c.tunnel}
			if err := validate(endpoints); (err == nil) != c.usable {
				t.Fatalf("Validate = %v, want usable %v", err, c.usable)
			}
			admission := machineAttachmentAdmission(t, store, now, identityValue, endpoints)
			_, _, _, prepared, _, err := prepareTestAdmission(source, admission, now)
			if !c.usable {
				if !errors.Is(err, ErrMachineAttachmentSessionInvalid) {
					t.Fatalf("a wss entry ParseURL refuses must refuse the admission: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if prepared.Tunnel.URL != good || prepared.Tunnel.Proxy == nil || prepared.Tunnel.TLS != nil {
				t.Fatalf("tunnel = %q (proxy set %v, outer TLS %v)", prepared.Tunnel.URL, prepared.Tunnel.Proxy != nil, prepared.Tunnel.TLS)
			}
			// The inner TLS names the h2 carrier host and pins its chain; the tunnel host never appears in it.
			if prepared.TCPMux.Address != "edge.example.test:7272" || prepared.TCPMux.TLS.ServerName != "edge.example.test" || prepared.QUIC.Address != "edge.example.test:7272" {
				t.Fatalf("direct endpoints changed: %q %q %q", prepared.TCPMux.Address, prepared.TCPMux.TLS.ServerName, prepared.QUIC.Address)
			}
		})
	}
	duplicate := []string{"h2://edge.example.test:7272", good, good}
	if err := validate(duplicate); err == nil {
		t.Fatal("Validate accepted two tunnel endpoints")
	}
	admission := machineAttachmentAdmission(t, store, now, identityValue, duplicate)
	if _, _, _, _, _, err := prepareTestAdmission(source, admission, now); !errors.Is(err, ErrMachineAttachmentSessionInvalid) {
		t.Fatalf("duplicate tunnel endpoint = %v", err)
	}
}

func TestMachineAttachmentCarrierRunsPinnedMTLSThroughTheEdgeTunnel(t *testing.T) {
	for _, c := range []struct {
		name                string
		directWorks         bool
		wrongPin            bool
		wantTunnelConnects  bool
		wantCarrierSessions bool
	}{
		{name: "direct path inspected", wantTunnelConnects: true, wantCarrierSessions: true},
		{name: "direct path works", directWorks: true, wantCarrierSessions: true},
		{name: "wrong edge pin through the tunnel", wrongPin: true, wantTunnelConnects: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			stateRoot, store := newMachineAttachmentIdentity(t)
			now := time.Now().UTC().Truncate(time.Second)
			identityValue := testPreviewCarrierIdentity(1)
			identityValue.TunnelID, identityValue.ConnectorID = identityValue.HostID, identityValue.HostID
			tunnelURL, err := carriertunnel.URL(tunnelTestHost, carriertunnel.TargetEdge)
			if err != nil {
				t.Fatal(err)
			}
			admission := machineAttachmentAdmission(t, store, now, identityValue, []string{"h2://edge.example.test:7272", tunnelURL})
			_, serverCertificate := testEdgeServerCertificate(t, now, identityValue, "edge_epoch_01")
			admission.Binding.EdgeCarrierServerSPKISHA256, admission.Binding.EdgeCarrierServerCertificateChainPEM = testEdgeServerTrust(t, serverCertificate)
			if c.wrongPin {
				_, other := testEdgeServerCertificate(t, now, identityValue, "edge_epoch_01")
				admission.Binding.EdgeCarrierServerSPKISHA256, admission.Binding.EdgeCarrierServerCertificateChainPEM = testEdgeServerTrust(t, other)
			}
			machinePublic := store.Current().Public()

			// The edge carrier: TLS 1.3 mTLS h2 that admits only this machine's key, then the connector-v1 carrier.
			var sessions atomic.Int32
			serverTLS := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{serverCertificate}, ClientAuth: tls.RequireAnyClientCert, NextProtos: []string{"h2"},
				VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
					leaf, err := x509.ParseCertificate(raw[0])
					if err != nil {
						return err
					}
					if key, ok := leaf.PublicKey.(ed25519.PublicKey); !ok || !key.Equal(ed25519.PublicKey(machinePublic)) {
						return errors.New("client certificate is not the machine key")
					}
					return nil
				}}
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodConnect {
					http.Error(w, "invalid method", http.StatusMethodNotAllowed)
					return
				}
				sessions.Add(1)
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				carrier, err := newPreviewEdgeCarrier(r.Context(), &previewHTTPLink{Reader: r.Body, writer: w}, connector.DefaultDataCarrierConfig(), identityValue)
				if err != nil {
					return
				}
				defer carrier.Close()
				stream, _, err := carrier.AcceptStream(r.Context())
				if err != nil {
					return
				}
				defer stream.Close()
				if _, err := connectorprotocol.ReadStreamOpen(stream); err != nil {
					return
				}
				_, _ = io.Copy(stream, stream)
			})
			tunneled := newTunnelConnListener()
			carrierServer := &http.Server{Handler: handler, TLSConfig: serverTLS}
			go carrierServer.Serve(tls.NewListener(tunneled, serverTLS))
			defer carrierServer.Close()

			// The direct path: the real carrier, or an inspecting firewall re-signing TLS for the edge's name.
			directListener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			directTLS := serverTLS
			if !c.directWorks {
				directTLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{tunnelTestCertificate(t, "edge.example.test")}, NextProtos: []string{"h2"}}
			}
			directServer := &http.Server{Handler: handler, TLSConfig: directTLS}
			go directServer.Serve(tls.NewListener(directListener, directTLS))
			defer directServer.Close()

			// The edge's public HTTPS ingress with the carrier tunnel, reached through the company proxy.
			tunnelHandler, err := carriertunnel.NewHandler(carriertunnel.HandlerConfig{Host: tunnelTestHost, MaxPerAddress: 8, MaxTotal: 8,
				Targets: map[carriertunnel.Target]func(context.Context, net.Conn){carriertunnel.TargetEdge: tunneled.serve}})
			if err != nil {
				t.Fatal(err)
			}
			ingress := httptest.NewUnstartedServer(tunnelHandler)
			ingressCertificate := tunnelTestCertificate(t, tunnelTestHost)
			ingress.TLS = &tls.Config{Certificates: []tls.Certificate{ingressCertificate}}
			ingress.StartTLS()
			defer ingress.Close()
			ingressRoots := x509.NewCertPool()
			ingressRoots.AddCert(ingressCertificate.Leaf)
			var connects atomic.Int32
			proxy := startTunnelTestProxy(t, ingress.Listener.Addr().String(), &connects)

			source, err := NewMachineAttachmentSessionSource(MachineAttachmentSessionSourceConfig{StateRoot: stateRoot, Clock: func() time.Time { return now }})
			if err != nil {
				t.Fatal(err)
			}
			_, _, _, endpoints, poolConfig, err := prepareTestAdmission(source, admission, now)
			if err != nil {
				t.Fatal(err)
			}
			if endpoints.Tunnel.URL != tunnelURL {
				t.Fatalf("tunnel URL = %q", endpoints.Tunnel.URL)
			}
			endpoints.TCPMux.Address = directListener.Addr().String()
			endpoints.Tunnel.Proxy = http.ProxyURL(proxy)
			endpoints.Tunnel.TLS = &tls.Config{RootCAs: ingressRoots, ServerName: tunnelTestHost, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}}
			sessionSource, err := newMachineAttachmentNetworkSessionSource(identityValue, poolConfig, endpoints)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			prepared, err := sessionSource.Prepare(ctx)
			if c.wrongPin {
				if err == nil {
					t.Fatal("a carrier with the wrong edge pin must be refused through the tunnel too")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				active, err := prepared.Activate(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer active.Close(context.Background())
				stream, err := active.Pool().OpenStream(ctx, connector.StreamOpen{Protocol: "paperboat.connector", Version: "1.0", AccountID: identityValue.AccountID, TunnelID: identityValue.TunnelID, ConnectorID: identityValue.ConnectorID, SessionID: identityValue.SessionID, ProcessGeneration: identityValue.ProcessGeneration, Generation: identityValue.Generation, RouteID: "route_tunnel", RequestID: "request_tunnel", Kind: "http"})
				if err != nil {
					t.Fatal(err)
				}
				defer stream.Close()
				if _, err := stream.Write([]byte("through-the-tunnel")); err != nil {
					t.Fatal(err)
				}
				got := make([]byte, len("through-the-tunnel"))
				if _, err := io.ReadFull(stream, got); err != nil || string(got) != "through-the-tunnel" {
					t.Fatalf("echo = %q, %v", got, err)
				}
			}
			if got := connects.Load() > 0; got != c.wantTunnelConnects {
				t.Fatalf("tunnel used = %v (%d CONNECTs), want %v", got, connects.Load(), c.wantTunnelConnects)
			}
			if got := sessions.Load() > 0; got != c.wantCarrierSessions {
				t.Fatalf("carrier sessions admitted = %d, want any: %v", sessions.Load(), c.wantCarrierSessions)
			}
		})
	}
}

// tunnelConnListener hands the edge carrier's TLS server the byte streams the tunnel handler accepted.
type tunnelConnListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newTunnelConnListener() *tunnelConnListener {
	return &tunnelConnListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

func (l *tunnelConnListener) serve(ctx context.Context, conn net.Conn) {
	closed := &closeNotifyConn{Conn: conn, closed: make(chan struct{})}
	select {
	case l.conns <- closed:
	case <-ctx.Done():
		return
	case <-l.done:
		return
	}
	select {
	case <-closed.closed:
	case <-ctx.Done():
	}
}

func (l *tunnelConnListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *tunnelConnListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *tunnelConnListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

// startTunnelTestProxy is a company HTTP proxy: CONNECT to any host reaches target.
func startTunnelTestProxy(t *testing.T, target string, connects *atomic.Int32) *url.URL {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var open []net.Conn
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != net.JoinHostPort(tunnelTestHost, "443") {
			http.Error(w, "proxy: unexpected request", http.StatusBadRequest)
			return
		}
		connects.Add(1)
		upstream, err := net.Dial("tcp", target)
		if err != nil {
			http.Error(w, "proxy: upstream", http.StatusBadGateway)
			return
		}
		client, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		mu.Lock()
		open = append(open, client, upstream)
		mu.Unlock()
		_, _ = client.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
		go func() { _, _ = io.Copy(upstream, buffered); _ = upstream.Close() }()
		_, _ = io.Copy(client, upstream)
		_ = client.Close()
	})}
	go server.Serve(listener)
	t.Cleanup(func() {
		_ = server.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range open {
			_ = conn.Close()
		}
	})
	return &url.URL{Scheme: "http", Host: listener.Addr().String()}
}

// tunnelTestCertificate is a self-signed certificate for name (a publicly trusted or company-CA certificate stand-in).
func tunnelTestCertificate(t *testing.T, name string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), cryptorand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(cryptorand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}
