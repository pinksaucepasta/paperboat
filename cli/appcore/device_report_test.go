//go:build linux

package appcore

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

func TestSetAppDeviceNamesTheCallingAppAndItsDevice(t *testing.T) {
	var got api.AppDevice
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/v1/apps/machine_app/device" || json.NewDecoder(r.Body).Decode(&got) != nil {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	c, _ := sendCore(t)
	c.SetDevice("Google Pixel 6a", "16", "1.4.0")
	client := api.New(server.URL, config.Credential{AccessToken: "token", TokenType: "Bearer"}, server.Client())
	if err := client.SetAppDevice(context.Background(), "machine_app", *c.device.Load()); err != nil {
		t.Fatal(err)
	}
	if got != (api.AppDevice{Model: "Google Pixel 6a", OSVersion: "16", AppVersion: "1.4.0"}) {
		t.Fatalf("reported %+v", got)
	}
}
