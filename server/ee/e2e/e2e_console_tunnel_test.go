package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
)

// TestE2EConsoleTunnel creates private web tunnels through the console route (POST /v1/machines/{id}/tunnels ->
// /v1/tunnel-creates -> machine POST /v1/tunnels) in the personal workspace and in a team workspace, opens both through
// the edge as their owner, and checks that a taken name comes back with its own code and message.
func TestE2EConsoleTunnel(t *testing.T) {
	const personal, team = "e2e-a", "e2e-t"
	e := startE2E(t, []string{personal, team})
	owner := &mxAuth{session: e2eSession, csrf: e2eCSRF}
	ownerAPI := e.apiOf(owner)

	findMachine := func(workspace, alias string) (string, error) {
		var listed struct {
			Machines []struct{ ID, Alias string }
		}
		if err := e.pbJSON(&listed, personal, "--workspace", workspace, "machine", "list"); err != nil {
			return "", err
		}
		for _, m := range listed.Machines {
			if m.Alias == alias {
				return m.ID, nil
			}
		}
		return "", fmt.Errorf("%s is not in the %s machine list: %+v", alias, workspace, listed.Machines)
	}

	var personalID, teamID string
	e.step("find both machines and move the team one to "+e2eTeam, func() error {
		var err error
		if personalID, err = findMachine("personal", personal); err != nil {
			return err
		}
		if teamID, err = findMachine("personal", team); err != nil {
			return err
		}
		if err := e.teamWrite(personal, "team", "machine", "transfer-to-team", e2eTeam, teamID, "--yes"); err != nil {
			return err
		}
		return e.teamWrite(personal, "team", "machine", "grant", e2eTeam, teamID, "--member", e.who.Owner.ID, "--capability", "tunnel_manage")
	})

	create := func(machineID string, body map[string]any) (int, map[string]any, string, string, error) {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, "", "", err
		}
		return e.consoleJSON(owner, http.MethodPost, "/v1/machines/"+machineID+"/tunnels", raw)
	}
	createReady := func(machine, machineID, workspace, name, port, marker string) (string, error) {
		if err := e.serveMarker(machine, port, marker); err != nil {
			return "", err
		}
		body := map[string]any{
			"workspace": workspace, "name": name, "access_mode": "private",
			"origin": map[string]any{"scheme": "http", "address": "127.0.0.1:" + port},
		}
		var endpoint string
		err := waitFor(routeReturnsWithin, func() error {
			status, data, code, message, err := create(machineID, body)
			if err != nil {
				return err
			}
			if status == http.StatusConflict && code == "machine_offline" || status == http.StatusServiceUnavailable && code == "machine_unavailable" {
				return fmt.Errorf("status %d %s: %s", status, code, message)
			}
			if status != http.StatusCreated {
				return backoffStop{fmt.Errorf("POST /v1/machines/%s/tunnels (%s): status %d code=%q message=%q", machineID, workspace, status, code, message)}
			}
			endpoint, _ = data["stable_endpoint"].(string)
			if endpoint == "" {
				return backoffStop{fmt.Errorf("created tunnel has no stable_endpoint: %v", data)}
			}
			return nil
		})
		return endpoint, err
	}

	var personalEndpoint, teamEndpoint string
	e.step("personal private web tunnel made from the console", func() error {
		var err error
		personalEndpoint, err = createReady(personal, personalID, "personal", "console-personal", "8081", "console-personal-ok")
		return err
	})
	e.step("open personal private web tunnel through the edge as its owner", func() error {
		return e.openPrivateAsOwner(ownerAPI, personalEndpoint, "console-personal-ok")
	})
	e.step("team private web tunnel made from the console", func() error {
		var err error
		teamEndpoint, err = createReady(team, teamID, e2eTeam, "console-team", "8082", "console-team-ok")
		return err
	})
	e.step("open team private web tunnel through the edge as its owner", func() error {
		return e.openPrivateAsOwner(ownerAPI, teamEndpoint, "console-team-ok")
	})
	e.step("a taken name returns its own code and message", func() error {
		status, _, code, message, err := create(personalID, map[string]any{
			"workspace": "personal", "name": "console-personal", "access_mode": "private",
			"origin": map[string]any{"scheme": "http", "address": "127.0.0.1:8081"},
		})
		if err != nil {
			return err
		}
		if status != http.StatusConflict || code != "tunnel_name_conflict" || message == "" {
			return fmt.Errorf("duplicate create answered status %d code=%q message=%q, want 409 tunnel_name_conflict with a message", status, code, message)
		}
		return nil
	})
}

