//go:build linux || darwin || windows

package machineguard

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"net"
	"testing"
	"time"
)

type certificateConnection struct{ identity string }

func (c *certificateConnection) Identity() (string, error)         { return c.identity, nil }
func (c *certificateConnection) Receive() (request, error)         { return request{}, net.ErrClosed }
func (c *certificateConnection) Send(response, net.Listener) error { return nil }
func (c *certificateConnection) Close() error                      { return nil }
func certificateGuard(t *testing.T) (*guardServer, *certificateConnection) {
	t.Helper()
	ca, err := splitdns.LoadOrCreateRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	owner := &certificateConnection{identity: "owner"}
	return &guardServer{cfg: Config{StateDir: testStateDir(t)}, ca: ca, trustReady: true, connections: map[controlConn]string{owner: "owner"}, aliases: map[controlConn]map[string]string{owner: {"3000.laptop.local.example.test": splitdns.BrowserGatewayHostname}}, leases: map[string]*guardedLease{"gateway": {hostname: splitdns.BrowserGatewayHostname, ip: splitdns.BrowserGatewayIP, port: 443, uid: "owner", owner: owner}}}, owner
}
func TestCertificateRequiresExactAliasAndGatewayOwnership(t *testing.T) {
	g, owner := certificateGuard(t)
	var published []byte
	g.publishCRL = func(der []byte) error { published = der; return nil }
	bundle, err := g.certificate(t.Context(), owner, "owner", "3000.laptop.local.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(published, bundle.RevocationListDER) {
		t.Fatal("the leaf was handed out before its revocation list was published")
	}
	base, err := g.certificate(t.Context(), owner, "owner", "laptop.local.example.test")
	if err != nil || base != bundle {
		t.Fatal("base and port did not reuse alias wildcard")
	}
	leafKey, err := tls.X509KeyPair(bundle.CertificatePEM, bundle.PrivateKeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(leafKey.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"laptop.local.example.test", "3000.laptop.local.example.test"} {
		if leaf.VerifyHostname(host) != nil {
			t.Fatalf("leaf lacks %s", host)
		}
	}
	rootBlock, _ := pem.Decode(bundle.RootCAPEM)
	if _, err := splitdns.ValidateCRL(rootBlock.Bytes, bundle.RevocationListDER, time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(leaf.CRLDistributionPoints) != 1 || leaf.CRLDistributionPoints[0] != "http://127.100.0.1"+splitdns.CRLPath(rootBlock.Bytes) {
		t.Fatal("missing numeric-loopback CRL distribution point")
	}
	foreign := &certificateConnection{identity: "other"}
	for _, tc := range []struct {
		conn        controlConn
		owner, host string
	}{{foreign, "other", "3000.laptop.local.example.test"}, {owner, "other", "3000.laptop.local.example.test"}, {owner, "owner", "5173.laptop.local.example.test"}, {owner, "owner", "other.local.example.test"}, {owner, "owner", "*.laptop.local.example.test"}, {owner, "owner", "3000.laptop.local.example.test.evil"}, {owner, "owner", splitdns.BrowserGatewayHostname}} {
		if _, err := g.certificate(t.Context(), tc.conn, tc.owner, tc.host); err == nil {
			t.Fatalf("unauthorized certificate: %s", tc.host)
		}
	}
	g.leases["gateway"].port = 80
	if _, err := g.certificate(t.Context(), owner, "owner", "laptop.local.example.test"); err == nil {
		t.Fatal("cached certificate bypassed gateway withdrawal")
	}
}
func TestCertificateCachePrunesWithdrawnAliasesAndRefreshesCRL(t *testing.T) {
	g, owner := certificateGuard(t)
	original, err := g.certificate(t.Context(), owner, "owner", "3000.laptop.local.example.test")
	if err != nil {
		t.Fatal(err)
	}
	cached := g.certificates[owner]["laptop.local.example.test"]
	cached.renewAt = time.Now().Add(-time.Second)
	g.certificates[owner]["laptop.local.example.test"] = cached
	next, err := g.certificate(t.Context(), owner, "owner", "laptop.local.example.test")
	if err != nil || next == original {
		t.Fatal("expired CRL cache was not refreshed")
	}
	delete(g.aliases[owner], "3000.laptop.local.example.test")
	g.pruneCertificates(owner, "owner")
	if len(g.certificates[owner]) != 0 {
		t.Fatal("withdrawn alias retained leaf cache")
	}
}
func TestCertificateWaitCancelsWithoutBlockingRegistry(t *testing.T) {
	g := &guardServer{cfg: Config{StateDir: testStateDir(t)}, certificateGate: make(chan struct{}, 1)}
	g.certificateGate <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := g.certificate(ctx, &certificateConnection{}, "owner", "laptop.local.example.test"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if !g.mu.TryLock() {
		t.Fatal("canceled signing held registry")
	}
	g.mu.Unlock()
}

func TestCertificateForTheBareDomainNeedsOnlyTheOwnedGateway(t *testing.T) {
	g, owner := certificateGuard(t)
	bundle, err := g.certificate(t.Context(), owner, "owner", "local.example.test")
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(bundle.CertificatePEM, bundle.PrivateKeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if leaf.VerifyHostname("local.example.test") != nil || len(leaf.DNSNames) != 1 {
		t.Fatalf("bare-domain leaf names %v", leaf.DNSNames)
	}
	rootBlock, _ := pem.Decode(bundle.RootCAPEM)
	root, err := x509.ParseCertificate(rootBlock.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(root)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "local.example.test"}); err != nil {
		t.Fatalf("bare-domain leaf does not chain: %v", err)
	}
	foreign := &certificateConnection{identity: "other"}
	if _, err := g.certificate(t.Context(), foreign, "other", "local.example.test"); err == nil {
		t.Fatal("a connection without the gateway got the bare-domain certificate")
	}
	if _, err := g.certificate(t.Context(), owner, "owner", "example.test"); err == nil {
		t.Fatal("a name above the domain was issued")
	}
	g.leases["gateway"].port = 80
	if _, err := g.certificate(t.Context(), owner, "owner", "local.example.test"); err == nil {
		t.Fatal("the bare-domain certificate outlived the gateway")
	}
}

// An app on another device is served under its short name, its device's and its full name, and under no other.
func TestCertificatesOfAnAppOnAnotherDevice(t *testing.T) {
	g, owner := certificateGuard(t)
	names := []string{"blog.local.example.test", "blog.nas.local.example.test", "blog.nas.laptop.local.example.test"}
	for _, name := range names {
		g.aliases[owner][name] = splitdns.BrowserGatewayHostname
	}
	for _, name := range names {
		bundle, err := g.certificate(t.Context(), owner, "owner", name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		block, _ := pem.Decode(bundle.CertificatePEM)
		if leaf, err := x509.ParseCertificate(block.Bytes); err != nil || leaf.VerifyHostname(name) != nil {
			t.Errorf("the certificate for %s does not cover it (%v)", name, err)
		}
	}
	for _, name := range []string{"other.nas.laptop.local.example.test", "x.blog.nas.laptop.local.example.test"} {
		if _, err := g.certificate(t.Context(), owner, "owner", name); err == nil {
			t.Errorf("a certificate for %s, which nothing serves", name)
		}
	}
}

// What the coordinator registers for an offline machine (443.<machine>, *.<machine> and a short name) is enough for its certificate, and for no
// other name's.
func TestCertificateOfAnOfflineMachine(t *testing.T) {
	g, owner := certificateGuard(t)
	g.reserved.Names = map[string]string{}
	if err := g.replaceAliases(t.Context(), owner, "owner", map[string]string{"443.attic.local.example.test": splitdns.BrowserGatewayHostname, "*.attic.local.example.test": "443.attic.local.example.test", "wiki.local.example.test": splitdns.BrowserGatewayHostname}); err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{"attic.local.example.test": true, "443.nas.attic.local.example.test": true, "wiki.local.example.test": true, "laptop.local.example.test": false} {
		if _, err := g.certificate(t.Context(), owner, "owner", host); (err == nil) != want {
			t.Errorf("%s: %v", host, err)
		}
	}
}
