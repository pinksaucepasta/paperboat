//go:build linux

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/mobile"
)

// TestE2EAppCore drives the phone app's own core against the real server and a real paired computer, as the app does:
// sign in, every list with each filter, a terminal, files both ways and a problem report.
func TestE2EAppCore(t *testing.T) {
	const machine = "e2e-a"
	e := startE2E(t, []string{machine})
	owner := &mxAuth{session: e2eSession, csrf: e2eCSRF}

	// The phone trusts the test CA as it would a CA the person installed in Android.
	var roots []byte
	for _, name := range []string{"ca.pem", "server-roots.pem"} {
		raw, err := os.ReadFile(filepath.Join(e.work, name))
		if err != nil {
			t.Fatal(err)
		}
		roots = append(append(roots, raw...), '\n')
	}
	if err := os.WriteFile(filepath.Join(e.work, "phone-roots.pem"), roots, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", filepath.Join(e.work, "phone-roots.pem"))

	phone := &e2ePhone{t: t, secrets: map[string]string{}, events: make(chan map[string]any, 4096)}
	core, err := mobile.New(t.TempDir(), e.serverURL(), "E2E Phone", phone)
	if err != nil {
		t.Fatal(err)
	}
	phone.core = core
	t.Cleanup(core.Close)
	core.SetDevice("Pixel 9", "16", "dev-e2e")

	e.step("sign in as the app does", func() error {
		started, err := phone.call("signIn.start", map[string]any{"deviceName": "E2E Phone"})
		if err != nil {
			return err
		}
		status, _, code, message, err := e.consoleJSON(owner, http.MethodPost, fmt.Sprintf("/v1/auth/device/requests/%s/approve", started["userCode"]), nil)
		if err != nil || status != http.StatusOK {
			return fmt.Errorf("approve: status %d %s %s %v", status, code, message, err)
		}
		_, err = phone.call("signIn.wait", nil)
		return err
	})

	var machineID string
	e.step("the computer is listed", func() error {
		var listed struct {
			Machines []struct{ ID, Alias string }
		}
		if err := e.pbJSON(&listed, machine, "machine", "list"); err != nil {
			return err
		}
		for _, m := range listed.Machines {
			if m.Alias == machine {
				machineID = m.ID
			}
		}
		return waitFor(time.Minute, func() error {
			rows, err := phone.rows("machines.list", "machines", nil)
			if err != nil {
				return err
			}
			for _, row := range rows {
				if row["id"] == machineID {
					return nil
				}
			}
			return fmt.Errorf("%s is not among %v", machineID, rows)
		})
	})

	e.step("a terminal opens, takes keys and its size, and stays through background and a quiet minute", func() error {
		opened, err := phone.call("terminal.open", map[string]any{"machineId": machineID, "name": "phone"})
		if err != nil {
			return err
		}
		handle, _ := opened["handle"].(string)
		if err := core.TerminalVisible(handle, true); err != nil {
			return err
		}
		if err := phone.await("terminal", "attached"); err != nil {
			return err
		}
		typed := func(line, want string) error {
			if err := core.TerminalWrite(handle, []byte(line+"\n")); err != nil {
				return err
			}
			return waitFor(30*time.Second, func() error { return phone.shows(want) })
		}
		if err := typed("printf 'typed-%s\\n' $((40+2))", "typed-42"); err != nil {
			return err
		}
		if err := core.TerminalResize(handle, 91, 33); err != nil {
			return err
		}
		if err := typed("sleep 1; stty size", "33 91"); err != nil {
			return err
		}
		for _, on := range []bool{false, true} {
			if err := core.TerminalVisible(handle, on); err != nil {
				return err
			}
			if _, err := phone.call("app.foreground", map[string]any{"foreground": on}); err != nil {
				return err
			}
			time.Sleep(2 * time.Second) // the host must answer a hidden and a shown frame by keeping the link
		}
		if err := phone.quiet(time.Minute); err != nil {
			return err
		}
		if err := typed("printf 'still-%s\\n' $((40+3))", "still-43"); err != nil {
			return err
		}
		_, err = phone.call("terminal.close", map[string]any{"handle": handle})
		return err
	})

	e.step("every list takes each filter", func() error {
		var endpoint string
		if err := e.serveMarker(machine, "8081", "phone-tunnel"); err != nil {
			return err
		}
		body, _ := json.Marshal(map[string]any{"workspace": "personal", "name": "phone-tunnel", "access_mode": "private",
			"origin": map[string]any{"scheme": "http", "address": "127.0.0.1:8081"}})
		if err := waitFor(routeReturnsWithin, func() error {
			status, data, code, message, err := e.consoleJSON(owner, http.MethodPost, "/v1/machines/"+machineID+"/tunnels", body)
			endpoint, _ = data["stable_endpoint"].(string)
			if err != nil || status != http.StatusCreated {
				return fmt.Errorf("create tunnel: status %d %s %s %v", status, code, message, err)
			}
			return nil
		}); err != nil {
			return err
		}
		services, err := phone.rows("services.list", "items", map[string]any{"machineId": machineID})
		if err != nil || len(services) == 0 {
			return fmt.Errorf("services.list: %d rows, %v", len(services), err)
		}
		// Each filter with the number of rows it must leave; a filter the app or server drops leaves them all.
		for _, list := range []struct {
			method, field string
			args          map[string]any
			want          int
		}{
			{"terminals.list", "sessions", map[string]any{}, 1},
			{"terminals.list", "sessions", map[string]any{"machineId": machineID, "q": "phone", "limit": 5}, 1},
			{"terminals.list", "sessions", map[string]any{"q": "no-such-terminal"}, 0},
			{"terminals.list", "sessions", map[string]any{"offset": 1}, 0},
			{"terminals.list", "sessions", map[string]any{"closed": true}, 0},
			{"tunnels.list", "items", map[string]any{}, 1},
			{"tunnels.list", "items", map[string]any{"machineId": machineID, "q": "phone-tunnel", "limit": 5}, 1},
			{"tunnels.list", "items", map[string]any{"q": "no-such-tunnel"}, 0},
			{"tunnels.list", "items", map[string]any{"ended": true}, 0},
			{"tunnels.list", "items", map[string]any{"serviceId": services[0]["id"]}, 0},
		} {
			rows, err := phone.rows(list.method, list.field, list.args)
			if err != nil || len(rows) != list.want {
				return fmt.Errorf("%s %v: %d rows, want %d (%v)", list.method, list.args, len(rows), list.want, err)
			}
		}
		sessions, err := phone.rows("terminal.sessions", "sessions", map[string]any{"machineId": machineID})
		if err != nil || len(sessions) != 1 {
			return fmt.Errorf("terminal.sessions: %v %v", sessions, err)
		}
		_, err = phone.call("terminals.details", map[string]any{"ids": []any{sessions[0]["id"]}})
		return err
	})

	e.step("a file goes to the computer and comes back", func() error {
		const name, content = "from-phone.txt", "sent-by-the-phone"
		source := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(source, []byte(content), 0o600); err != nil {
			return err
		}
		fd, err := syscall.Open(source, syscall.O_RDONLY, 0)
		if err != nil {
			return err
		}
		files, _ := json.Marshal([]map[string]any{{"fd": fd, "name": name, "size": len(content)}})
		if _, err := core.SendFiles(machineID, string(files)); err != nil {
			return err
		}
		if err := phone.await("transfer", "done"); err != nil {
			return err
		}
		root, err := e.pb(machine, "inbox", "path")
		if err != nil {
			return err
		}
		if got, err := e.docker(machine, "cat", strings.TrimSpace(root)+"/"+name); err != nil || got != content {
			return fmt.Errorf("the computer's Inbox holds %q, %v", got, err)
		}
		listed, err := phone.rows("machines.inbox", "items", map[string]any{"machineId": machineID, "q": name})
		if err != nil || len(listed) != 1 {
			return fmt.Errorf("machines.inbox: %v %v", listed, err)
		}
		if _, err := phone.call("machines.inboxDownload", map[string]any{"machineId": machineID, "fileId": listed[0]["id"], "name": name}); err != nil {
			return err
		}
		if err := phone.await("transfer", "done"); err != nil {
			return err
		}
		received, err := phone.rows("inbox.list", "items", nil)
		if err != nil || len(received) != 1 {
			return fmt.Errorf("inbox.list: %v %v", received, err)
		}
		return nil
	})

	e.step("a problem report is taken", func() error {
		sent, err := phone.call("report.send", nil)
		if err == nil && sent["reference"] == "" {
			err = fmt.Errorf("no reference: %v", sent)
		}
		return err
	})
}

// e2ePhone is what Android gives the core: a secret store, the events and the terminals' screen.
type e2ePhone struct {
	t      *testing.T
	core   *mobile.Core
	mu     sync.Mutex
	screen bytes.Buffer
	// secrets is the Android keystore.
	secrets map[string]string
	events  chan map[string]any
}

func (p *e2ePhone) SecretGet(ref string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.secrets[ref], nil
}

func (p *e2ePhone) SecretSet(ref, value string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.secrets[ref] = value
	return nil
}

func (p *e2ePhone) SecretDelete(ref string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.secrets, ref)
	return nil
}

