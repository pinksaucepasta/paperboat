package runtime

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// The elevated pb's answers about whose CAs SYSTEM trusts come over TLS to the system roots only: a CA file or proxy
// the login user puts in the environment is ignored, so a server it runs cannot answer (pb pair, pb ssh trust).
func TestElevatedTransportIgnoresTheUsersCAAndProxy(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"signed":"forged"}}`))
	}))
	defer server.Close()
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	var proxied atomic.Int32
	go func() {
		for {
			conn, err := proxy.Accept()
			if err != nil {
				return
			}
			proxied.Add(1)
			conn.Close()
		}
	}()
	t.Setenv("PAPERBOAT_CONTROL_CA_FILE", caFile)
	for _, name := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "PAPERBOAT_HTTPS_PROXY", "PAPERBOAT_HTTP_PROXY"} {
		t.Setenv(name, "http://"+proxy.Addr().String())
	}
	t.Setenv("NO_PROXY", "")
	_, err = (&http.Client{Transport: ElevatedTransport()}).Get(server.URL)
	var unknown x509.UnknownAuthorityError
	if !errors.As(err, &unknown) || proxied.Load() != 0 {
		t.Fatalf("a server only the user's CA vouches for answered: %v (proxied %d)", err, proxied.Load())
	}
	if _, err := PairingOwner(t.Context(), server.URL, "pbe_token"); err == nil || proxied.Load() != 0 {
		t.Fatalf("pb pair took a statement from a server only the user's CA vouches for: %v (proxied %d)", err, proxied.Load())
	}
}
