package containers

import (
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A machine that is a node already shows the server its runtime credential with the token of an install line; a line of another server
// gets neither.
func TestAnInstallLineOnANodeOfThisServer(t *testing.T) {
	var asked []string
	serve := func() *httptest.Server {
		s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			asked = append(asked, r.URL.Path+" "+r.Header.Get("Authorization")+" "+fmt.Sprint(in["token"], " ", in["check"]))
			_, _ = w.Write([]byte(`{"data":{}}`))
		}))
		t.Cleanup(s.Close)
		return s
	}
	own, other := serve(), serve()
	dir, credential := t.TempDir(), strings.Repeat("c", 48)
	ca := filepath.Join(dir, "ca.pem")
	args, _ := json.Marshal([]string{"-node-id", "n", "-control-url", own.URL})
	deployment, _ := json.Marshal(map[string]string{"control_url": own.URL, "control_ca_file": ca})
	if err := os.Mkdir(filepath.Join(dir, "tunnel"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{"ca.pem": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: own.Certificate().Raw}),
		"tunnel/runtime.args": args, "tunnel/deployment.json": deployment, "tunnel/runtime.credential": []byte(credential)} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	add := func(api string) error {
		joiner, err := NewJoiner(api, "pbj_token", ca)
		if err != nil {
			t.Fatal(err)
		}
		return joiner.AddHere(t.Context(), dir)
	}
	var refused JoinRefused
	if err := add(other.URL); !errors.As(err, &refused) || !strings.Contains(refused.Message, own.URL) || len(asked) != 0 {
		t.Fatalf("a line of another server: %v, asked %v", err, asked)
	}
	if err := add(own.URL); err != nil || len(asked) != 1 || asked[0] != "/v1/selfhost/join Bearer "+credential+" pbj_token false" {
		t.Fatalf("a line of this server: %v, asked %v", err, asked)
	}
}

func TestJoinRefusesFullRegionWithServerMessage(t *testing.T) {
	const want = "This region already has 8 nodes, the most a region can have. Choose another region."
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "selfhost_limit", "message": want}})
	}))
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	joiner, err := NewJoiner(srv.URL, "pbj_token", ca)
	if err != nil {
		t.Fatal(err)
	}
	var refused JoinRefused
	if err = joiner.Add(t.Context(), "198.51.100.7", "code"); !errors.As(err, &refused) || refused.Code != "selfhost_limit" || refused.Message != want || refused.Passing() {
		t.Fatalf("Add error = %#v, want non-passing JoinRefused selfhost_limit %q", err, want)
	}
}