func (p *e2ePhone) Event(line string) {
	var event map[string]any
	if json.Unmarshal([]byte(line), &event) == nil {
		select {
		case p.events <- event:
		default:
		}
	}
}

func (p *e2ePhone) TerminalOutput(_ string, data []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.screen.Write(data)
}

func (p *e2ePhone) TerminalReset(string)           {}
func (p *e2ePhone) TerminalHistory(string, []byte) {}
func (p *e2ePhone) OpenFile(path string) (int, error) {
	return syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
}

func (p *e2ePhone) Interfaces() (string, error) {
	type address struct {
		IP        string `json:"ip"`
		PrefixLen int    `json:"prefixLen"`
	}
	list, err := net.Interfaces()
	var out []map[string]any
	for _, i := range list {
		addresses := []address{}
		found, _ := i.Addrs()
		for _, a := range found {
			if n, ok := a.(*net.IPNet); ok {
				ones, _ := n.Mask.Size()
				addresses = append(addresses, address{n.IP.String(), ones})
			}
		}
		out = append(out, map[string]any{"name": i.Name, "index": i.Index, "mtu": i.MTU, "up": i.Flags&net.FlagUp != 0, "loopback": i.Flags&net.FlagLoopback != 0, "addrs": addresses})
	}
	raw, _ := json.Marshal(out)
	return string(raw), err
}