func (e *e2eCore) consoleJSON(a *mxAuth, method, path string, body []byte) (int, map[string]any, string, string, error) {
	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		return 0, nil, "", "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, e.serverURL()+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, "", "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	request.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: a.session})
	request.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: a.csrf})
	request.Header.Set(auth.CSRFHeaderName, a.csrf)
	request.Header.Set("Origin", e.serverURL())
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Idempotency-Key", hex.EncodeToString(key))
	response, err := e.serverClient.Do(request)
	if err != nil {
		return 0, nil, "", "", err
	}
	defer response.Body.Close()
	for _, c := range response.Cookies() {
		switch c.Name {
		case auth.SessionCookieName:
			a.session = c.Value
		case auth.CSRFCookieName:
			a.csrf = c.Value
		}
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return response.StatusCode, nil, "", "", err
	}
	var out struct {
		Data  map[string]any `json:"data"`
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	if out.Error != nil {
		return response.StatusCode, out.Data, out.Error.Code, out.Error.Message, nil
	}
	return response.StatusCode, out.Data, "", "", nil
}

func (e *e2eCore) openPrivateAsOwner(ownerAPI e2eAPI, endpoint, marker string) error {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return fmt.Errorf("invalid tunnel endpoint %q: %v", endpoint, err)
	}
	client, err := e.clientTrusting(filepath.Join(e.work, "pebble-roots.pem"), func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(e.gateway, "443"))
	})
	if err != nil {
		return err
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return err
	}
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	signedIn := false
	return waitFor(2*time.Minute, func() error {
		request, err := http.NewRequest(http.MethodGet, endpoint+"/", nil)
		if err != nil {
			return backoffStop{err}
		}
		request.Header.Set("Sec-Fetch-Site", "none")
		request.Header.Set("Sec-Fetch-Mode", "navigate")
		request.Header.Set("Sec-Fetch-Dest", "document")
		response, err := client.Do(request)
		if err != nil {
			return err
		}
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 4096))
		response.Body.Close()
		if readErr != nil {
			return readErr
		}
		if response.StatusCode == http.StatusOK {
			if string(body) != marker {
				return fmt.Errorf("GET %s/: got %q, want %q", endpoint, lastBytes(string(body), 200), marker)
			}
			return nil
		}
		if response.StatusCode == http.StatusSeeOther && !signedIn {
			location, err := url.Parse(response.Header.Get("Location"))
			if err != nil {
				return backoffStop{fmt.Errorf("bad sign-in redirect: %w", err)}
			}
			tx := location.Query().Get("transaction_id")
			if tx == "" {
				return backoffStop{fmt.Errorf("sign-in redirect has no transaction_id: %s", location)}
			}
			issued, err := ownerAPI(http.MethodPost, "/v1/browser-access/issue", map[string]any{"transaction_id": tx})
			if err != nil {
				return err
			}
			if denied, _ := issued["denied"].(bool); denied {
				return fmt.Errorf("browser-access/issue denied the owner for %s", endpoint)
			}
			handoff, _ := issued["handoff"].(string)
			if handoff == "" {
				return backoffStop{fmt.Errorf("browser-access/issue returned no handoff: %v", issued)}
			}
			form := url.Values{"transaction_id": {tx}, "handoff": {handoff}}.Encode()
			cb, err := http.NewRequest(http.MethodPost, endpoint+"/.paperboat/access/callback", strings.NewReader(form))
			if err != nil {
				return backoffStop{err}
			}
			cb.Header.Set("Origin", e.serverURL())
			cb.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			cbResp, err := client.Do(cb)
			if err != nil {
				return err
			}
			cbBody, _ := io.ReadAll(io.LimitReader(cbResp.Body, 4096))
			cbResp.Body.Close()
			if cbResp.StatusCode != http.StatusSeeOther {
				return fmt.Errorf("callback answered %s: %s", cbResp.Status, lastBytes(string(cbBody), 200))
			}
			signedIn = true
			return fmt.Errorf("signed in; retrying GET %s/", endpoint)
		}
		return fmt.Errorf("GET %s/: status %s body=%q", endpoint, response.Status, lastBytes(string(body), 200))
	})
}
