package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// A report comes only every 5 minutes, so without asking as pbh does the server shows this computer as stopped in between. And a
// node the report does not name is a machine of its own to the server, which nothing reports: an open problem that never ends.
func TestWatchReportsAsPbhDoes(t *testing.T) {
	asked := make(chan struct{}, 1)
	reported := make(chan []string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == installation.UpdatePath {
			select {
			case asked <- struct{}{}:
			default:
			}
		}
		if r.URL.Path == installation.ReportPath {
			var report installation.Report
			_ = json.NewDecoder(r.Body).Decode(&report)
			select {
			case reported <- report.Nodes:
			default:
			}
		}
		_, _ = io.WriteString(w, `{"data":{}}`)
	}))
	defer server.Close()
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(containers.Machine{ID: installation.IDOf(key.Public().(ed25519.PublicKey)), Key: key, ServerURL: "http://api.example.test",
		Parts: []installation.Part{installation.Server}, Loopback: server.Listener.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := containers.WritePrivateFile(filepath.Join(dir, "machine.json"), data); err != nil {
		t.Fatal(err)
	}
	node := t.TempDir()
	if err := os.Mkdir(filepath.Join(node, "relay"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"runtime.args": `["-node-id","dev-1","-control-url","https://api.example.test"]`,
		"runtime.credential": strings.Repeat("c", 48)} {
		if err := os.WriteFile(filepath.Join(node, "relay", name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); services{dir: dir, node: node, version: "dev-local"}.watch(ctx, io.Discard) }()
	defer func() { cancel(); <-done }()
	select {
	case <-asked:
	case <-time.After(30 * time.Second):
		t.Fatal("the server was never asked for work")
	}
	select {
	case nodes := <-reported:
		if !slices.Equal(nodes, []string{"dev-1"}) {
			t.Fatalf("the report names the nodes %q", nodes)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("nothing was reported")
	}
}
