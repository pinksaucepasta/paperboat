//go:build linux

package appcore

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
)

// A machine's tunnels open in the browser only as https URLs (console urlOf): a bare host gets https, and
// any other scheme or a URL with credentials is dropped rather than handed to Android.
func TestPublicURLOpensOnlyHTTPS(t *testing.T) {
	for endpoint, want := range map[string]string{
		"app-1.tunnel.example.test":          "https://app-1.tunnel.example.test",
		"https://tun.example.test/path":      "https://tun.example.test/path",
		"  https://tun.example.test  ":       "https://tun.example.test",
		"http://tun.example.test":            "",
		"javascript:alert(1)":                "",
		"intent://x#Intent;end":              "",
		"https://user:pass@tun.example.test": "",
		"":                                   "",
	} {
		if got := publicURL(endpoint); got != want {
			t.Errorf("publicURL(%q) = %q; want %q", endpoint, got, want)
		}
	}
}

// A machine row carries the effective device type, the detected one and the person's choice (null = Automatic).
func TestMachineRowCarriesDeviceType(t *testing.T) {
	chosen := "server"
	row := machineRow(api.UserMachine{ID: "mch_1", DeviceType: "server", DeviceTypeDetected: "laptop", DeviceTypeOverride: &chosen, CanManage: true}, "", "acct_me")
	if row["deviceType"] != "server" || row["deviceTypeDetected"] != "laptop" || *row["deviceTypeOverride"].(*string) != "server" || row["canManage"] != true {
		t.Fatalf("row = %v", row)
	}
	if auto := machineRow(api.UserMachine{ID: "mch_2"}, "", "acct_me"); auto["deviceTypeOverride"].(*string) != nil {
		t.Fatalf("an Automatic machine's override = %v, want null", auto["deviceTypeOverride"])
	}
}

// machine.setDeviceType PATCHes the machine with the chosen id, or "" for Automatic; an unknown id never leaves the
// device, and the server's refusal reaches the person with the step that failed.
func TestSetDeviceTypePatchesTheMachine(t *testing.T) {
	var gotPath, gotBody string
	refuseWith := ""
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPatch {
			refuse(w, http.StatusBadRequest, "invalid_request")
			return
		}
		gotPath, gotBody = r.URL.Path, string(raw)
		w.Header().Set("Content-Type", "application/json")
		if refuseWith != "" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":{"code":"forbidden","message":"`+refuseWith+`"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"id":"mch_1","alias":"nas"}}`)
	})
	for _, deviceType := range []string{"raspberry-pi", "macos", ""} {
		if _, err := c.Call("machine.setDeviceType", `{"machineId":"mch_1","deviceType":"`+deviceType+`"}`); err != nil {
			t.Fatalf("set %q: %v", deviceType, err)
		}
		var body map[string]string
		if err := json.Unmarshal([]byte(gotBody), &body); err != nil || len(body) != 1 || body["device_type"] != deviceType || gotPath != "/v1/machines/mch_1" {
			t.Fatalf("PATCH %s %s, want device_type %q alone", gotPath, gotBody, deviceType)
		}
	}
	gotBody = ""
	for _, args := range []string{`{"machineId":"mch_1","deviceType":"toaster"}`, `{"deviceType":"server"}`} {
		if code := callCode(c, "machine.setDeviceType", args); code != "invalid_request" || gotBody != "" {
			t.Fatalf("%s = %q (sent %q), want invalid_request and nothing sent", args, code, gotBody)
		}
	}
	refuseWith = "Only an owner can change this machine."
	_, err := c.Call("machine.setDeviceType", `{"machineId":"mch_1","deviceType":"server"}`)
	if err == nil || !strings.Contains(err.Error(), "forbidden") || !strings.Contains(err.Error(), "could not change this machine's icon") ||
		!strings.Contains(err.Error(), "Check your permissions") {
		t.Fatalf("a refusal = %v, want the step and the core's standard permission text (403 text is fixed, see refusalText)", err)
	}
}

// machine.rename sends the console's request with the typed name made valid; a blank name never leaves the device, and
// the server's refusals read as sentences about the name.
func TestRenameMachine(t *testing.T) {
	var sent, code string
	status := http.StatusOK
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPatch {
			refuse(w, http.StatusBadRequest, "invalid_request")
			return
		}
		sent = r.URL.Path + " " + string(raw)
		if status != http.StatusOK {
			refuse(w, status, code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"id":"mch_1","alias":"zoes-mac"}}`)
	})
	out, err := c.Call("machine.rename", `{"machineId":"mch_1","name":"Zoë's Mac"}`)
	if err != nil || !strings.Contains(out, `"zoes-mac"`) || sent != `/v1/machines/mch_1 {"alias":"zoes-mac"}` {
		t.Fatalf("rename = %q, %v; sent %q", out, err, sent)
	}
	sent = ""
	for _, args := range []string{`{"machineId":"mch_1","name":"  "}`, `{"name":"nas"}`} {
		if got := callCode(c, "machine.rename", args); got != "invalid_request" || sent != "" {
			t.Fatalf("%s = %q (sent %q), want invalid_request and nothing sent", args, got, sent)
		}
	}
	for _, test := range []struct {
		status           int
		code, name, want string
	}{
		{http.StatusBadRequest, "invalid_machine_name", "ssh", "“ssh” cannot be a machine name"},
		{http.StatusConflict, "machine_name_conflict", "NAS", "refused"}, // the server's sentence says what has the name,
		{http.StatusForbidden, "forbidden", "nas", "could not rename this machine"},
	} {
		status, code = test.status, test.code
		if _, err := c.Call("machine.rename", `{"machineId":"mch_1","name":"`+test.name+`"}`); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s = %v, want %q", test.code, err, test.want)
		}
	}
}

// A newer app on an older server says so once, and with every failure the server's age can cause.
func TestANewerAppSaysThatTheServerIsOlder(t *testing.T) {
	previous := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = previous })
	buildinfo.Version = "2026.12.30.1"
	const notice = "This app 2026.12.30.1 is newer than your server (2026.12.23.3). Ask your admin to update it."
	var refusal atomic.Pointer[string]
	var named atomic.Value
	named.Store("2026.12.23.3")
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/client/update-policy" {
			_, _ = io.WriteString(w, `{"data":{"schema":"paperboat.client-update-policy/v1","revision":0,"minimum_version":"","reason":"","server_version":"`+named.Load().(string)+`"}}`)
			return
		}
		if code := refusal.Load(); code != nil && r.URL.Path != "/v1/client-configuration" {
			refuse(w, map[string]int{"not_on_this_server": 404, "forbidden": 403}[*code], *code)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"version":"1","machines_url":"https://console.example.test/machines","features":[],"installer_server_url":"https://api.example.test"}}`)
	})
	if first, again := call(t, c, "server.features", `{}`), call(t, c, "server.features", `{}`); first["notice"] != notice || again["notice"] != "" {
		t.Fatalf("said %v, then %v", first["notice"], again["notice"])
	}
	for code, said := range map[string]bool{"not_on_this_server": true, "forbidden": false} {
		refusal.Store(&code)
		if _, err := c.Call("machines.list", `{}`); err == nil || strings.Contains(err.Error(), notice) != said {
			t.Errorf("%s: %v", code, err)
		}
	}
	named.Store("2026.12.30.1") // the admin updated it
	missing := "not_on_this_server"
	refusal.Store(&missing)
	if _, err := c.Call("machines.list", `{}`); err == nil || strings.Contains(err.Error(), notice) {
		t.Errorf("after the server's update: %v", err)
	}
}
