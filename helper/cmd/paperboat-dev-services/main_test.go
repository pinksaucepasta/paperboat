package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// A report comes only every 5 minutes, so without asking as pbh does the server shows this computer as stopped in between.
func TestWatchAsksForWorkAsPbhDoes(t *testing.T) {
	asked := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == installation.UpdatePath {
			select {
			case asked <- struct{}{}:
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
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); services{dir: dir, version: "dev-local"}.watch(ctx, io.Discard) }()
	defer func() { cancel(); <-done }()
	select {
	case <-asked:
	case <-time.After(30 * time.Second):
		t.Fatal("the server was never asked for work")
	}
}