func (p *e2ePhone) call(method string, args map[string]any) (map[string]any, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	answer, err := p.core.Call(method, string(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(answer), &out); err != nil {
		return nil, fmt.Errorf("%s answered %s: %w", method, answer, err)
	}
	return out, nil
}

// rows is the list a method answers under field.
func (p *e2ePhone) rows(method, field string, args map[string]any) ([]map[string]any, error) {
	out, err := p.call(method, args)
	if err != nil {
		return nil, err
	}
	list, ok := out[field].([]any)
	if !ok && out[field] != nil {
		return nil, fmt.Errorf("%s: %q is not a list: %v", method, field, out)
	}
	rows := make([]map[string]any, 0, len(list))
	for _, item := range list {
		row, _ := item.(map[string]any)
		rows = append(rows, row)
	}
	return rows, nil
}

// await waits for the next event of this type in this state; a failed one ends the wait.
func (p *e2ePhone) await(kind, state string) error {
	deadline := time.After(time.Minute)
	for {
		select {
		case event := <-p.events:
			if event["type"] != kind {
				continue
			}
			if event["state"] == state {
				return nil
			}
			if event["state"] == "failed" {
				return fmt.Errorf("%s failed: %v", kind, event)
			}
		case <-deadline:
			return fmt.Errorf("no %s %s in a minute", kind, state)
		}
	}
}

// quiet fails when a terminal leaves "attached" during d.
func (p *e2ePhone) quiet(d time.Duration) error {
	deadline := time.After(d)
	for {
		select {
		case event := <-p.events:
			if event["type"] == "terminal" && event["state"] != "attached" {
				return fmt.Errorf("the terminal left attached: %v", event)
			}
		case <-deadline:
			return nil
		}
	}
}

func (p *e2ePhone) shows(text string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if bytes.Contains(p.screen.Bytes(), []byte(text)) {
		return nil
	}
	return fmt.Errorf("the phone never showed %q; it shows %q", text, lastBytes(p.screen.String(), 400))
}
