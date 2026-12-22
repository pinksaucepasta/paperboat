//go:build darwin || linux

package diagnostics

import (
	"archive/zip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// Every bundle can be uploaded, so every bundle is anonymized, in all its entries.
func TestBundleIsAnonymizedByDefault(t *testing.T) {
	recorder := NewMemoryRecorder()
	if err := recorder.Record("peer", "path", "info", map[string]string{"state": "203.0.113.77", "relay_region": "box.alice-home.example"}); err != nil {
		t.Fatal(err)
	}
	// pb doctor records a check summary as free text.
	if err := recorder.Record("doctor", "dns_check", "warning", map[string]string{"state": "failed", "reason": "No answer from vpn.alice-office.org for alice@example.com"}); err != nil {
		t.Fatal(err)
	}
	status := []byte(`{"ssh_domain":"ssh.alice-home.example","ssh_endings":["alice-box.test","aliceboat","ssh.alice-home.example"],"health":[{"title":"box.alice-box.test and box.aliceboat: reach 203.0.113.77 as alice@example.com"}]}`)
	bundle, err := CreateBundle(t.Context(), BundleConfig{Directory: filepath.Join(shorttemp.Dir(t), "bugreports"), OwnerUID: os.Getuid(), Recorder: recorder, Status: status})
	if err != nil {
		t.Fatal(err)
	}
	archive, err := zip.OpenReader(bundle.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	all := map[string]string{}
	for _, entry := range archive.File {
		file, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(file)
		if err != nil {
			t.Fatal(err)
		}
		file.Close()
		all[entry.Name] = string(data)
		for _, leaked := range []string{"203.0.113.77", "alice"} {
			if strings.Contains(string(data), leaked) {
				t.Errorf("%s keeps %q: %s", entry.Name, leaked, data)
			}
		}
	}
	if !strings.Contains(all["recent-events.ndjson"], "198.51.100.") || !strings.Contains(all["status.json"], "198.51.100.") || !strings.Contains(all["status.json"], "[REDACTED]") {
		t.Errorf("entries=%v", all)
	}
}
