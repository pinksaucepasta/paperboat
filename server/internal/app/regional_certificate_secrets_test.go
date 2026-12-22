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

	"github.com/pinksaucepasta/paperboat/server/internal/auditstream"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
)

// A regional node with a missing or unresolvable DNS token or ACME account key refuses to start and names the
// setting or environment variable to fix, instead of stalling every issuance.
func TestRegionalNodeRefusesToStartWithoutCertificateSecrets(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	tokenEnv, _ := tunnelcert.EnvironmentReferenceName("PAPERBOAT_CERT_SECRET_", "secret://cloudflare/dns")
	keyEnv, _ := tunnelcert.EnvironmentReferenceName("PAPERBOAT_CERT_SECRET_", "secret://acme/account")
	base := func() config.Config {
		cfg := config.Default()
		cfg.RegionalDomain = "regions.example.test"
		cfg.Certificates.DNSTokenReference = "secret://cloudflare/dns"
		cfg.Certificates.AccountKeyReference = "secret://acme/account"
		cfg.Certificates.DirectoryURL = "https://acme.example.test/directory"
		return cfg
	}
	env := func(values map[string]string) tunnelcert.EnvironmentReferenceSource {
		return tunnelcert.EnvironmentReferenceSource{Prefix: "PAPERBOAT_CERT_SECRET_", LookupEnv: func(k string) (string, bool) { v, ok := values[k]; return v, ok }}
	}
	good := map[string]string{tokenEnv: "cloudflare-token-for-tests", keyEnv: keyPEM}
	if err := checkRegionalCertificateSecrets(base(), env(good)); err != nil {
		t.Fatalf("complete settings refused: %v", err)
	}
	noToken := base()
	noToken.Certificates.DNSTokenReference = ""
	for name, tc := range map[string]struct {
		cfg  config.Config
		env  map[string]string
		want string
	}{
		"no token reference": {noToken, good, "PAPERBOAT_CERTIFICATES_DNS_TOKEN_REFERENCE"},
		"token missing":      {base(), map[string]string{keyEnv: keyPEM}, tokenEnv},
		"key missing":        {base(), map[string]string{tokenEnv: "t"}, keyEnv},
		"key not a key":      {base(), map[string]string{tokenEnv: "t", keyEnv: "-----BEGIN not a key"}, keyEnv},
	} {
		err := checkRegionalCertificateSecrets(tc.cfg, env(tc.env))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: want an error naming %s, got %v", name, tc.want, err)
		}
	}
}

// Propagation is checked at the closest enclosing zone's nameservers: a challenge name below the zone apex walks
// up to the zone that has NS records.
func TestAuthoritativeResolverFindsTheEnclosingZoneNameservers(t *testing.T) {
	asked := []string{}
	r := authoritativeResolver{lookupNS: func(_ context.Context, name string) ([]*net.NS, error) {
		asked = append(asked, name)
		if name == "example.test" {
			return []*net.NS{{Host: "ns1.example.test."}, {Host: "ns2.example.test."}}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}}
	servers, err := r.nameservers(context.Background(), "_acme-challenge.regions.example.test")
	if err != nil || strings.Join(servers, ",") != "ns1.example.test,ns2.example.test" {
		t.Fatalf("servers %v %v", servers, err)
	}
	if strings.Join(asked, ",") != "_acme-challenge.regions.example.test,regions.example.test,example.test" {
		t.Fatalf("walk %v", asked)
	}
	if _, err := r.nameservers(context.Background(), "nothing.invalid"); err == nil {
		t.Fatal("a name with no enclosing zone returned nameservers")
	}
}

// Whoever owns a custom domain chooses its nameservers, so one on a private address is not asked.
func TestAuthoritativeResolverAsksOnlyPublicNameservers(t *testing.T) {
	r := authoritativeResolver{lookupNS: func(context.Context, string) ([]*net.NS, error) {
		return []*net.NS{{Host: "127.0.0.1."}}, nil
	}}
	if _, err := r.LookupTXT(t.Context(), "_acme-challenge.example.test"); err == nil || !strings.Contains(err.Error(), auditstream.ErrPrivateAddress.Error()) {
		t.Fatalf("a nameserver on this server's network was asked: %v", err)
	}
}
