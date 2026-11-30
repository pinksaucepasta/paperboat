//go:build darwin || linux || windows

package runtime

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

func TestOwnerReadsWorkerDiagnosticsOnlyWithItsCapability(t *testing.T) {
	token := bytes.Repeat([]byte{7}, 32)
	mux := http.NewServeMux()
	mux.HandleFunc(ownerDiagnosticsPath, ownerDiagnosticsHandler(token))
	worker := httptest.NewServer(mux)
	defer worker.Close()
	owner := &ProcessOwner{listen: strings.TrimPrefix(worker.URL, "http://"), token: token}
	answer, err := owner.Diagnostics(t.Context(), "goroutine")
	if err != nil {
		t.Fatal(err)
	}
	if profile, err := procdiag.Unpack("goroutine", answer); err != nil || !bytes.Contains(profile.Text, []byte("goroutine ")) {
		t.Fatalf("err=%v", err)
	}
	if drops, err := owner.Diagnostics(t.Context(), procdiag.ItemDrops); err != nil || drops.Drops == nil {
		t.Fatalf("drops=%+v err=%v", drops, err)
	}
	if _, err := owner.Diagnostics(t.Context(), "allocs"); err == nil {
		t.Fatal("an unlisted item was asked for")
	}
	stranger := &ProcessOwner{listen: owner.listen, token: bytes.Repeat([]byte{8}, 32)}
	if _, err := stranger.Diagnostics(t.Context(), "goroutine"); err == nil {
		t.Fatal("a wrong capability was answered")
	}
}
