package selfhost

import (
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// startPackagedHelper installs the packaged pbh for host with an install line, whose stand-in server keeps the claim code instead of
// claiming the node, and serves it. The test claims it with address and code; log holds what pbh serve says.
func startPackagedHelper(t *testing.T, binary, host string, target JoinTarget) (address, code, log string) {
	t.Helper()
	var claim atomic.Value
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Token, Code string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Token != "packaged-line" || r.URL.Path != "/v1/selfhost/join" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if in.Code == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": target})
			return
		}
		claim.Store(in.Code)
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"join_refused","message":"the test claims this node itself"}}`))
	}))
	defer api.Close()
	dir, files := t.TempDir(), t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	token, ca := filepath.Join(files, "line"), filepath.Join(files, "ca.pem")
	for path, data := range map[string][]byte{token: []byte("packaged-line"), ca: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw})} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address = listener.Addr().String()
	listener.Close()
	output, err := exec.Command(binary, "install", "--no-service", "--state-dir", dir, "--endpoint-host", host, "--claim-listen", address, "--api", api.URL, "--join-file", token, "--control-ca", ca, "--relay-image", "example.test/relay@sha256:"+strings.Repeat("a", 64), "--edge-image", "example.test/edge@sha256:"+strings.Repeat("b", 64)).CombinedOutput()
	code, _ = claim.Load().(string)
	if code == "" {
		t.Fatalf("the packaged pbh sent no claim code: %v: %s", err, output)
	}
	log = filepath.Join(files, "serve.log")
	out, err := os.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binary, "serve", "--state-dir", dir)
	command.Stdout, command.Stderr = out, out
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Signal(os.Interrupt)
		done := make(chan error, 1)
		go func() { done <- command.Wait() }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			_ = command.Process.Kill()
			<-done
		}
		out.Close()
	})
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		connection, err := net.DialTimeout("tcp", address, 50*time.Millisecond)
		if err == nil {
			connection.Close()
			return address, code, log
		}
		if time.Now().After(deadline) {
			t.Fatal("helper claim listener unavailable")
		}
	}
}
