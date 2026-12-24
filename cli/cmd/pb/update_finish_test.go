package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/spf13/cobra"
)

func TestUpdateSaysThatTheRestartWentBack(t *testing.T) {
	original := adminCall
	t.Cleanup(func() { adminCall = original })
	adminCall = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		return adminapi.Response{OK: true, Result: json.RawMessage(`{"version":"1","last":{"result":"rolled_back","to":"2","at":"2026-12-24T10:00:00Z","error":"the host process did not become ready within 1m30s"}}`)}, nil
	}
	command := &cobra.Command{}
	command.Flags().Bool("json", true, "")
	command.SetContext(context.Background())

	err := finishUpdate(command, adminapi.OpUpdateFrom, adminapi.Response{Result: json.RawMessage(`{"result":"restarting","from":"1","to":"2","at":"2026-12-24T09:59:00Z"}`)})
	got := classifyCLIJSONFailure(err, classifyCommandFailure(err))

	if got.Code != "update_rolled_back" || got.StateChanged != false || got.FailedStep != "the host process did not become ready within 1m30s" {
		t.Fatalf("code=%q state_changed=%v failed_step=%q err=%v", got.Code, got.StateChanged, got.FailedStep, err)
	}
}
