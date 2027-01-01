package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/devstack"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/proxyprotocol"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// proxy is the HTTPS proxy of the server's own names, which the edge passes their connections on to (edgeports.LocalHTTPSEnv),
// as pbh's Caddy is on a real machine. It stays while the server restarts.
func (s *settings) proxy(ctx context.Context) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", proxyAddress())
	if err != nil {
		return err
	}
	certificate := func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		file := filepath.Join(s.certificates(), publicCertificate)
		pair, err := tls.LoadX509KeyPair(file, file)
		return &pair, err
	}
	if !s.publicCertificates() {
		ca, err := devstack.OpenCA(s.certificates(), s.domain)
		if err != nil {
			return err
		}
		leaf, err := ca.Leaf(s.names())
		if err != nil {
			return err
		}
		pair, err := tls.X509KeyPair(leaf.CertificatePEM, leaf.PrivateKeyPEM)
		if err != nil {
			return err
		}
		certificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &pair, nil }
	}
	targets := map[string]string{s.name("api"): serverAddress}
	if s.docker {
		targets[s.name("s3")], targets[s.name("errors")] = storageAddress, trackerAddress
	}
	if !s.local() { // the .localhost console and admin panel are plain http
		targets[s.name("app")], targets[s.name("admin")] = consoleAddress, adminAddress
	}
	pass := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(&url.URL{Scheme: "http", Host: targets[r.In.Host]})
			r.SetXForwarded()
			r.Out.Host = r.In.Host
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, _ error) {
			http.Error(w, "This part of Paperboat is starting. Try again in a moment.", http.StatusBadGateway)
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
	install := &installer{address: s.api(), binary: s.pbFor(ctx)}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, ErrorLog: log.New(io.Discard, "", 0),
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: certificate},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if targets[r.Host] == "" || s.public() && developersOnly(r.URL.Path) {
				http.NotFound(w, r)
				return
			}
			if r.Host == s.name("api") && install.serve(w, r) {
				return
			}
			if r.Host == s.name("errors") { // as pbh's proxy (helper/internal/containers/web.go)
				if trackerSignUp(r.URL.Path) {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				r.Body = http.MaxBytesReader(w, r.Body, 40<<20)
			}
			pass.ServeHTTP(w, r)
		})}
	context.AfterFunc(ctx, func() { _ = server.Close() })
	go func() { defer safego.Report(); _ = server.ServeTLS(visitors{listener}, "", "") }()
	return nil
}

// trackerSignUp are the paths with which a stranger would make an account in the error tracker.
func trackerSignUp(path string) bool {
	rest, found := strings.CutPrefix(path, "/_allauth/browser/v1/auth/")
	return found && (strings.HasPrefix(rest, "signup") || strings.HasSuffix(rest, "/signup"))
}

// developersOnly are the paths of next dev that show or change what only a developer should: files, an editor or an inspector on
// this computer, a restart. The page's own reloading (/_next/webpack-hmr) is not one.
func developersOnly(path string) bool {
	return strings.Contains(path, "/__nextjs") || strings.Contains(path, "/_next/mcp")
}

func proxyAddress() string { return fmt.Sprintf("127.0.0.1:%d", edgeports.LocalHTTPS) }

// visitors are the connections of the proxy. The edge names the visitor in front of what it passes on; the edge's and the
// relay's own calls come without that.
type visitors struct{ net.Listener }

func (l visitors) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &visitor{Conn: conn, reader: bufio.NewReader(conn)}, nil
}

type visitor struct {
	net.Conn
	reader *bufio.Reader
	once   sync.Once
	from   net.Addr
	err    error
}

func (v *visitor) introduce() {
	v.once.Do(func() {
		v.from = v.Conn.RemoteAddr()
		_ = v.Conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		defer func() { _ = v.Conn.SetReadDeadline(time.Time{}) }()
		// A TLS record is longer than the signature, so waiting for that many bytes holds nobody up.
		start, err := v.reader.Peek(len(proxyprotocol.Signature))
		if err != nil || string(start) != proxyprotocol.Signature {
			return // Read reports what is wrong
		}
		client, err := readProxyHeader(v.reader)
		if err != nil {
			v.err = err
			return
		}
		v.from = net.TCPAddrFromAddrPort(client)
	})
}

func (v *visitor) RemoteAddr() net.Addr { v.introduce(); return v.from }

func (v *visitor) Read(p []byte) (int, error) {
	if v.introduce(); v.err != nil {
		return 0, v.err
	}
	return v.reader.Read(p)
}

// readProxyHeader reads the header proxyprotocol.V2 writes and returns the client.
func readProxyHeader(r io.Reader) (netip.AddrPort, error) {
	var none netip.AddrPort
	head := make([]byte, len(proxyprotocol.Signature)+4)
	if _, err := io.ReadFull(r, head); err != nil {
		return none, err
	}
	addresses := make([]byte, binary.BigEndian.Uint16(head[len(head)-2:]))
	if _, err := io.ReadFull(r, addresses); err != nil {
		return none, err
	}
	size := 4
	if head[len(head)-3]>>4 == 2 {
		size = 16
	}
	if len(addresses) < 2*size+4 {
		return none, errors.New("the edge's connection header is too short")
	}
	client, _ := netip.AddrFromSlice(addresses[:size])
	return netip.AddrPortFrom(client, binary.BigEndian.Uint16(addresses[2*size:])), nil
}
