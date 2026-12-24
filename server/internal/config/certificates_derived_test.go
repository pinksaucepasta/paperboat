package config

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// certificateInputsDerived are the production certificate names the server now derives or generates.
var certificateInputsDerived = []string{
	"PAPERBOAT_CERTIFICATES_ENABLED", "PAPERBOAT_CERTIFICATES_DIRECTORY_URL", "PAPERBOAT_CERTIFICATES_ISSUER",
	"PAPERBOAT_CERTIFICATES_CAA_RESOLVER", "PAPERBOAT_CERTIFICATES_DNS_PROVIDER", "PAPERBOAT_CERTIFICATES_DNS_SETTINGS",
	"PAPERBOAT_CERTIFICATES_ACCOUNT_KEY_REFERENCE",
	"PAPERBOAT_CERTIFICATES_MASTER_KEY_REFERENCE", "PAPERBOAT_CERTIFICATES_DISTRIBUTION_CREDENTIAL_REFERENCE",
	"PAPERBOAT_CERTIFICATES_OWNER_ID", "PAPERBOAT_SERVER_INSTANCES", "PAPERBOAT_CERTIFICATES_MANAGE_EDGE_WILDCARDS",
}

const dnsSettingsPath = "/run/secrets/dns_settings"

// minimalCertificateEnv is production's environment with only the file of the DNS key for certificates.
func minimalCertificateEnv(t *testing.T) (map[string]string, map[string]string) {
	env, files := productionEnv()
	for _, name := range append(slices.Clone(productionDerived), certificateInputsDerived...) {
		delete(env, name)
	}
	env["PAPERBOAT_DOMAIN"] = "apps-example.test"
	env["PAPERBOAT_STATE_DIRECTORY"] = filepath.Join(t.TempDir(), "state")
	env["PAPERBOAT_CERTIFICATES_DNS_SETTINGS_FILE"] = dnsSettingsPath
	files[dnsSettingsPath] = `{"api_token":"dns-token"}` + "\n"
	return env, files
}

func loadWith(env, files map[string]string) (Config, error) {
	return Load(context.Background(), LoadOptions{
		LookupEnv: func(name string) (string, bool) { v, ok := env[name]; return v, ok },
		ReadFile: func(path string) ([]byte, error) {
			if v, ok := files[path]; ok {
				return []byte(v), nil
			}
			return nil, errors.New("no such file: " + path)
		},
	})
}

func TestProductionCertificatesNeedOnlyTheDNSKey(t *testing.T) {
	env, files := minimalCertificateEnv(t)
	cfg := loadFixture(t, env, files)
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cert, refs := cfg.Certificates, cfg.Secrets.CertificateReferences
	if !cert.Enabled || cert.DirectoryURL != "https://acme-v02.api.letsencrypt.org/directory" || cert.Issuer != "letsencrypt" ||
		cert.DNSProvider != "cloudflare" || cert.CAAResolver == "" || cert.OwnerID == "" {
		t.Fatalf("derived certificate settings: %+v", cert)
	}
	if refs[cert.DistributionCredentialReference] != cfg.Secrets.EdgeControlCredential ||
		len(refs[cert.MasterKeyReference]) < 32 {
		t.Fatal("derived references do not resolve to the edge credential and master key")
	}
	block, _ := pem.Decode([]byte(refs[cert.AccountKeyReference]))
	if block == nil {
		t.Fatal("account key is not PEM")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err != nil {
		t.Fatal(err)
	} else if _, ok := key.(*ecdsa.PrivateKey); !ok {
		t.Fatalf("account key is %T", key)
	}
	dir := env["PAPERBOAT_STATE_DIRECTORY"]
	for _, name := range []string{"acme_account_key", "certificate_master_key", "certificate_owner_id"} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", name, err, info)
		}
	}
	// A second boot reuses every generated value.
	again := loadFixture(t, env, files)
	if !reflect.DeepEqual(cfg.Certificates, again.Certificates) || !reflect.DeepEqual(cfg.Secrets, again.Secrets) {
		t.Fatal("second boot generated new certificate keys")
	}
}

