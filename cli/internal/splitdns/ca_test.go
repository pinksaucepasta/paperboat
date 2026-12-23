package splitdns

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLocalCAAndCertificateGeneration(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "pb-ca-test-*")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	ca, err := LoadOrCreateConstrainedCA(tempDir, testBrowserDomain)
	if err != nil {
		t.Fatalf("LoadOrCreateCA failed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(tempDir, "rootCA.pem")); err != nil {
		t.Fatalf("rootCA.pem not found: %v", err)
	}

	domains := []string{"homelab.local.example.test", "*.homelab.local.example.test", "3000.homelab.local.example.test"}
	certPEM, keyPEM, err := ca.IssueCertificate(domains)
	if err != nil {
		t.Fatalf("IssueCertificate failed: %v", err)
	}

	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("X509KeyPair failed: %v", err)
	}

	// Verify certificate validation with the CA cert pool
	roots := x509.NewCertPool()
	if ok := roots.AppendCertsFromPEM(ca.CertPEM()); !ok {
		t.Fatalf("failed to append root CA to cert pool")
	}

	parsedLeaf, err := x509.ParseCertificate(tlsCert.Certificate[0])
	if err != nil {
		t.Fatalf("ParseCertificate leaf failed: %v", err)
	}

	opts := x509.VerifyOptions{
		Roots:   roots,
		DNSName: "3000.homelab.local.example.test",
	}
	if _, err := parsedLeaf.Verify(opts); err != nil {
		t.Fatalf("leaf cert failed verification for 3000.homelab.pprbt: %v", err)
	}

	opts.DNSName = "homelab.local.example.test"
	if _, err := parsedLeaf.Verify(opts); err != nil {
		t.Fatalf("leaf cert failed verification for homelab.pprbt: %v", err)
	}
}

