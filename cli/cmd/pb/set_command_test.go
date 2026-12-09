package main

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

func TestSetUserSendsOneSetUserRequest(t *testing.T) {
	original := adminDo
	t.Cleanup(func() { adminDo = original })
	var got adminapi.Request
	adminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		got = request
		return adminapi.Response{OK: true}, nil
	}
	command := setCommand()
	var out bytes.Buffer
	command.SetOut(&out)
	command.SetArgs([]string{"--user", "bob"})
	if err := command.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	var args adminapi.SetUserArgs
	if got.Op != adminapi.OpSetUser || json.Unmarshal(got.Args, &args) != nil || args.User != "bob" {
		t.Fatalf("sent %+v", got)
	}
	command = setCommand()
	command.SetArgs(nil)
	if err := command.ExecuteContext(t.Context()); err == nil {
		t.Fatal("pb set without --user was accepted")
	}
}
