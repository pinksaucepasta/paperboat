package main

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// Every request in a row is a round trip the person waits for (0.2 s and more far from the server), and every request at
// all is work for the server. This is what each action may cost: more fails here. Lower a number when an action gets
// cheaper; raise one only for a request the action cannot do without.
func TestActionsStayWithinTheirRequests(t *testing.T) {
	file := filepath.Join(t.TempDir(), "budget.bin")
	if err := os.WriteFile(file, []byte("budget"), 0o600); err != nil {
		t.Fatal(err)
	}
	own, longAgo := countedMachine("account_me"), time.Now().Add(-3*time.Hour)
	offline := own
	offline.RuntimeState = "offline"
	listed := func(online bool) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			machine := api.UserMachine{ID: own.ID, EnvironmentID: own.EnvironmentID, Alias: own.Alias, Ownership: "personal", OwnerAccount: "account_me", State: "online", Online: online, LastSeenAt: &longAgo, Platform: "linux", InstallationGeneration: 1, Capabilities: api.MachineCapabilities{FileReceive: api.MachineCapability{Configured: true}}}
			if !online {
				machine.State = "offline"
			}
			writeAPIData(t, w, map[string]any{"items": []api.UserMachine{machine}, "pagination": api.Pagination{Limit: 200, Total: 1}})
		}
	}
	refused := func(status int, code string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"code":"` + code + `","message":"refused"}}`))
		}
	}
	prepared := func(w http.ResponseWriter, _ *http.Request) {
		// No endpoint: the send ends before any peer work, which asks the server nothing (TestNewStreamToOwnMachineDialsOnThePersonalPair).
		writeAPIData(t, w, api.SendPrepareResponse{Request: api.TeamInboxRequest{RequestID: "request_own", Status: "not_required"}, FileTransferMode: "automatic", Descriptor: &api.FileTransfer{DestinationMachineID: own.ID, Auth: api.AuthMaterial{Method: "bearer", Token: "t", AccessSessionID: "session_own"}}})
	}
	released := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	for name, test := range map[string]struct {
		machine      localapi.MachineStatus
		answers      map[string]http.HandlerFunc
		args         []string
		rounds       []int
		inRow, total int
	}{
		"send to an own machine": {own, map[string]http.HandlerFunc{"POST /v1/sends/prepare": prepared, "POST /v1/file-transfer-sessions/release": released},
			[]string{"send", file, "--to", own.Alias}, nil, 1, 2},
		"send to an offline machine": {offline, map[string]http.HandlerFunc{"GET /v1/machines": listed(false), "POST /v1/sends/prepare": refused(http.StatusConflict, "machine_offline")},
			[]string{"send", file, "--to", own.Alias}, nil, 2, 2},
		"ls":                  {own, map[string]http.HandlerFunc{"GET /v1/machines": listed(true)}, []string{"ls"}, nil, 1, 1},
		"status":              {own, nil, []string{"status"}, nil, 0, 0},
		"status of a machine": {own, nil, []string{"status", own.Alias}, nil, 0, 0},
		"exit use":            {own, nil, []string{"exit", "use", own.Alias}, []int{2}, 1, 2},
		"exit offer":          {own, nil, []string{"exit", "offer", own.Alias}, nil, 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			names, inRow, all, err := runCountedToTheEnd(t, []localapi.MachineStatus{test.machine}, test.rounds, test.answers, test.args...)
			if len(all) == 0 && test.total > 0 {
				t.Fatalf("no request was made: %v", err)
			}
			if inRow > test.inRow || len(all) > test.total {
				t.Errorf("%d requests in a row, %d in all; at most %d and %d.\nbefore the prompt: %q\nin all: %q\nerr: %v", inRow, len(all), test.inRow, test.total, names, all, err)
			}
		})
	}
}
