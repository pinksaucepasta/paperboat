//go:build load

package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/edgehttp"
)

// TestBrowserFilesLoad is the edge of tools/loadtest/browser-files.sh: this edge, with the production terminal cap, between a real
// Chrome and a real machine (cli cmd/browserterminal-wasm TestBrowserFilesMachine). It serves until the machine side ends.
func TestBrowserFilesLoad(t *testing.T) {
	dir, binary := os.Getenv("PAPERBOAT_DRAIN_DIR"), os.Getenv("PAPERBOAT_DRAIN_MACHINE_TEST_BINARY")
	if dir == "" || binary == "" {
		t.Skip("run by tools/loadtest/browser-files.sh")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 58*time.Minute)
	defer cancel()
	throttles := &edgehttp.Throttles{}
	throttles.Set([]connectorprotocol.IngressThrottle{{Hostname: "machine.runtime.example.test", Workspace: "personal:load", BytesPerSecond: 10 * 125_000, Terminal: true}})
	describe, policy := startDrainEdge(t, ctx, dir, loadTickets{}, throttles)
	browsers := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = describe["runtime_host"] // the page's address carries the test's port
		policy.ServeHTTP(w, r)
	}))
	defer browsers.Close()
	describe["browser_url"] = "wss" + strings.TrimPrefix(browsers.URL, "https") + "/v1/browser-terminal"
	writeDrainEdge(t, dir, describe)
	machine := exec.CommandContext(ctx, binary, "-test.run=^TestBrowserFilesMachine$", "-test.count=1", "-test.v", "-test.timeout=58m")
	machine.Stdout, machine.Stderr = os.Stdout, os.Stderr
	if err := machine.Run(); err != nil {
		t.Fatal(err)
	}
}

// loadTickets asks the machine's control address, which minted the ticket for the page.
type loadTickets struct{}

func (loadTickets) Admit(ctx context.Context, ticket, _, _ string) (control.BrowserTerminalAdmission, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+os.Getenv("PAPERBOAT_FILES_CONTROL")+"/admit?ticket="+url.QueryEscape(ticket), nil)
	if err != nil {
		return control.BrowserTerminalAdmission{}, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return control.BrowserTerminalAdmission{}, err
	}
	defer response.Body.Close()
	var admitted struct {
		Credential        string `json:"credential"`
		TerminalSessionID string `json:"terminal_session_id"`
		AttachmentID      string `json:"attachment_id"`
		Counted           bool   `json:"counted"`
	}
	if err := json.NewDecoder(response.Body).Decode(&admitted); err != nil || response.StatusCode != http.StatusOK {
		return control.BrowserTerminalAdmission{}, fmt.Errorf("ticket: %d %w", response.StatusCode, err)
	}
	return control.BrowserTerminalAdmission{Credential: admitted.Credential, TerminalSessionID: admitted.TerminalSessionID, AttachmentID: admitted.AttachmentID, Counted: admitted.Counted,
		Closed: make(chan struct{}), Close: func() {}}, nil
}
