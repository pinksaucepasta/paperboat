package server

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics/diagnosticstest"
)

func TestAnUnreadableInboxIsInTheBundle(t *testing.T) {
	events := diagnosticstest.Capture(t)
	root := filepath.Join(t.TempDir(), "inbox")
	if err := os.WriteFile(root, []byte("not a folder"), 0o600); err != nil {
		t.Fatal(err)
	}
	listing, err := listInbox(root, 0)
	if err == nil {
		t.Fatal("a file was listed as an inbox")
	}
	serveInboxListing(httptest.NewRecorder(), listing, err)
	diagnosticstest.Wants(t, events(), `"category":"inbox_list"`, `"code":"file_transfer_failed"`, `"cause":`, `"error_message":`)
}
