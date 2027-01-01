package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

// The running service asks the server for the certificate of this machine's HTTPS proxy, with a request for the machine's names.
func TestTheServiceAsksForTheProxysCertificate(t *testing.T) {
	asked := make(chan []string, 100)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/selfhost/installation/join":
			_, _ = io.WriteString(w, `{"data":{"parts":["server"]}}`)
		case "/v1/selfhost/installation/certificate":
			var in struct{ Request string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			if block, _ := pem.Decode([]byte(in.Request)); block != nil {
				if request, err := x509.ParseCertificateRequest(block.Bytes); err == nil {
					asked <- request.DNSNames
				}
			}
			_, _ = io.WriteString(w, `{"data":{"names":["api.pb.example.test"]}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13}
	server.StartTLS()
	defer server.Close()
	ca, dir := filepath.Join(t.TempDir(), "ca.pem"), t.TempDir()
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := containers.JoinInstallation(t.Context(), dir, containers.Machine{ServerURL: server.URL, ControlCA: ca}, "pbm_1", "a", "203.0.113.7", "1", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := containers.SaveServerConfig(dir, containers.ServerConfig{Domain: "pb.example.test", Email: "ops@example.test", TLS: containers.TLSACME, OverDNS: true,
		Images: containers.ServerImages{Server: "example.test/server:1", Proxy: "caddy:2"}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir()) // no docker: the containers do not start, which this does not wait for
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan struct{})
	go func() { _ = serve(ctx, dir, io.Discard, nil); close(served) }()
	defer func() { cancel(); <-served }() // it reads what the next test changes
	select {
	case names := <-asked:
		if !slices.Equal(names, []string{"api.pb.example.test"}) {
			t.Fatalf("asked for %q", names)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the service never asked for the certificate")
	}
}
