package installation

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/shared/certrenewal"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// fakeAuthority signs what it is asked, or fails.
type fakeAuthority struct {
	key    *ecdsa.PrivateKey
	now    func() time.Time
	fail   error
	orders [][]string
}

func (a *fakeAuthority) IssueDNS01CSR(_ context.Context, domain tunnelcert.Domain, names []string, csr []byte) (tunnelcert.CertificateBundle, error) {
	a.orders = append(a.orders, names)
	if err := domain.Validate(); err != nil {
		return tunnelcert.CertificateBundle{}, err
	}
	if a.fail != nil {
		return tunnelcert.CertificateBundle{}, a.fail
	}
	request, err := x509.ParseCertificateRequest(csr)
	if err != nil {
		return tunnelcert.CertificateBundle{}, err
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(int64(len(a.orders))), DNSNames: names, NotBefore: a.now().Add(-time.Hour), NotAfter: a.now().Add(90 * 24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, request.PublicKey, a.key)
	if err != nil {
		return tunnelcert.CertificateBundle{}, err
	}
	return tunnelcert.CertificateBundle{CertificatePEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), NotAfter: template.NotAfter}, nil
}

func newRequest(t *testing.T, curve elliptic.Curve, names ...string) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: names}, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
}

// Each machine gets one certificate for exactly the names of its parts, with a key that never left it, and keeps the one it has
// while the next is ordered.
func TestEachMachineGetsACertificateForItsOwnNamesOnPostgres(t *testing.T) {
	ctx, machines := machinesOnPostgres(t)
	now := time.Now().UTC().Truncate(time.Second).Add(time.Minute) // later than every request below
	machines.Now = func() time.Time { return now }
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	authority := &fakeAuthority{key: key, now: machines.Now}
	c := &Certificates{Store: machines.Store, Machines: machines, Issuer: authority, Renewals: certrenewal.New("", nil),
		Names: Names{installation.Server: "api.example.test", installation.Console: "app.example.test", installation.Admin: "admin.example.test"}}
	rack, stranger := newTestMachine(t), newTestMachine(t)
	if _, err := machines.Store.Pool().Exec(ctx, `INSERT INTO paperboat.installation_machines(machine_id,name,parts,public_key) VALUES($1,'rack',ARRAY['console','node'],$2)`, rack.id, []byte(rack.key.Public().(ed25519.PublicKey))); err != nil {
		t.Fatal(err)
	}
	ask := func(m testMachine, request string) (Certificate, error) {
		body, _ := json.Marshal(CertificateRequest{Request: request})
		at := now
		now = time.Now() // the signature carries the real time
		defer func() { now = at }()
		return c.Certificate(ctx, m.request("/v1/selfhost/installation/certificate", body), body)
	}
	sync := func(orders int) {
		t.Helper()
		if err := c.Sync(ctx); err != nil && authority.fail == nil {
			t.Fatal(err)
		}
		if len(authority.orders) != orders {
			t.Fatalf("orders %v, want %d", authority.orders, orders)
		}
	}

	if _, err := ask(stranger, ""); !errors.Is(err, installation.ErrSignature) {
		t.Fatalf("a stranger: %v", err)
	}
	if got, err := ask(rack, ""); err != nil || !slices.Equal(got.Names, []string{"app.example.test"}) || got.CertificatePEM != "" {
		t.Fatalf("names %+v, %v", got, err)
	}
	for _, names := range [][]string{{"api.example.test"}, {"app.example.test", "api.example.test"}, {"*.example.test"}, nil} {
		if _, err := ask(rack, newRequest(t, elliptic.P256(), names...)); !errors.Is(err, ErrCertificateNames) {
			t.Errorf("a request for %v: %v", names, err)
		}
	}
	for _, bad := range []string{"text", newRequest(t, elliptic.P224(), "app.example.test"), newRequest(t, elliptic.P256(), "app.example.test") + "more"} {
		if _, err := ask(rack, bad); !errors.Is(err, ErrMachine) {
			t.Errorf("%.30q: %v", bad, err)
		}
	}
	sync(0)

	// A failed order waits; the next one succeeds and the answer carries the certificate.
	first := newRequest(t, elliptic.P256(), "app.example.test")
	if got, err := ask(rack, first); err != nil || got.CertificatePEM != "" {
		t.Fatalf("%+v, %v", got, err)
	}
	authority.fail = tunnelcert.ErrIssuerUnavailable
	sync(1)
	sync(1)
	authority.fail = nil
	now = now.Add(2 * time.Minute)
	sync(2)
	got, err := ask(rack, first)
	leaf, _ := certrenewal.Leaf([]byte(got.CertificatePEM))
	if err != nil || leaf == nil || !slices.Equal(leaf.DNSNames, []string{"app.example.test"}) || got.ExpiresAt == nil || !got.ExpiresAt.Equal(leaf.NotAfter) {
		t.Fatalf("%+v, %v", got, err)
	}
	now = now.Add(2 * time.Hour)
	sync(2) // not due

	// A new key for the same names has no certificate yet, and is not ordered twice within the hour.
	second := newRequest(t, elliptic.P256(), "app.example.test")
	if got, err := ask(rack, second); err != nil || got.CertificatePEM != "" {
		t.Fatalf("the certificate of another key: %+v, %v", got, err)
	}
	sync(3)
	if _, err := ask(rack, newRequest(t, elliptic.P256(), "app.example.test")); err != nil {
		t.Fatal(err)
	}
	sync(3)
	// Another part brings another name: ordered at once.
	if _, err := machines.Store.Pool().Exec(ctx, `UPDATE paperboat.installation_machines SET parts=ARRAY['admin','console','node'] WHERE machine_id=$1`, rack.id); err != nil {
		t.Fatal(err)
	}
	both := newRequest(t, elliptic.P256(), "app.example.test", "admin.example.test")
	if _, err := ask(rack, both); err != nil {
		t.Fatal(err)
	}
	sync(4)
	if got, err := ask(rack, both); err != nil || got.CertificatePEM == "" {
		t.Fatalf("%+v, %v", got, err)
	}
	// Due for renewal: the same request again, and the old certificate stays until the new one is there.
	now = now.Add(80 * 24 * time.Hour)
	authority.fail = tunnelcert.ErrIssuerUnavailable
	sync(5)
	kept, err := ask(rack, both)
	if err != nil || kept.CertificatePEM == "" {
		t.Fatalf("the certificate in use is gone: %+v, %v", kept, err)
	}
	authority.fail, now = nil, now.Add(2*time.Minute)
	sync(6)
	if renewed, err := ask(rack, both); err != nil || renewed.CertificatePEM == kept.CertificatePEM {
		t.Fatalf("not renewed: %v", err)
	}
}
