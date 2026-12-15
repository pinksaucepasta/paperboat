package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile/atomicfiletest"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// pb send inside a terminal session learns which machines are typing into it from this host's runtime (no server
// round trip, so no edge is needed), and keeps only machines the machine API shows the caller may send files to.
func TestSendDestinationsComeFromTheLocalRuntime(t *testing.T) {
	token := strings.Repeat("t", 40)
	runtime := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/local-file-transfers/destinations" || r.URL.Query().Get("session_id") != "ses_live" || r.Header.Get("Authorization") != "Bearer "+token {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"machine_ids":["machine_laptop","machine_hidden","machine_nofiles","machine_released"]}`))
	}))
	defer runtime.Close()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/machines/machine_laptop":
			writeAPIData(t, w, api.UserMachine{ID: "machine_laptop", Alias: "laptop", State: "online", SeatState: "occupied", Permissions: []string{"terminal", "files"}})
		case "/v1/machines/machine_nofiles":
			writeAPIData(t, w, api.UserMachine{ID: "machine_nofiles", Alias: "viewer", State: "online", SeatState: "occupied", Permissions: []string{"terminal"}})
		case "/v1/machines/machine_released":
			writeAPIData(t, w, api.UserMachine{ID: "machine_released", Alias: "old", State: "offline", SeatState: "released", Permissions: []string{"files"}})
		case "/v1/machines/machine_hidden":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"user_machine_not_found","message":"Machine was not found."}}`))
		default:
			t.Errorf("unexpected API call %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer backend.Close()
	client := api.New(backend.URL, config.Credential{AccessToken: "token"}, nil)

	// Outside a Paperboat terminal on its host nothing is attached, and nothing is asked.
	t.Setenv("PAPERBOAT_FILE_TRANSFER_STAGING_ENDPOINT", "")
	t.Setenv("PAPERBOAT_RUNTIME_AGENT_TOKEN_FILE", "")
	if machines, err := sessionWriterMachines(t.Context(), client, "ses_live"); err != nil || len(machines) != 0 {
		t.Fatalf("outside a session: %v, %v", machines, err)
	}

	tokenFile := filepath.Join(t.TempDir(), "token")
	atomicfiletest.WriteOwnerAndSystemOnly(t, tokenFile, []byte(token))
	t.Setenv("PAPERBOAT_FILE_TRANSFER_STAGING_ENDPOINT", runtime.URL+"/v1/local-file-transfers")
	t.Setenv("PAPERBOAT_RUNTIME_AGENT_TOKEN_FILE", tokenFile)
	machines, err := sessionWriterMachines(t.Context(), client, "ses_live")
	if err != nil || len(machines) != 1 || machines[0].ID != "machine_laptop" {
		t.Fatalf("destinations = %+v, %v; want only the laptop, the one the caller may send files to", machines, err)
	}
	// A session this host does not run has no attached machines here.
	if machines, err := sessionWriterMachines(t.Context(), client, "ses_elsewhere"); err != nil || len(machines) != 0 {
		t.Fatalf("a session on another host: %v, %v", machines, err)
	}
}
