//go:build linux

package mobile

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// A machine's previews and tunnels open in the browser only as https URLs (console urlOf): a bare host gets https, and
// any other scheme or a URL with credentials is dropped rather than handed to Android.
func TestPublicURLOpensOnlyHTTPS(t *testing.T) {
	for endpoint, want := range map[string]string{
		"app-1.preview.example.test":         "https://app-1.preview.example.test",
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
	row := machineRow(api.UserMachine{ID: "mch_1", DeviceType: "server", DeviceTypeDetected: "laptop", DeviceTypeOverride: &chosen, CanManage: true}, "", nil)
	if row["deviceType"] != "server" || row["deviceTypeDetected"] != "laptop" || *row["deviceTypeOverride"].(*string) != "server" || row["canManage"] != true {
		t.Fatalf("row = %v", row)
	}
	if auto := machineRow(api.UserMachine{ID: "mch_2"}, "", nil); auto["deviceTypeOverride"].(*string) != nil {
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
