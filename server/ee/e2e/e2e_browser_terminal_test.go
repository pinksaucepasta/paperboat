package e2e

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/devstack"
)

// TestE2EBrowserTerminal is the browser side and a real computer as a pair: the console's own worker and WASM program, in
// headless Chrome, open a terminal of a paired pb through the test's node, type into it, lose the connection and come back to
// the same terminal with what it printed meanwhile (testdata/browser_terminal.mjs).
func TestE2EBrowserTerminal(t *testing.T) {
	const machine = "e2e-a"
	e := startE2E(t, []string{machine})
	files := filepath.Join(e.work, "browser")
	e.step("build the browser's files as the console does", func() error {
		if err := os.Mkdir(files, 0o700); err != nil {
			return err
		}
		if err := devstack.Build(context.Background(), e.root, "cli", "./cmd/browserterminal-wasm", filepath.Join(files, "browserterminal.wasm"), "-s -w", "GOOS=js", "GOARCH=wasm"); err != nil {
			return err
		}
		goroot, err := e.run(time.Minute, "go", "env", "GOROOT")
		if err != nil {
			return err
		}
		_, err = e.run(time.Minute, "cp", filepath.Join(strings.TrimSpace(goroot), "lib/wasm/wasm_exec.js"),
			"console/public/terminal/browser-terminal-worker.js", "console/public/terminal/output-flow.js", files)
		return err
	})
	var session string
	e.step("the owner makes a terminal", func() error {
		var listed struct {
			Machines []struct{ ID, Alias string }
		}
		if err := e.pbJSON(&listed, machine, "machine", "list"); err != nil {
			return err
		}
		id := ""
		for _, m := range listed.Machines {
			if m.Alias == machine {
				id = m.ID
			}
		}
		created, err := e.apiOf(e.ownerAuth)(http.MethodPost, "/v1/machines/"+id+"/terminal-sessions", map[string]any{"name": "browser"})
		session, _ = created["id"].(string)
		return err
	})
	e.step("the browser uses it, loses it and comes back", func() error {
		for name, value := range map[string]string{
			"E2E_FILES": files, "E2E_ORIGIN": e.serverURL(), "E2E_SERVER_HOST": e.host, "E2E_NODE": e.gateway, "E2E_TERMINAL": session,
			"E2E_SESSION_COOKIE": auth.SessionCookieName, "E2E_SESSION": e.ownerAuth.session,
			"E2E_CSRF_COOKIE": auth.CSRFCookieName, "E2E_CSRF_HEADER": auth.CSRFHeaderName, "E2E_CSRF": e.ownerAuth.csrf,
		} {
			t.Setenv(name, value)
		}
		out, err := e.run(5*time.Minute, "node", "server/ee/e2e/testdata/browser_terminal.mjs")
		t.Log("\n" + out)
		return err
	})
}
