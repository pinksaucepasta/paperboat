package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

const offlineBuildBox = "build-box is offline; start Paperboat on it (`pb daemon start`) or repair it (`pb doctor`), then retry."

// Every client-side way to find a machine offline names it, in the text exec prints and in every other command's (G-12).
func TestMachineOfflineMessageNamesTheMachine(t *testing.T) {
	offline := api.UserMachine{Alias: "build-box"}
	offline.Capabilities.TerminalHost.Configured = true
	// A zero grace answers at once: the machine is offline and stays so.
	ctx := withTimings(t.Context(), func(timings *commandTimings) { timings.machineBlipGrace = 0 })
	_, waited := waitForMachineOnline(ctx, func() (api.UserMachine, error) { return offline, nil })
	for name, err := range map[string]error{"exec": waited, "terminal host": terminalHostError(offline)} {
		if got := safeExecError(err); got != offlineBuildBox {
			t.Errorf("%s: safeExecError = %q, want %q", name, got, offlineBuildBox)
		}
		if got := commandFailureMessage(err, classifyCommandFailure(err)); got != offlineBuildBox {
			t.Errorf("%s: commandFailureMessage = %q, want %q", name, got, offlineBuildBox)
		}
	}
}

// The server's machine_offline answer carries no name: the command that asked about the machine adds it.
func TestServerMachineOfflineRefusalNamesTheMachine(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":{"code":"machine_offline","message":"This terminal host is offline."}}`)
	}))
	defer server.Close()
	client := api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
	_, err := listTerminalSessionsForTarget(context.Background(), client, environmentTarget{kind: environmentUserMachine, id: "um_1", name: "build-box"})
	if err == nil {
		t.Fatal("the refusal was not returned")
	}
	if got := commandFailureMessage(err, classifyCommandFailure(err)); !strings.HasPrefix(got, offlineBuildBox) {
		t.Fatalf("commandFailureMessage = %q, want %q", got, offlineBuildBox)
	}
}

// A transfer refused because the session host is offline is not blamed on the destination, and the reverse.
func TestTransferRefusalNamesTheOfflineSide(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeAPIData(t, w, map[string]any{"target": map[string]string{"name": "build-box"}})
	}))
	defer server.Close()
	client := api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
	for serverMessage, want := range map[string]string{"Session host is offline.": "build-box", "Destination machine is offline.": "laptop"} {
		refusal := &api.APIError{Status: http.StatusConflict, Code: "machine_offline", ServerMessage: serverMessage}
		err := forTransferMachine(t.Context(), client, "session_1", "laptop", refusal)
		if got := commandFailureMessage(err, classifyCommandFailure(err)); !strings.HasPrefix(got, want+" is offline;") {
			t.Errorf("%s: message = %q, want %s named", serverMessage, got, want)
		}
	}
}

// A send to a teammate's offline machine whose team has no storage says that storage would hold the files.
func TestOfflineTeammateWithoutStorageNamesTheStorage(t *testing.T) {
	err := &api.APIError{Status: http.StatusConflict, Code: "machine_offline", Machine: "build-box", Details: map[string]any{"no_team_storage": true}}
	want := strings.TrimSuffix(offlineBuildBox, ".") + "; or ask a team admin to connect storage (`pb team bucket set`): files then wait there for offline machines."
	if got := commandFailureMessage(err, classifyCommandFailure(err)); got != want {
		t.Errorf("commandFailureMessage = %q, want %q", got, want)
	}
	if got := classifyCLIJSONError(err).Message; got != want {
		t.Errorf("JSON message = %q, want %q", got, want)
	}
}
