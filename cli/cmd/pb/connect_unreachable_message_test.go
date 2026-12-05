package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
)

func TestConnectNamesAnUnreachableTargetInsteadOfTheGenericFailure(t *testing.T) {
	refusal := &api.APIError{Status: http.StatusConflict, Code: resolver.MachineUnreachableCode, Message: "studio-mac is not reachable from Paperboat right now: it may be offline, or cut off from the Paperboat service. Check it with `pb status`, then retry"}
	err := fmt.Errorf("connect: %w", refusal)
	message := commandFailureMessage(err, classifyCommandFailure(err))
	if !strings.Contains(message, "studio-mac is not reachable from Paperboat right now") || strings.Contains(message, "could not finish") {
		t.Fatalf("message = %q", message)
	}
}

// The server's 409 goes through the real response decoder (which puts a generic sentence in Message): pb and --json
// print the server's own words.
func TestSendShowsTheMissingEdgeMessageVerbatim(t *testing.T) {
	const want = "No Paperboat-managed edge serves this account; terminal file transfers need one."
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"no_edge_for_account","message":"` + want + `"}}`))
	}))
	defer server.Close()
	_, callErr := api.New(server.URL, config.Credential{AccessToken: "token"}, nil).PrepareSend(context.Background(), api.SendPrepareRequest{
		DestinationMachineID: "machine_dst", SourceMachineID: "machine_src", RequestID: "request_1", OperationID: "operation_1", BatchID: "batch_1",
		Files: []api.TeamInboxFile{{Basename: "a.bin", Size: 1, SHA256: strings.Repeat("0", 64)}}, ExpiresAt: time.Now().Add(time.Minute), DeclaredBytes: 1,
	})
	err := fmt.Errorf("send: %w", callErr)
	if message := commandFailureMessage(err, classifyCommandFailure(err)); !strings.Contains(message, want) || !strings.Contains(message, "no_edge_for_account") || strings.Contains(message, "resource state changed") {
		t.Fatalf("message = %q", message)
	}
	if got := classifyCLIJSONFailure(err, classifyCommandFailure(err)); got.Code != "no_edge_for_account" || !strings.Contains(got.Message, want) {
		t.Fatalf("json = %+v", got)
	}
}
