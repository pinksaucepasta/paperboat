package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
	command.SetArgs(nil)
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

// Restores main 15fc66e584 TestUpdateFromSaysWhenItIsAlreadyOnThatVersion: the service answers with its outcome
// record (no message), and pb says in a sentence that nothing changed, or from which version to which it updated.
func TestUpdateFromSaysWhenItIsAlreadyOnThatVersion(t *testing.T) {
	release := filepath.Join(t.TempDir(), "pb")
	if err := os.WriteFile(release, []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	original := adminDo
	t.Cleanup(func() { adminDo = original })
	confirmedUpdate(t, "2026.10.20.12")
	for _, test := range []struct {
		name, answer, want string
		args               []string
	}{
		{"up to date", `{"result":"up_to_date","from":"2026.10.20.12"}`, "Paperboat is already on 2026.10.20.12.", nil},
		{"installing", `{"result":"restarting","from":"2026.10.20.8","to":"2026.10.20.12"}`, "Updated Paperboat from 2026.10.20.8 to 2026.10.20.12.", nil},
		{"installing a file", `{"result":"restarting","from":"2026.10.20.8","to":"2026.10.20.12"}`, "Updated Paperboat from 2026.10.20.8 to 2026.10.20.12.", []string{"--from", release}},
	} {
		adminDo = func(context.Context, adminapi.Request) (adminapi.Response, error) {
			return adminapi.Response{OK: true, Result: []byte(test.answer)}, nil
		}
		if code, stdout, stderr := runUpdateCLI(t, test.args...); code != 0 || !strings.Contains(stdout, test.want) || strings.Contains(stdout, "took the update") {
			t.Errorf("%s: code=%d stdout=%q stderr=%q", test.name, code, stdout, stderr)
		}
	}
}

// AB4: with a corrupt pending.json the service answers with the state it could read and the failure; pb update
// status shows that state (JSON and text), then still fails.
func TestUpdateStatusShowsPartialStateBesideTheFailure(t *testing.T) {
	original := adminDo
	t.Cleanup(func() { adminDo = original })
	corrupt := errors.New("pending.json is corrupt")
	adminDo = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		return adminapi.Response{Code: adminapi.CodeFailed, Result: []byte(`{"version":"2026.10.20.8","available":"2026.10.20.12"}`)}, corrupt
	}
	for _, args := range [][]string{{"status", "--json"}, {"status"}} {
		command := updateCommand()
		var out bytes.Buffer
		command.SetOut(&out)
		command.SetArgs(args)
		if err := command.ExecuteContext(t.Context()); !errors.Is(err, corrupt) || !strings.Contains(out.String(), "2026.10.20.8") || !strings.Contains(out.String(), "2026.10.20.12") {
			t.Fatalf("%v: err=%v out=%q", args, err, out.String())
		}
	}
	adminDo = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		return adminapi.Response{}, corrupt
	}
	command := updateCommand()
	command.SetArgs([]string{"status"})
	if err := command.ExecuteContext(t.Context()); !errors.Is(err, corrupt) {
		t.Fatalf("no state: %v", err)
	}
}
