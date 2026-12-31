// Package devstack starts Paperboat's parts for people who work on it: the end-to-end tests (server/ee/e2e) and `make dev`
// (server/cmd/paperboat-dev) make their certificates, accounts, node and builds here, in one way. No released program contains
// it (TestNoReleaseContainsTheDevelopmentSetup).
package devstack

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
)

// CA is a certificate authority for one domain and what is under it: whoever trusts it trusts it for no other name.
type CA struct {
	Path        string // its certificate, PEM
	certificate *x509.Certificate
	key         *ecdsa.PrivateKey
}

const (
	caLifetime   = 5 * 365 * 24 * time.Hour
	leafLifetime = 80 * 24 * time.Hour // under the 90 days the server takes
)

// OpenCA reads the authority in directory (ca.pem, ca.key), or makes it for domain.
func OpenCA(directory, domain string) (*CA, error) {
	path, keyPath := filepath.Join(directory, "ca.pem"), filepath.Join(directory, "ca.key")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if err := makeCA(path, keyPath, domain); err != nil {
			return nil, fmt.Errorf("make the development certificate authority: %w", err)
		}
	}
	certificatePEM, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, err
	}
	certificateBlock, _ := pem.Decode(certificatePEM)
	keyBlock, _ := pem.Decode(keyPEM)
	if certificateBlock == nil || keyBlock == nil {
		return nil, fmt.Errorf("%s or %s is not PEM", path, keyPath)
	}
	certificate, err := x509.ParseCertificate(certificateBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if !slices.Contains(certificate.PermittedDNSDomains, domain) {
		return nil, fmt.Errorf("%s was made for %s, not for %s: delete %s, then start again and trust the new certificate",
			path, strings.Join(certificate.PermittedDNSDomains, ", "), domain, directory)
	}
	key, err := x509.ParseECPrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", keyPath, err)
	}
	return &CA{Path: path, certificate: certificate, key: key}, nil
}

func makeCA(path, keyPath, domain string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return err
	}
	template := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "Paperboat development " + domain},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(caLifetime), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, PermittedDNSDomainsCritical: true, PermittedDNSDomains: []string{domain}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	// The key first: a ca.pem without its key would never be made again.
	if err := writePEM(keyPath, "EC PRIVATE KEY", keyDER); err != nil {
		return err
	}
	return writePEM(path, "CERTIFICATE", der)
}

func writePEM(path, kind string, der []byte) error {
	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600)
}

// Leaf is a server certificate for names and addresses, with its key.
func (c *CA) Leaf(names []string, addresses ...net.IP) (tunnelcert.CertificateBundle, error) {
	var none tunnelcert.CertificateBundle
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return none, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return none, err
	}
	template := &x509.Certificate{SerialNumber: serial, DNSNames: names, IPAddresses: addresses,
		NotBefore: time.Now().Add(-time.Hour).UTC().Truncate(time.Second), NotAfter: time.Now().Add(leafLifetime).UTC().Truncate(time.Second),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, c.certificate, &key.PublicKey, c.key)
	if err != nil {
		return none, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return none, err
	}
	return tunnelcert.CertificateBundle{CertificatePEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		PrivateKeyPEM: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
		Issuer:        c.certificate.Subject.CommonName, NotBefore: template.NotBefore, NotAfter: template.NotAfter}, nil
}

// Issue and the methods below make the CA the issuer of the server's certificate runtime.
func (c *CA) Issue(ctx context.Context, request tunnelcert.IssueRequest) (tunnelcert.CertificateBundle, error) {
	return c.IssueDNS01(ctx, request.Domain)
}

func (c *CA) IssueLeaf(_ context.Context, request tunnelcert.IssueRequest) (tunnelcert.CertificateBundle, error) {
	return c.Leaf([]string{request.LeafHostname})
}

func (c *CA) IssueDNS01(ctx context.Context, domain tunnelcert.Domain) (tunnelcert.CertificateBundle, error) {
	return c.IssueDNS01Names(ctx, domain, []string{domain.Hostname})
}

func (c *CA) IssueDNS01Names(_ context.Context, _ tunnelcert.Domain, names []string) (tunnelcert.CertificateBundle, error) {
	return c.Leaf(names)
}
