package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// Plain pb update asks paperboatd (OpUpdateNow) and pb update status reads OpUpdateState; no path, URL or version
// is sent.
func TestUpdateAsksTheServiceAndSendsNoSource(t *testing.T) {
	original := adminDo
	t.Cleanup(func() { adminDo = original })
	var sent []adminapi.Request
	adminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		sent = append(sent, request)
		return adminapi.Response{OK: true, Result: []byte(`{"message":"Paperboat is up to date."}`)}, nil
	}
	command := updateCommand()
	var out bytes.Buffer
	command.SetOut(&out)
	command.SetArgs([]string{"--yes"})
	if err := command.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || sent[0].Op != adminapi.OpUpdateNow || len(sent[0].Args) != 0 || out.String() != "Paperboat is up to date.\n" {
		t.Fatalf("sent %+v out %q", sent, out.String())
	}
	command = updateCommand()
	command.SetOut(&out)
	command.SetArgs([]string{"status", "--json"})
	if err := command.ExecuteContext(t.Context()); err != nil || len(sent) != 2 || sent[1].Op != adminapi.OpUpdateState {
		t.Fatalf("status: %v %+v", err, sent)
	}
}
