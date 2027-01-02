package proxycert

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// The key stays here, the certificate arrives for exactly the names, and other names bring another key and certificate.
func TestTheProxyGetsACertificateForItsNames(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	authority, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	names, ready, foreign, seen := []string{"api.example.test"}, false, false, ""
	kept := map[string]string{} // the server answers with the certificate it has
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen += string(body)
		if err := installation.Verify(r, body, public, time.Now()); err != nil {
			t.Errorf("not signed: %v", err)
		}
		var in struct{ Request string }
		_ = json.Unmarshal(body, &in)
		data := map[string]any{"names": names}
		if in.Request != "" {
			block, _ := pem.Decode([]byte(in.Request))
			request, err := x509.ParseCertificateRequest(block.Bytes)
			if err != nil {
				t.Error(err)
			}
			if !slices.Equal(request.DNSNames, names) {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":{"code":"certificate_names_changed","message":"Names changed."}}`))
				return
			}
			order := in.Request + fmt.Sprint(foreign)
			if ready && kept[order] == "" {
				key := request.PublicKey
				if foreign {
					key = authority.Public()
				}
				template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: names, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
				der, err := x509.CreateCertificate(rand.Reader, template, template, key, authority)
				if err != nil {
					t.Error(err)
				}
				kept[order] = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
			}
			if ready {
				data["certificate_pem"] = kept[order]
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer server.Close()
	changed, followed := 0, 0
	k := &Keeper{Dir: t.TempDir(), Server: server.URL, Client: server.Client(), MachineID: installation.IDOf(public), Key: private,
		Changed: func(context.Context) error {
			changed++
			if changed == 1 {
				return errors.New("the proxy did not load it")
			}
			return nil
		},
		Names: func(context.Context) error {
			followed++
			if followed == 2 {
				return errors.New("the names are not taken over yet")
			}
			return nil
		}}
	once := func(want bool) {
		t.Helper()
		if have, err := k.once(t.Context()); err != nil || have != want {
			t.Fatalf("have %v, %v", have, err)
		}
	}
	served := func(name string) {
		t.Helper()
		file := filepath.Join(k.Dir, File)
		pair, err := tls.LoadX509KeyPair(file, file)
		if err != nil {
			t.Fatal(err)
		}
		if leaf, _ := x509.ParseCertificate(pair.Certificate[0]); leaf.VerifyHostname(name) != nil {
			t.Fatalf("does not cover %s", name)
		}
		if info, _ := os.Stat(file); info.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", info.Mode())
		}
	}

	once(false)
	first, _ := os.ReadFile(filepath.Join(k.Dir, requestFile))
	once(false)
	if again, _ := os.ReadFile(filepath.Join(k.Dir, requestFile)); string(again) != string(first) {
		t.Fatal("a second request was made while the first waits")
	}
	ready, foreign = true, true
	if _, err := k.once(t.Context()); err == nil || changed != 0 {
		t.Fatalf("a certificate for another key was taken: %v", err)
	}
	foreign = false
	if _, err := k.once(t.Context()); err == nil {
		t.Fatal("the proxy's failure is not told")
	}
	served("api.example.test")
	once(true) // the same certificate, loaded now
	if followed != 1 {
		t.Fatalf("the names were followed %d times", followed)
	}
	names = []string{"api.example.test", "app.example.test"}
	if _, err := k.once(t.Context()); err == nil {
		t.Fatal("names that are not taken over are not told")
	}
	again := *k
	k = &Keeper{Dir: again.Dir, Server: again.Server, Client: again.Client, MachineID: again.MachineID, Key: again.Key, Changed: again.Changed, Names: again.Names}
	once(true) // the service started again in between: the same certificate, whose names are still to be taken over
	served("app.example.test")
	once(true)        // nothing new
	if changed != 3 { // one failed, one again, one for the new names
		t.Fatalf("the proxy loaded %d times", changed)
	}
	if followed != 3 { // one for each certificate, one again after the start
		t.Fatalf("the names were followed %d times", followed)
	}
	if strings.Contains(seen, "PRIVATE") {
		t.Fatal("a private key was sent")
	}
	names = nil
	if err := os.Remove(filepath.Join(k.Dir, requestFile)); err != nil {
		t.Fatal(err)
	}
	once(true)
}
