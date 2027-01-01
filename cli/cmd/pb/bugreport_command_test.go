package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	bugreportpkg "github.com/pinksaucepasta/paperboat/cli/internal/bugreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// One way only: plain pb bugreport uploads, --local keeps it here.
func TestBugreportFlags(t *testing.T) {
	command, _, err := newRootCommand().Find([]string{"bugreport"})
	if err != nil || command.Flags().Lookup("local") == nil || command.Flags().Lookup("record") == nil {
		t.Fatalf("flags: local=%v record=%v err=%v", command.Flags().Lookup("local"), command.Flags().Lookup("record"), err)
	}
	if lookup := command.Flags().Lookup("local"); lookup.DefValue != "false" {
		t.Fatalf("--local must be off by default, got %q", lookup.DefValue)
	}
}

func TestWriteBugreportResult(t *testing.T) {
	result := bugreportpkg.Result{BundlePath: "/tmp/bundle.zip", Categories: []string{"manifest", "status"}, Bytes: 42, CorrelationID: "support_x", ServerCorrelationID: "support_x"}
	var local bytes.Buffer
	writeBugreportResult(&local, result, bugreportpkg.Recipient{})
	if !strings.Contains(local.String(), "Bundle: /tmp/bundle.zip") || strings.Contains(local.String(), "Support reference") {
		t.Fatalf("local output %q", local.String())
	}
	result.Uploaded = true
	for next, to := range map[string]bugreportpkg.Recipient{
		"Next: write to help@example.test,":         {Server: "boat.example.test", Email: "help@example.test", Known: true},
		"Next: tell the admin of boat.example.test": {Server: "boat.example.test", Known: true},
		"Next: contact support,":                    {Server: "boat.example.test"},
	} {
		var uploaded bytes.Buffer
		writeBugreportResult(&uploaded, result, to)
		for _, want := range []string{"Support reference: support_x\n", "Sent to boat.example.test", "manifest, status (42 bytes)", next} {
			if !strings.Contains(uploaded.String(), want) {
				t.Fatalf("no %q in %q", want, uploaded.String())
			}
		}
	}
}

func TestBugreportRecipientIsTheServersSupportAddress(t *testing.T) {
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"data":{"version":"1","machines_url":"https://boat.example.test/machines","support_email":"help@example.test"}}`)
	}))
	defer server.Close()
	remote := &refreshingBugreportServer{serverURL: server.URL, client: api.New(server.URL, config.Credential{}, nil)}
	host := strings.TrimPrefix(server.URL, "http://")
	if to := remote.recipient(t.Context()); to != (bugreportpkg.Recipient{Server: host, Email: "help@example.test", Known: true}) {
		t.Fatalf("recipient %+v", to)
	}
	status = http.StatusForbidden
	if to := remote.recipient(t.Context()); to != (bugreportpkg.Recipient{Server: host}) {
		t.Fatalf("recipient without an answer %+v", to)
	}
}
