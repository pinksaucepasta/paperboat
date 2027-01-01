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

	var personalID, teamID, personalFileID, teamFileID string
	const personalContent, teamContent = "inbox-personal-ok", "inbox-team-ok"
	e.step("find both machines, send an inbox file to the personal one, and move the team one to "+e2eTeam, func() error {
		var err error
		if personalID, err = findMachine("personal", personal); err != nil {
			return err
		}
		if teamID, err = findMachine("personal", team); err != nil {
			return err
		}
		if personalFileID, err = e.deliverInboxFile(team, personal, "personal", "inbox-personal.txt", personalContent); err != nil {
			return err
		}
		if err := e.teamWrite(personal, "team", "machine", "transfer-to-team", e2eTeam, teamID, "--yes"); err != nil {
			return err
		}
		if err := e.teamWrite(personal, "team", "machine", "grant", e2eTeam, teamID, "--member", e.who.Owner.ID, "--capability", "terminal,exec,files,tunnel_manage"); err != nil {
			return err
		}
		teamFileID, err = e.deliverInboxFile(personal, team, e2eTeam, "inbox-team.txt", teamContent)
		return err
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

	targets := []struct {
		label, machine, machineID, workspace, fileID, content string
	}{
		{"personal", personal, personalID, "personal", personalFileID, personalContent},
		{"team", team, teamID, e2eTeam, teamFileID, teamContent},
	}
	for _, target := range targets {
		e.step(target.label+" inbox share link serves the received file", func() error {
			expires := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
			raw, _ := json.Marshal(map[string]any{"file_ids": []string{target.fileID}, "access_mode": "private", "expires_at": expires})
			path := "/v1/machines/" + target.machineID + "/inbox/share?workspace=" + url.QueryEscape(target.workspace)
			status, data, code, message, err := e.consoleJSON(owner, http.MethodPost, path, raw)
			if err != nil {
				return err
			}
			var endpoint string
			switch status {
			case http.StatusOK:
				endpoint, _ = data["stable_endpoint"].(string)
			case http.StatusAccepted:
				tunnelID, _ := data["resource_id"].(string)
				if data["kind"] != "operation" || tunnelID == "" {
					return fmt.Errorf("POST %s: status 202 without operation resource_id: %v", path, data)
				}
				if err := waitFor(time.Minute, func() error {
					getStatus, tunnel, getCode, getMessage, err := e.consoleJSON(owner, http.MethodGet, "/v1/tunnels/"+tunnelID, nil)
					if err != nil {
						return err
					}
					if getStatus != http.StatusOK {
						return fmt.Errorf("GET /v1/tunnels/%s: status %d code=%q message=%q", tunnelID, getStatus, getCode, getMessage)
					}
					endpoint, _ = tunnel["stable_endpoint"].(string)
					if endpoint == "" {
						return fmt.Errorf("tunnel %s has no stable_endpoint yet: %v", tunnelID, tunnel)
					}
					return nil
				}); err != nil {
					return err
				}
			default:
				return fmt.Errorf("POST %s: status %d code=%q message=%q data=%v", path, status, code, message, data)
			}
			if endpoint == "" {
				return fmt.Errorf("POST %s: status %d had no stable_endpoint: %v", path, status, data)
			}
			return e.openPrivateAsOwner(ownerAPI, endpoint, target.content)
		})
	}

	var phoneID, phoneToken string
	e.step("sign in a phone app for inbox send", func() error {
		var err error
		phoneID, phoneToken, err = e.signInPhone(owner)
		return err
	})
	for _, target := range targets {
		e.step(target.label+" inbox send holds the file unchanged for the app", func() error {
			raw, _ := json.Marshal(map[string]any{"app_id": phoneID})
			path := "/v1/machines/" + target.machineID + "/inbox/" + target.fileID + "/send?workspace=" + url.QueryEscape(target.workspace)
			status, data, code, message, err := e.consoleJSON(owner, http.MethodPost, path, raw)
			if err != nil {
				return err
			}
			deliveryID, _ := data["delivery_id"].(string)
			if status != http.StatusOK || deliveryID == "" {
				return fmt.Errorf("POST %s: status %d code=%q message=%q data=%v", path, status, code, message, data)
			}
			status, listed, code, message, err := e.bearerJSON(phoneToken, http.MethodGet, "/v1/app-deliveries", nil)
			if err != nil || status != http.StatusOK {
				return fmt.Errorf("GET /v1/app-deliveries: status %d code=%q message=%q err=%v", status, code, message, err)
			}
			found := false
			if items, ok := listed["deliveries"].([]any); ok {
				for _, item := range items {
					d, _ := item.(map[string]any)
					bytesCount, _ := d["total_bytes"].(float64)
					count, _ := d["file_count"].(float64)
					if d["id"] == deliveryID && d["machine_id"] == target.machineID && int(count) == 1 && int(bytesCount) == len(target.content) {
						found = true
					}
				}
			}
			if !found {
				return fmt.Errorf("delivery %s (%d bytes on %s) not listed for the app: %v", deliveryID, len(target.content), target.machineID, listed)
			}
			status, grant, code, message, err := e.bearerJSON(phoneToken, http.MethodPost, "/v1/app-deliveries/"+deliveryID+"/descriptor", []byte(`{}`))
			if err != nil || status != http.StatusOK {
				return fmt.Errorf("POST /v1/app-deliveries/%s/descriptor: status %d code=%q message=%q err=%v", deliveryID, status, code, message, err)
			}
			desc, _ := grant["descriptor"].(map[string]any)
			grantAuth, _ := desc["auth"].(map[string]any)
			if token, _ := grantAuth["token"].(string); token == "" {
				return fmt.Errorf("app delivery descriptor has no token: %v", grant)
			}
			out, err := e.docker(target.machine, "python3", "-c", `import glob,sys
want=sys.argv[1].encode()
matches=[p for p in glob.glob('/var/lib/**/*.content', recursive=True)+glob.glob('/home/**/*.content', recursive=True) if open(p,'rb').read()==want]
print('\n'.join(matches))`, target.content)
			if err != nil || strings.TrimSpace(out) == "" {
				all, _ := e.docker(target.machine, "bash", "-c", `find / -xdev -type f -name '*.content' -printf '%p %s\n' 2>/dev/null`)
				return fmt.Errorf("no spool file on %s matches %q (err=%v; spool=%s)", target.machine, target.content, err, strings.TrimSpace(all))
			}
			return nil
		})
	}

	for _, target := range targets {
		e.step(target.label+" console terminal create and close", func() error {
			ws := "?workspace=" + url.QueryEscape(target.workspace)
			raw, _ := json.Marshal(map[string]any{"name": "console-" + target.label})
			createPath := "/v1/machines/" + target.machineID + "/terminal-sessions" + ws
			status, data, code, message, err := e.consoleJSON(owner, http.MethodPost, createPath, raw)
			if err != nil {
				return err
			}
			sessionID, _ := data["id"].(string)
			if status != http.StatusCreated || sessionID == "" {
				return fmt.Errorf("POST %s: status %d code=%q message=%q data=%v", createPath, status, code, message, data)
			}
			findState := func(extra string) (string, error) {
				path := createPath + extra
				status, listed, code, message, err := e.consoleJSON(owner, http.MethodGet, path, nil)
				if err != nil || status != http.StatusOK {
					return "", fmt.Errorf("GET %s: status %d code=%q message=%q err=%v", path, status, code, message, err)
				}
				items, _ := listed["items"].([]any)
				for _, item := range items {
					s, _ := item.(map[string]any)
					if s["id"] == sessionID {
						state, _ := s["state"].(string)
						return state, nil
					}
				}
				return "", fmt.Errorf("terminal session %s not listed in %v", sessionID, listed)
			}
			if err := waitFor(time.Minute, func() error {
				state, err := findState("")
				if err != nil {
					return err
				}
				if state != "running" {
					return fmt.Errorf("terminal session %s state=%q, want running", sessionID, state)
				}
				return nil
			}); err != nil {
				return err
			}
			closePath := "/v1/machines/" + target.machineID + "/terminal-sessions/" + sessionID + "/close" + ws
			status, closed, code, message, err := e.consoleJSON(owner, http.MethodPost, closePath, []byte(`{}`))
			if err != nil {
				return err
			}
			if status != http.StatusOK || closed["operation_state"] != "applied" {
				return fmt.Errorf("POST %s: status %d code=%q message=%q data=%v, want 200 applied", closePath, status, code, message, closed)
			}
			return waitFor(30*time.Second, func() error {
				state, err := findState("&closed=true")
				if err != nil {
					return err
				}
				if state != "closed" {
					return fmt.Errorf("terminal session %s state=%q after close, want closed", sessionID, state)
				}
				return nil
			})
		})
	}
}

func (e *e2eCore) deliverInboxFile(from, to, workspace, name, content string) (string, error) {
	src := "/home/pbt/" + name
	if _, err := e.docker(from, "sudo", "-u", "pbt", "bash", "-c", fmt.Sprintf("printf %%s %q >%s", content, src)); err != nil {
		return "", err
	}
	sendArgs := []string{"--workspace", workspace, "send", src, "--to", to}
	if err := waitFor(90*time.Second, func() error { _, err := e.pb(from, sendArgs...); return err }); err != nil {
		return "", err
	}
	inboxPath, err := e.pb(to, "inbox", "path")
	if err != nil {
		return "", err
	}
	root := strings.TrimSpace(inboxPath)
	if err := waitFor(30*time.Second, func() error {
		got, err := e.docker(to, "cat", root+"/"+name)
		if err != nil || got != content {
			return fmt.Errorf("%s/%s: got %q (%v), want %q", root, name, got, err, content)
		}
		return nil
	}); err != nil {
		return "", err
	}
	id, err := e.docker(to, "sudo", "-u", "pbt", "python3", "-c", `import hashlib,hmac,os,sys
root,name=sys.argv[1],sys.argv[2]
p=os.path.join(root,'.paperboat-ids.key')
try:
    fd=os.open(p,os.O_WRONLY|os.O_CREAT|os.O_EXCL,0o600)
    with os.fdopen(fd,'wb') as f: f.write(os.urandom(32))
except FileExistsError:
    pass
key=open(p,'rb').read()
print(hmac.new(key,name.encode(),hashlib.sha256).hexdigest()[:16])`, root, name)
	if err != nil {
		return "", fmt.Errorf("file id for %s/%s: %w", root, name, err)
	}
	return strings.TrimSpace(id), nil
}

func (e *e2eCore) signInPhone(owner *mxAuth) (string, string, error) {
	authBody, _ := json.Marshal(map[string]any{
		"client_id": "paperboat", "client_label": "E2E Phone", "device_type": "app", "os": "android",
		"installation_id": "e2e-phone-" + e.id,
		"scopes":          []string{"account:read", "machines:read", "machines:connect", "session:refresh", "tunnels:read", "inbox:share", "diagnostics:upload"},
	})
	status, started, code, message, err := e.bearerJSON("", http.MethodPost, "/v1/auth/device/authorize", authBody)
	if err != nil || status != http.StatusOK {
		return "", "", fmt.Errorf("device authorize: status %d code=%q message=%q err=%v", status, code, message, err)
	}
	deviceCode, _ := started["device_code"].(string)
	userCode, _ := started["user_code"].(string)
	if deviceCode == "" || userCode == "" {
		return "", "", fmt.Errorf("device authorize missing codes: %v", started)
	}
	status, _, code, message, err = e.consoleJSON(owner, http.MethodPost, "/v1/auth/device/requests/"+userCode+"/approve", nil)
	if err != nil || status != http.StatusOK {
		return "", "", fmt.Errorf("device approve: status %d code=%q message=%q err=%v", status, code, message, err)
	}
	tokenBody, _ := json.Marshal(map[string]any{"client_id": "paperboat", "device_code": deviceCode})
	status, issued, code, message, err := e.bearerJSON("", http.MethodPost, "/v1/auth/device/token", tokenBody)
	if err != nil || status != http.StatusOK {
		return "", "", fmt.Errorf("device token: status %d code=%q message=%q err=%v", status, code, message, err)
	}
	phoneID, _ := issued["machine_id"].(string)
	accessToken, _ := issued["access_token"].(string)
	if phoneID == "" || accessToken == "" {
		return "", "", fmt.Errorf("device token missing phone id or token: %v", issued)
	}
	return phoneID, accessToken, nil
}

func (e *e2eCore) bearerJSON(token, method, path string, body []byte) (int, map[string]any, string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, e.serverURL()+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, "", "", err
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := e.serverClient.Do(request)
	if err != nil {
		return 0, nil, "", "", err
	}
	defer response.Body.Close()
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
