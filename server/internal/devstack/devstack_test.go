package devstack

import (
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
)

func TestCAIsForItsDomainOnly(t *testing.T) {
	directory := t.TempDir()
	first, err := OpenCA(directory, "localhost")
	if err != nil {
		t.Fatal(err)
	}
	ca, err := OpenCA(directory, "localhost") // the next start
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(first.certificate)
	for name, trusted := range map[string]bool{"*.tunnel.localhost": true, "*.example.com": false} {
		bundle, err := ca.IssueDNS01(t.Context(), tunnelcert.Domain{Hostname: name})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bundle.Validate(name, time.Now(), 90*24*time.Hour); err != nil {
			t.Errorf("%s: the server refuses the certificate: %v", name, err)
		}
		pair, err := tls.X509KeyPair(bundle.CertificatePEM, bundle.PrivateKeyPEM)
		if err != nil {
			t.Fatal(err)
		}
		_, err = pair.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: strings.Replace(name, "*", "a", 1)})
		if (err == nil) != trusted {
			t.Errorf("%s: trusted = %v (%v), want %v", name, err == nil, err, trusted)
		}
	}
}

func TestCAOfAnotherDomainIsReplaced(t *testing.T) {
	directory := t.TempDir()
	first, err := OpenCA(directory, "localhost")
	if err != nil {
		t.Fatal(err)
	}
	second, err := OpenCA(directory, "dev.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if second.certificate.Equal(first.certificate) || !second.certificate.PublicKey.(*ecdsa.PublicKey).Equal(&second.key.PublicKey) {
		t.Fatal("the authority of the first domain is used for the second")
	}
	again, err := OpenCA(directory, "dev.example.test")
	if err != nil || !again.certificate.Equal(second.certificate) {
		t.Fatalf("the next start has another authority (%v)", err)
	}
}

func TestDevelopmentCertificatesAreRefusedInProduction(t *testing.T) {
	ca, err := OpenCA(t.TempDir(), "example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CertificateRuntime(nil, config.Config{Environment: config.EnvironmentProduction}, ca, nil, nil); err == nil || !strings.Contains(err.Error(), "refused in production") {
		t.Fatalf("err = %v", err)
	}
}

// The programs of `make dev` and this package are in no released program, image or release step.
func TestNoReleaseContainsTheDevelopmentSetup(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	list := exec.CommandContext(t.Context(), "go", "list", "-deps", "./cmd/paperboat-server", "./ee/cmd/...")
	list.Dir = filepath.Join(root, "server")
	out, err := list.CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v: %s", err, out)
	}
	if !strings.Contains(string(out), "/server/internal/app\n") || strings.Contains(string(out), "/devstack") || strings.Contains(string(out), "paperboat-dev") {
		t.Error("the server is built with the development setup")
	}
	scanned := 0
	for _, directory := range []string{".github", "deploy", "helper", "server/deploy", "relay/deploy", "edge/deploy", "console", "admin", "tools"} {
		if err := filepath.WalkDir(filepath.Join(root, directory), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() && (entry.Name() == "node_modules" || entry.Name() == ".next") {
				if err == nil {
					err = filepath.SkipDir
				}
				return err
			}
			name := entry.Name()
			if entry.IsDir() || !strings.HasPrefix(name, "Dockerfile") && !strings.HasSuffix(name, ".sh") && !strings.HasSuffix(name, ".yml") {
				return nil
			}
			raw, err := os.ReadFile(path)
			scanned++
			if strings.Contains(string(raw), "cmd/paperboat-dev") {
				t.Errorf("%s names a program of make dev", path)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if scanned < 10 {
		t.Errorf("only %d files looked at", scanned)
	}
}
