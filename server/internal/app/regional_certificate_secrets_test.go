package app

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
)

// A regional node with a missing or unresolvable ACME account key refuses to start and names the
// setting or environment variable to fix, instead of stalling every issuance.
func TestRegionalNodeRefusesToStartWithoutCertificateSecrets(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	keyEnv, _ := tunnelcert.EnvironmentReferenceName("PAPERBOAT_CERT_SECRET_", "secret://acme/account")
	base := func() config.Config {
		cfg := config.Default()
		cfg.RegionalDomain = "regions.example.test"
		cfg.Certificates.AccountKeyReference = "secret://acme/account"
		cfg.Certificates.DirectoryURL = "https://acme.example.test/directory"
		return cfg
	}
	env := func(values map[string]string) tunnelcert.EnvironmentReferenceSource {
		return tunnelcert.EnvironmentReferenceSource{Prefix: "PAPERBOAT_CERT_SECRET_", LookupEnv: func(k string) (string, bool) { v, ok := values[k]; return v, ok }}
	}
	good := map[string]string{keyEnv: keyPEM}
	if err := checkRegionalCertificateSecrets(base(), env(good)); err != nil {
		t.Fatalf("complete settings refused: %v", err)
	}
	noKey := base()
	noKey.Certificates.AccountKeyReference = ""
	for name, tc := range map[string]struct {
		cfg  config.Config
		env  map[string]string
		want string
	}{
		"no key reference": {noKey, good, "PAPERBOAT_CERTIFICATES_ACCOUNT_KEY_REFERENCE"},
		"key missing":      {base(), nil, keyEnv},
		"key not a key":    {base(), map[string]string{keyEnv: "-----BEGIN not a key"}, keyEnv},
	} {
		err := checkRegionalCertificateSecrets(tc.cfg, env(tc.env))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: want an error naming %s, got %v", name, tc.want, err)
		}
	}
}

// Propagation is asked at the nameservers of the zone that holds the name, also when they are on a private network.
func TestAuthoritativeResolverAsksTheZonesNameservers(t *testing.T) {
	var asked []string
	r := authoritativeResolver{lookupNS: func(_ context.Context, name string) ([]*net.NS, error) {
		asked = append(asked, name)
		if name == "example.test." {
			return []*net.NS{{Host: "127.0.0.1."}}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := r.LookupTXT(ctx, "_acme-challenge.regions.example.test"); err == nil {
		t.Fatal("a nameserver that does not run answered")
	}
	if strings.Join(asked, ",") != "_acme-challenge.regions.example.test.,regions.example.test.,example.test." {
		t.Fatalf("walk %v", asked)
	}
}
