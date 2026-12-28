package containers

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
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

// A machine keeps the key it made before it asked: when the first answer gets lost, the next request comes from the same machine.
func TestAMachineJoinsWithOneKeyAndSignsWithIt(t *testing.T) {
	var ids, regionNames, regionIDs, nodeIDs []string
	lose := true
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var in struct {
			Code       string `json:"code"`
			Key        string `json:"public_key"`
			RegionName string `json:"region_name"`
			RegionID   string `json:"region_id"`
			NodeID     string `json:"node_id"`
		}
		_ = json.Unmarshal(body, &in)
		key, _ := base64.RawURLEncoding.DecodeString(in.Key)
		if len(key) != ed25519.PublicKeySize || in.Code != MainCodePrefix+"code" {
			t.Errorf("asked with %q and a key of %d bytes", in.Code, len(key))
			return
		}
		if err := installation.Verify(r, body, key, time.Now()); err != nil {
			t.Error(err)
		}
		ids = append(ids, installation.IDOf(key))
		regionNames = append(regionNames, in.RegionName)
		regionIDs = append(regionIDs, in.RegionID)
		nodeIDs = append(nodeIDs, in.NodeID)
		if lose {
			lose = false
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"machine_id":"x","parts":["node"],"node":{"region":"europe","endpoint_host":""},"new_field":1}}`)
	}))
	defer server.Close()
	dir, ca := t.TempDir(), filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	m := Machine{ServerURL: server.URL, ControlCA: ca}
	if _, err := JoinInstallation(t.Context(), dir, m, MainCodePrefix+"code", "rack 1", "203.0.113.7", "1", "Mumbai", "mumbai", "mumbai-1"); err == nil {
		t.Fatal("a lost answer counted as joined")
	}
	if left, err := LoadMachine(dir); err != nil || len(left.Missing([]installation.Part{installation.Node})) != 1 {
		t.Fatalf("after a lost answer: %v", err)
	}
	if _, err := JoinInstallation(t.Context(), dir, m, MainCodePrefix+"code", "rack 1", "203.0.113.7", "1", "Mumbai", "mumbai", "mumbai-1"); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[0] != ids[1] || !slices.Equal(regionNames, []string{"Mumbai", "Mumbai"}) || !slices.Equal(regionIDs, []string{"mumbai", "mumbai"}) || !slices.Equal(nodeIDs, []string{"mumbai-1", "mumbai-1"}) {
		t.Fatalf("unexpected join payloads: %v %v %v %v", ids, regionNames, regionIDs, nodeIDs)
	}
	kept, err := LoadMachine(dir)
	if err != nil || kept.ID != ids[0] || kept.Node == nil || kept.Node.Region != "europe" || !slices.Equal(kept.Parts, []installation.Part{installation.Node}) {
		t.Fatalf("kept %+v %v", kept.Node, err)
	}

	path := filepath.Join(dir, machineFile)
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the key's file: %v %v", info.Mode(), err)
	}
	if err := os.WriteFile(path, []byte(`{"id":"somebody else"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadMachine(dir); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a damaged identity: %v", err)
	}
}

// Codes and signed requests go to an https:// host and nowhere else.
func TestOnlyAnHTTPSHostIsAServer(t *testing.T) {
	for _, bad := range []string{"", "http://api.example.test", "https://", "https://:443", "https://user@api.example.test", "https://api.example.test/path", "https://api.example.test?x=1", "https://api.example.test?", "https://api.example.test#x", "api.example.test"} {
		if _, err := CodeParts(t.Context(), bad, "", MainCodePrefix+"code"); err == nil || !strings.Contains(err.Error(), "must look like") {
			t.Errorf("a code was sent to %q: %v", bad, err)
		}
		dir := t.TempDir()
		if _, err := JoinInstallation(t.Context(), dir, Machine{ServerURL: bad}, MainCodePrefix+"code", "a", "203.0.113.7", "1", "", "", ""); err == nil || !strings.Contains(err.Error(), "must look like") {
			t.Errorf("joined at %q: %v", bad, err)
		}
	}
	if got, err := ServerAddress("HTTPS://API.example.test:8443/"); err != nil || got != "https://api.example.test:8443" {
		t.Errorf("%q %v", got, err)
	}
}
