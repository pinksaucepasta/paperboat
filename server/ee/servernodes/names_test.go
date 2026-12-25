package servernodes

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"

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
		cfg.Certificates.AccountKeyReference = "secret://acme/account"
		cfg.Certificates.DirectoryURL = "https://acme.example.test/directory"
		return cfg
	}
	env := func(values map[string]string) tunnelcert.EnvironmentReferenceSource {
		return tunnelcert.EnvironmentReferenceSource{Prefix: "PAPERBOAT_CERT_SECRET_", LookupEnv: func(k string) (string, bool) { v, ok := values[k]; return v, ok }}
	}
	good := map[string]string{keyEnv: keyPEM}
	if err := checkCertificateSecrets(base(), env(good)); err != nil {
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
		err := checkCertificateSecrets(tc.cfg, env(tc.env))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: want an error naming %s, got %v", name, tc.want, err)
		}
	}
}
