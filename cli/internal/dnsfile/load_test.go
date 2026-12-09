package dnsfile

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/dnscap"
)

// The runtime's carrier process loads the worker's file but never writes it: its map holds only the control address,
// and writing it would drop the edges' addresses the worker kept (Hydrogen review).
func TestLoadReadsTheFileAndNeverWritesIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "control-addresses.json")
	body := []byte(`{"edge.example.test":{"address":"203.0.113.4","verified":"` + time.Now().UTC().Format(time.RFC3339) + `"}}`)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	Load(path)
	if kept := dnscap.Cached("edge.example.test"); kept.String() != "203.0.113.4" {
		t.Fatalf("loaded %s", kept)
	}
	dnscap.Verified("control.example.test", &net.TCPAddr{IP: net.IPv4(203, 0, 113, 5), Port: 443})
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, body) {
		t.Fatalf("file changed: %s %v", after, err)
	}
}
