package appcore

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// A server whose certificate comes from a CA the person installed on the phone is trusted, and no other is.
func TestAnInstalledCAIsTrusted(t *testing.T) {
	server := httptest.NewTLSServer(http.NotFoundHandler())
	defer server.Close()
	dir := t.TempDir()
	if rootsWith(dir) != nil || rootsWith(filepath.Join(dir, "missing")) != nil {
		t.Fatal("no installed CA changed the roots")
	}
	get := func() error {
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: rootsWith(dir)}}}
		defer client.CloseIdleConnections()
		response, err := client.Get(server.URL)
		if err == nil {
			response.Body.Close()
		}
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "broken.0"), []byte("no certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if get() == nil {
		t.Fatal("a server with an unknown CA was trusted")
	}
	if err := os.WriteFile(filepath.Join(dir, "a1b2c3d4.0"), server.Certificate().Raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := get(); err != nil {
		t.Fatalf("the installed CA is not trusted: %v", err)
	}
}