func TestProductionCertificatesKeepExplicitValues(t *testing.T) {
	env, files := minimalCertificateEnv(t)
	explicit := map[string]string{
		"PAPERBOAT_CERTIFICATES_DIRECTORY_URL":                     "https://acme.example.test/directory",
		"PAPERBOAT_CERTIFICATES_ISSUER":                            "example-ca",
		"PAPERBOAT_CERTIFICATES_CAA_RESOLVER":                      "192.0.2.53:53",
		"PAPERBOAT_CERTIFICATES_DNS_PROVIDER":                      "rfc2136",
		"PAPERBOAT_CERTIFICATES_ACCOUNT_KEY_REFERENCE":             "secret://acme/account",
		"PAPERBOAT_CERTIFICATES_MASTER_KEY_REFERENCE":              "secret://paperboat/master",
		"PAPERBOAT_CERTIFICATES_DISTRIBUTION_CREDENTIAL_REFERENCE": "secret://edge/distribution",
		"PAPERBOAT_CERTIFICATES_OWNER_ID":                          "server_01",
	}
	for name, value := range explicit {
		env[name] = value
	}
	cfg := loadFixture(t, env, files)
	cert := cfg.Certificates
	got := []string{cert.DirectoryURL, cert.Issuer, cert.CAAResolver, cert.DNSProvider,
		cert.AccountKeyReference, cert.MasterKeyReference, cert.DistributionCredentialReference, cert.OwnerID}
	want := []string{"https://acme.example.test/directory", "example-ca", "192.0.2.53:53", "rfc2136",
		"secret://acme/account", "secret://paperboat/master", "secret://edge/distribution", "server_01"}
	if !reflect.DeepEqual(got, want) || len(cfg.Secrets.CertificateReferences) != 0 {
		t.Fatalf("explicit values replaced: %v, %d derived references", got, len(cfg.Secrets.CertificateReferences))
	}
	for _, name := range []string{"acme_account_key", "certificate_master_key", "certificate_owner_id"} {
		if _, err := os.Lstat(filepath.Join(env["PAPERBOAT_STATE_DIRECTORY"], name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s generated although given: %v", name, err)
		}
	}
	// An explicit false stays refused in production.
	env["PAPERBOAT_CERTIFICATES_ENABLED"] = "false"
	if err := loadFixture(t, env, files).Validate(); err == nil || !strings.Contains(err.Error(), "managed certificates are required") {
		t.Fatalf("certificates off in production: %v", err)
	}
}

func TestProductionCertificatesNameTheMissingSetting(t *testing.T) {
	for missing, setting := range map[string]string{
		"PAPERBOAT_CERTIFICATES_DNS_SETTINGS_FILE": "PAPERBOAT_CERTIFICATES_DNS_SETTINGS",
	} {
		env, files := minimalCertificateEnv(t)
		delete(env, missing)
		cfg, err := loadWith(env, files)
		if err == nil {
			err = cfg.Validate()
		}
		if err == nil || !strings.Contains(err.Error(), setting) {
			t.Fatalf("without %s: %v", missing, err)
		}
	}
}

func TestCertificateKeysNeedTheStateDirectory(t *testing.T) {
	env, files := minimalCertificateEnv(t)
	delete(env, "PAPERBOAT_STATE_DIRECTORY")
	err := loadFixture(t, env, files).Validate()
	if err == nil || !strings.Contains(err.Error(), "account_key_reference") || !strings.Contains(err.Error(), "PAPERBOAT_STATE_DIRECTORY") {
		t.Fatalf("without a state directory: %v", err)
	}
}

// An enrolled server node gets the enrolling node's config as JSON: the derived references travel with it, and the
// redacted view hides their values.
func TestDerivedCertificateReferencesTravelInConfigJSONOnly(t *testing.T) {
	env, files := minimalCertificateEnv(t)
	cfg := loadFixture(t, env, files)
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var enrolled Config
	if err := json.Unmarshal(b, &enrolled); err != nil || !reflect.DeepEqual(enrolled.Secrets.CertificateReferences, cfg.Secrets.CertificateReferences) {
		t.Fatalf("derived references lost in the config JSON: %v", err)
	}
	redacted := cfg.RedactedJSON()
	for reference, value := range cfg.Secrets.CertificateReferences {
		if strings.Contains(redacted, value) || !strings.Contains(redacted, reference) {
			t.Fatalf("%s: value shown or reference missing in the redacted config", reference)
		}
	}
}

func TestExplicitMasterKeyRefusedOverGeneratedOne(t *testing.T) {
	env, files := minimalCertificateEnv(t)
	loadFixture(t, env, files) // generates certificate_master_key
	env["PAPERBOAT_CERTIFICATES_MASTER_KEY_REFERENCE"] = "secret://paperboat/master"
	if _, err := loadWith(env, files); err == nil || !strings.Contains(err.Error(), "PAPERBOAT_CERTIFICATES_MASTER_KEY_REFERENCE") ||
		!strings.Contains(err.Error(), "unreadable") {
		t.Fatalf("switch from the generated master key: %v", err)
	}
	// A state directory without a generated master key takes the explicit one.
	env["PAPERBOAT_STATE_DIRECTORY"] = filepath.Join(t.TempDir(), "fresh")
	if _, err := loadWith(env, files); err != nil {
		t.Fatal(err)
	}
}

// With a DNS key the server makes its records itself, unless the environment says no or the key may make only certificate records.
func TestTheServerMakesItsRecordsWithADNSKey(t *testing.T) {
	for _, test := range []struct {
		name, value string
		want        bool
	}{{"", "", true}, {"PAPERBOAT_CERTIFICATES_MANAGE_EDGE_WILDCARDS", "false", false}, {"PAPERBOAT_CERTIFICATES_DNS_WRITE_BASE", "staging.apps-example.test", false}} {
		env, files := minimalCertificateEnv(t)
		if test.name != "" {
			env[test.name] = test.value
		}
		if got := loadFixture(t, env, files).Certificates.ManageEdgeWildcards; got != test.want {
			t.Errorf("%s=%s: %t", test.name, test.value, got)
		}
	}
	if cfg, err := loadWith(map[string]string{"PAPERBOAT_DOMAIN": "apps-example.test"}, nil); err != nil || cfg.Certificates.ManageEdgeWildcards {
		t.Errorf("without a key: %v", err)
	}
}
