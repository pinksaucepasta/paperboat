package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/spf13/cobra"
)

// confirmedUpdate answers the wait after a restart: the service came back on version to.
func confirmedUpdate(t *testing.T, to string) {
	original := adminCall
	t.Cleanup(func() { adminCall = original })
	adminCall = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		return adminapi.Response{OK: true, Result: json.RawMessage(`{"last":{"result":"updated","to":"` + to + `","at":"2026-12-30T10:01:00Z"}}`)}, nil
	}
}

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

func TestUpdatePrintsItsStepBeforeTheServiceAnswers(t *testing.T) {
	original := adminDo
	t.Cleanup(func() { adminDo = original })
	for _, json_ := range []bool{false, true} {
		var out, progress bytes.Buffer
		seen := ""
		adminDo = func(context.Context, adminapi.Request) (adminapi.Response, error) {
			seen = progress.String()
			return adminapi.Response{OK: true, Result: json.RawMessage(`{"result":"up_to_date","from":"1"}`)}, nil
		}
		command := &cobra.Command{}
		command.Flags().Bool("json", json_, "")
		command.SetContext(context.Background())
		command.SetOut(&out)
		command.SetErr(&progress)

		if err := adminUpdate(command); err != nil {
			t.Fatal(err)
		}
		want := "Checking for an update and downloading it...\n"
		if json_ {
			want = ""
		}
		if seen != want || progress.String() != want {
			t.Fatalf("json=%v: before the answer %q, in all %q, want %q", json_, seen, progress.String(), want)
		}
	}
}

// The restart and the minute of watching are two steps, and leaving the second one succeeds: the check is the
// service's own.
func TestUpdateStopsWaitingDuringTheCheckWhenThePersonLeaves(t *testing.T) {
	original := adminCall
	t.Cleanup(func() { adminCall = original })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, progress bytes.Buffer
	adminCall = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		if request.Op == adminapi.OpStatus {
			return adminapi.Response{OK: true, Result: json.RawMessage(`{"version":"2","host_ready":true}`)}, nil
		}
		if strings.Contains(progress.String(), "Everything works again.") {
			cancel()
		}
		return adminapi.Response{OK: true, Result: json.RawMessage(`{"version":"2","pending":{"from":"1","to":"2"}}`)}, nil
	}
	command := &cobra.Command{}
	command.Flags().Bool("json", false, "")
	command.SetContext(ctx)
	command.SetOut(&out)
	command.SetErr(&progress)

	err := finishUpdate(command, adminapi.OpUpdateNow, adminapi.Response{Result: json.RawMessage(`{"result":"restarting","from":"1","to":"2","at":"2026-12-24T09:59:00Z"}`)})

	want := "Updating Paperboat from 1 to 2... Connections come back in a few seconds. Terminals, tunnels and private access to this computer keep running.\n" +
		"Everything works again. Checking the new version for a minute... You can close this. If it fails, Paperboat goes back to 1 by itself.\n"
	if err != nil || progress.String() != want || !strings.Contains(out.String(), "its check goes on") {
		t.Fatalf("err=%v progress=%q out=%q", err, progress.String(), out.String())
	}
}
