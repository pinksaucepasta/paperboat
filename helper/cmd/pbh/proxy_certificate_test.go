package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/installation"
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

// A part on a machine of its own takes the name that the settings of the server's machine give it.
func TestAMachineFollowsTheNamesOfItsCertificate(t *testing.T) {
	applied := 0
	before := applyApart
	applyApart = func(context.Context, ...string) error { applied++; return nil }
	t.Cleanup(func() { applyApart = before })
	given := map[string]string{}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/selfhost/installation/pages" {
			t.Errorf("asked for %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"settings": given}})
	}))
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13}
	server.StartTLS()
	defer server.Close()
	dir, ca := t.TempDir(), filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := containers.PagesConfig("https://api.boat.example.test", containers.ServerImages{Proxy: "caddy:2"}, true, false, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := containers.SavePages(dir, c, ""); err != nil {
		t.Fatal(err)
	}
	public, key, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		names         []string
		taking        []installation.Part
		domain, files string // what the server hands out
		apply, again  bool
	}{
		{[]string{"s3.boat.example.test"}, nil, "boat.example.test", "", false, false},
		{[]string{"app.boat.example.test", "s3.boat.example.test"}, nil, "boat.example.test", "", false, false}, // it is getting a part
		{[]string{"files.example.org"}, []installation.Part{installation.Storage}, "boat.example.test", "files.example.org", false, false},
		{[]string{"files.example.org"}, nil, "", "", false, false},                 // a server without a settings file
		{[]string{"files.example.org"}, nil, "boat.example.test", "", false, true}, // its apply is not done yet
		{[]string{"files.example.org"}, nil, "boat.example.test", "files.example.org", true, true},
	} {
		given = map[string]string{installation.BaseDomain: step.domain, installation.StorageHost: step.files}
		machine, err := json.Marshal(containers.Machine{ID: installation.IDOf(public), Key: key, ServerURL: server.URL, ControlCA: ca, Taking: step.taking})
		if err != nil {
			t.Fatal(err)
		}
		template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: step.names, NotAfter: time.Now().Add(time.Hour)}
		der, err := x509.CreateCertificate(rand.Reader, template, template, &signer.PublicKey, signer)
		if err != nil {
			t.Fatal(err)
		}
		if err := containers.WritePrivateFile(filepath.Join(dir, "machine.json"), machine); err != nil {
			t.Fatal(err)
		}
		if err := containers.WritePrivateFile(filepath.Join(containers.ProxyCertificateDir(dir), containers.ProxyCertificateFile), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})); err != nil {
			t.Fatal(err)
		}
		applied = 0
		if err := followNames(t.Context(), dir); (err != nil) != step.again || (applied == 1) != step.apply {
			t.Errorf("%q: applied %d times, %v", step.names, applied, err)
		}
	}
}
