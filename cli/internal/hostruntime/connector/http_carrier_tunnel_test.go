package connector

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"testing"
	"time"
)

// A pinned handshake that meets a company CA's re-signed certificate is reported as TLS inspection only when that
// chain verifies under the roots the machine trusts; the pin itself still refuses it.
func TestNoteTLSInspectionNeedsAChainTheMachineTrusts(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "company inspection CA"}, DNSNames: []string{"edge.example.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	inspector, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0") // a socket, not net.Pipe: the client's alert must not wait on the server's flight
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		server, err := listener.Accept()
		if err != nil {
			return
		}
		defer server.Close()
		_ = server.SetDeadline(time.Now().Add(10 * time.Second))
		_ = tls.Server(server, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}).Handshake()
	}()
	client, err := net.DialTimeout("tcp", listener.Addr().String(), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(10 * time.Second))
	pinned := x509.NewCertPool() // the edge's own chain: not the inspector's
	handshakeErr := tls.Client(client, &tls.Config{ServerName: "edge.example.test", RootCAs: pinned, MinVersion: tls.VersionTLS13}).Handshake()
	if handshakeErr == nil {
		t.Fatal("the pinned handshake accepted the inspector's certificate")
	}
	failure := &HTTPCarrierFailure{Stage: "round_trip", Cause: errors.Join(ErrDataCarrierTLS, handshakeErr)}
	companyRoots := x509.NewCertPool()
	companyRoots.AddCert(inspector)
	if !noteTLSInspection(failure, "edge.example.test", "", companyRoots) {
		t.Fatal("a chain the machine trusts was not reported as inspection")
	}
	if noteTLSInspection(failure, "other.example.test", "", companyRoots) {
		t.Fatal("a chain for another name was reported as inspection")
	}
	if noteTLSInspection(failure, "edge.example.test", "", x509.NewCertPool()) {
		t.Fatal("an untrusted chain was reported as inspection")
	}
	if noteTLSInspection(&HTTPCarrierFailure{Stage: "round_trip", Cause: errors.New("connection refused")}, "edge.example.test", "", companyRoots) {
		t.Fatal("a failure without a certificate was reported as inspection")
	}
}
