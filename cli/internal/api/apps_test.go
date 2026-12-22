package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

func TestRenamePhoneKeepsTheTypedName(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPatch || r.URL.Path != "/v1/machines/machine_1" || string(body) != `{"alias":"Kitchen phone"}` {
			t.Errorf("request %s %s %s", r.Method, r.URL, body)
		}
		writeData(w, http.StatusOK, UserMachine{ID: "machine_1", Alias: "Kitchen phone", Phone: &Phone{}})
	}))
	defer server.Close()
	renamed, err := New(server.URL, config.Credential{AccessToken: "token"}, nil).RenamePhone(context.Background(), "machine_1", "Kitchen phone")
	if err != nil || renamed.Alias != "Kitchen phone" {
		t.Fatalf("rename = %+v %v", renamed, err)
	}
}
