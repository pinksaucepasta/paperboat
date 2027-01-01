package endpointidentity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/clockleeway"
)

const maximumLeafLifetime = 24 * time.Hour

type PeerExpectation struct {
	// RootPublic is retained for the single-key local adapter. New peer
	// verification uses TrustedKeys and the certificate's explicit key ID.
	RootPublic       ed25519.PublicKey
	TrustedKeys      []TrustedKey
	CertificateKeyID string
	Certificate      []byte
	Expected         Expected
}

func NewTLSCertificate(certificate Certificate, rootPublic ed25519.PublicKey, private ed25519.PrivateKey, now time.Time, lifetime time.Duration) (tls.Certificate, error) {
	raw, err := certificate.MarshalBinary()
	if err != nil {
		return tls.Certificate{}, err
	}
	verified, err := Verify(raw, rootPublic, Expected{AccountID: certificate.Claims.AccountID, Role: certificate.Claims.Role, EndpointID: certificate.Claims.EndpointID, Generation: certificate.Claims.Generation}, now)
	if err != nil {
		return tls.Certificate{}, err
	}
	if len(private) != ed25519.PrivateKeySize || !bytes.Equal(private.Public().(ed25519.PublicKey), verified.Claims.QUICPublicKey) {
		return tls.Certificate{}, errors.New("QUIC private key does not match endpoint certificate")
	}
	if lifetime <= 0 || lifetime > maximumLeafLifetime {
		return tls.Certificate{}, errors.New("invalid QUIC leaf lifetime")
	}
	notBefore := now.UTC().Add(-clockleeway.Leeway).Truncate(time.Second)
	// The span from the backdated start stays within 24 h: relays and peers refuse a leaf longer than 24 h + 1 min
	// (shared/derpquic authority.go, native owner.go), and a 24 h 15 min leaf was refused everywhere.
	notAfter := now.UTC().Add(lifetime).Truncate(time.Second)
	if limit := notBefore.Add(maximumLeafLifetime); notAfter.After(limit) {
		notAfter = limit
	}
	if notAfter.After(verified.Claims.ExpiresAt) {
		notAfter = verified.Claims.ExpiresAt
	}
	if !notAfter.After(notBefore) {
		return tls.Certificate{}, errors.New("endpoint certificate expires too soon for a QUIC leaf")
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("generate QUIC leaf serial: %w", err)
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: verified.Claims.EndpointID},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, private.Public(), private)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("create QUIC leaf: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("parse QUIC leaf: %w", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: private, Leaf: leaf}, nil
}