func TestLoadOrCreateCARejectsExpiringRootWithoutRotation(t *testing.T) {
	dir := t.TempDir()
	ca, err := LoadOrCreateConstrainedCA(dir, testBrowserDomain)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(42), Subject: pkix.Name{CommonName: "expiring Paperboat root"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(12 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		PermittedDNSDomainsCritical: true, PermittedDNSDomains: []string{".local.example.test"},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &ca.caKey.PublicKey, ca.caKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rootCA.pem")
	expiring := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err = os.WriteFile(path, expiring, 0644); err != nil {
		t.Fatal(err)
	}
	_, err = LoadOrCreateConstrainedCA(dir, testBrowserDomain)
	if err == nil || !strings.Contains(err.Error(), "reinstall Paperboat to renew local HTTPS trust") {
		t.Fatalf("expected actionable expiry recovery error, got %v", err)
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil || !bytes.Equal(after, expiring) {
		t.Fatalf("expiring trust root was changed: read=%v", readErr)
	}
}

func TestIssueCertificateRejectsRootThatCannotOutliveLeaf(t *testing.T) {
	ca, err := LoadOrCreateConstrainedCA(t.TempDir(), testBrowserDomain)
	if err != nil {
		t.Fatal(err)
	}
	ca.caCert.NotAfter = time.Now().Add(minimumLeafLifetime / 2)
	if _, _, err = ca.IssueCertificate([]string{"office.local.example.test"}); err == nil || !strings.Contains(err.Error(), "reinstall Paperboat to renew local HTTPS trust") {
		t.Fatalf("expected actionable root expiry error, got %v", err)
	}
}

func TestIssueCertificateClampsLeafToRootValidity(t *testing.T) {
	ca, err := LoadOrCreateConstrainedCA(t.TempDir(), testBrowserDomain)
	if err != nil {
		t.Fatal(err)
	}
	ca.caCert.NotAfter = time.Now().UTC().Truncate(time.Second).Add(7 * 24 * time.Hour)
	certPEM, _, err := ca.IssueCertificate([]string{"office.local.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(certPEM)
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if !leaf.NotAfter.Equal(ca.caCert.NotAfter) || leaf.NotBefore.Before(ca.caCert.NotBefore) {
		t.Fatalf("leaf validity %s..%s outside root %s..%s", leaf.NotBefore, leaf.NotAfter, ca.caCert.NotBefore, ca.caCert.NotAfter)
	}
}

func TestLoadOrCreateCAPreservesPartialOrMismatchedTrust(t *testing.T) {
	firstDir := t.TempDir()
	first, err := LoadOrCreateConstrainedCA(firstDir, testBrowserDomain)
	if err != nil {
		t.Fatal(err)
	}
	certBefore, _ := os.ReadFile(filepath.Join(firstDir, "rootCA.pem"))
	if err = os.Remove(filepath.Join(firstDir, "rootCA-key.pem")); err != nil {
		t.Fatal(err)
	}
	if _, err = LoadOrCreateConstrainedCA(firstDir, testBrowserDomain); err == nil {
		t.Fatal("partial CA was silently replaced")
	}
	certAfter, _ := os.ReadFile(filepath.Join(firstDir, "rootCA.pem"))
	if !bytes.Equal(certBefore, certAfter) {
		t.Fatal("partial CA trust root changed")
	}

	secondDir := t.TempDir()
	if _, err = LoadOrCreateConstrainedCA(secondDir, testBrowserDomain); err != nil {
		t.Fatal(err)
	}
	otherKey, _ := os.ReadFile(filepath.Join(secondDir, "rootCA-key.pem"))
	if err = os.WriteFile(filepath.Join(firstDir, "rootCA-key.pem"), otherKey, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = LoadOrCreateConstrainedCA(firstDir, testBrowserDomain); err == nil {
		t.Fatal("mismatched CA pair was accepted")
	}
	_ = first
}

func TestLoadOrCreateConstrainedCARejectsAnotherDomain(t *testing.T) {
	dir := t.TempDir()
	ca, err := LoadOrCreateConstrainedCA(dir, testBrowserDomain)
	if err != nil {
		t.Fatal(err)
	}
	if !ca.caCert.PermittedDNSDomainsCritical || len(ca.caCert.PermittedDNSDomains) != 1 || ca.caCert.PermittedDNSDomains[0] != testBrowserDomain {
		t.Fatalf("constraints=%v critical=%v", ca.caCert.PermittedDNSDomains, ca.caCert.PermittedDNSDomainsCritical)
	}
	if _, err := LoadOrCreateConstrainedCA(dir, "devbox"); err == nil {
		t.Fatal("constrained root was reused for a different suffix")
	}
}

// reg-a/reg-b (the test host, load 24-46 on 4 cores), 2026-11-12: after a guard reset the daemon re-issues every machine's
// browser leaf inside one 15 s reconcile; each RSA-2048 keygen took seconds there, the guard call hit its 5 s
// deadline and local access never came back. Leaves use P-256, whose keygen is microseconds.
func TestIssuedLeafUsesAP256Key(t *testing.T) {
	ca, err := LoadOrCreateConstrainedCA(t.TempDir(), testBrowserDomain)
	if err != nil {
		t.Fatal(err)
	}
	leafPEM, keyPEM, err := ca.IssueCertificate([]string{"*.laptop." + testBrowserDomain})
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(leafPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	key, ok := pair.PrivateKey.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		t.Fatalf("leaf key is %T, want a P-256 ECDSA key", pair.PrivateKey)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if leaf.KeyUsage != x509.KeyUsageDigitalSignature || leaf.CheckSignatureFrom(ca.caCert) != nil {
		t.Fatalf("leaf key usage %v or signature is wrong", leaf.KeyUsage)
	}
}

func TestDomainConstrainedCAIssuesTheBareDomainOnly(t *testing.T) {
	ca, err := LoadOrCreateConstrainedCA(t.TempDir(), testBrowserDomain)
	if err != nil {
		t.Fatal(err)
	}
	leafPEM, _, err := ca.IssueCertificate([]string{testBrowserDomain})
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(leafPEM)
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.caCert)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: testBrowserDomain}); err != nil {
		t.Fatalf("bare-domain leaf does not verify: %v", err)
	}
	subPEM, _, err := ca.IssueCertificate([]string{"*.laptop." + testBrowserDomain})
	if err != nil {
		t.Fatal(err)
	}
	subBlock, _ := pem.Decode(subPEM)
	sub, err := x509.ParseCertificate(subBlock.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sub.Verify(x509.VerifyOptions{Roots: roots, DNSName: "3000.laptop." + testBrowserDomain}); err != nil {
		t.Fatalf("port leaf does not verify against the domain-constrained CA: %v", err)
	}
	for _, outside := range []string{"example.test", "evil" + testBrowserDomain, "x.example.test"} {
		if _, _, err := ca.IssueCertificate([]string{outside}); err == nil {
			t.Fatalf("issued %q outside the namespace", outside)
		}
	}
}

// The computer's root signs for each domain it is asked for, and every name must be that domain's.
func TestRootSignsOneDomainAtATime(t *testing.T) {
	dir := t.TempDir()
	ca, err := LoadOrCreateRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	root := ca.caCert
	if !root.IsCA || !root.MaxPathLenZero || root.MaxPathLen != 0 || len(root.PermittedDNSDomains) != 0 || len(root.ExtKeyUsage) != 1 || root.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Fatalf("root path length %d, limits %v, key usage %v", root.MaxPathLen, root.PermittedDNSDomains, root.ExtKeyUsage)
	}
	roots := x509.NewCertPool()
	roots.AddCert(root)
	for _, domain := range []string{testBrowserDomain, "home.example.net"} {
		leafPEM, _, err := ca.IssueCertificateFor(domain, []string{"laptop." + domain, "*.laptop." + domain})
		if err != nil {
			t.Fatal(err)
		}
		block, _ := pem.Decode(leafPEM)
		leaf, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "3000.laptop." + domain}); err != nil {
			t.Fatalf("%s: %v", domain, err)
		}
		if life := time.Until(leaf.NotAfter); life > 48*time.Hour {
			t.Fatalf("leaf lives %s", life)
		}
	}
	for domain, name := range map[string]string{"home.example.net": "example.net", testBrowserDomain: "laptop.home.example.net", "": "laptop.example.net", "com": "example.com"} {
		if _, _, err := ca.IssueCertificateFor(domain, []string{name}); err == nil {
			t.Fatalf("issued %q for %q", name, domain)
		}
	}
	if _, _, err := ca.IssueCertificateFor("home.example.net", []string{"laptop.home.example.net", "auth.example.com"}); err == nil {
		t.Fatal("a second name outside the domain was issued")
	}
	if _, _, err := ca.IssueCertificate([]string{"laptop." + testBrowserDomain}); err == nil {
		t.Fatal("the root signed without a domain")
	}
	again, err := LoadOrCreateRoot(dir)
	if err != nil || !bytes.Equal(again.CertPEM(), ca.CertPEM()) {
		t.Fatalf("a restart replaced the root: %v", err)
	}
	if _, err := LoadOrCreateConstrainedCA(dir, testBrowserDomain); err == nil {
		t.Fatal("the unlimited root was accepted as a limited one")
	}
}
