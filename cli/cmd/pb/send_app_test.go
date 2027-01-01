package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
)

// A phone is named like any machine, by name or id, in every workspace. A computer of the same name goes first, two phones
// of one name ask for the id, and a command that needs a computer says what the phone is instead of "not found".
func TestAPhoneIsFoundByNameAndRefusedInPlainWords(t *testing.T) {
	phone := func(id, name string) map[string]any {
		return map[string]any{"id": id, "alias": name, "platform": "android", "app": map[string]any{}}
	}
	server := workspaceMachinesServer(t, map[string][]map[string]any{"personal": {
		{"id": "machine_nas", "alias": "nas"}, phone("machine_1", "My Pixel"), phone("machine_2", "Work phone"), phone("machine_3", "work phone"), phone("machine_4", "NAS"),
	}})
	for _, workspace := range []string{"personal", "test-f13-team"} {
		client := api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
		if err := client.SetWorkspace(workspace); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"my pixel", "machine_1"} {
			if found, err := resolveMachineOrPhone(t.Context(), client, name); err != nil || found.ID != "machine_1" || found.Phone == nil {
				t.Fatalf("%s in %s = %+v, %v", name, workspace, found, err)
			}
			_, err := resolveUserMachine(t.Context(), client, name)
			message := commandFailureMessage(err, classifyCommandFailure(err))
			if !api.IsPhoneRefusal(err) || !strings.Contains(message, "My Pixel runs the Paperboat app and has no terminal, commands or ports.") || !strings.Contains(safeExecError(err), "My Pixel runs the Paperboat app") {
				t.Fatalf("a computer named %s = %v, message %q", name, err, message)
			}
		}
		_, err := resolveMachineOrPhone(t.Context(), client, "Work Phone")
		if message := commandFailureMessage(err, classifyCommandFailure(err)); err == nil || !strings.Contains(message, "machine_2, machine_3") {
			t.Fatalf("two phones of one name must ask for an id, got %v, message %q", err, message)
		}
		if _, err := resolveMachineOrPhone(t.Context(), client, "homelab"); !errors.Is(err, resolver.ErrMachineNotFound) {
			t.Fatalf("unknown name = %v", err)
		}
	}
	client := api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
	if found, err := resolveMachineOrPhone(t.Context(), client, "nas"); err != nil || found.ID != "machine_nas" {
		t.Fatalf("a computer and a phone of one name = %+v, %v; want the computer", found, err)
	}
	if computers, err := client.ListUserMachines(t.Context()); err != nil || len(computers) != 1 {
		t.Fatalf("computers = %+v, %v; want no phone among them", computers, err)
	}
}

type fakeReceipts struct {
	delivered map[string]bool
	canceled  []string
}

func (f *fakeReceipts) WaitReceipt(ctx context.Context, id string) (filetransfer.Manifest, error) {
	if f.delivered[id] {
		return filetransfer.Manifest{TransferID: id, State: "delivered"}, nil
	}
	<-ctx.Done()
	return filetransfer.Manifest{}, ctx.Err()
}

func (f *fakeReceipts) Cancel(_ context.Context, id string) error {
	f.canceled = append(f.canceled, id)
	return nil
}

func TestAwaitAppReceiptsLeavesUncollectedFilesHeld(t *testing.T) {
	const wait = 20 * time.Millisecond
	files := func() []filetransfer.Manifest { return []filetransfer.Manifest{{TransferID: "a"}, {TransferID: "b"}} }

	closed := &fakeReceipts{delivered: map[string]bool{"a": true}}
	if held, err := awaitAppReceipts(t.Context(), closed, wait, files()); err != nil || !held || len(closed.canceled) != 0 {
		t.Fatalf("an app closed midway: held=%v err=%v canceled=%v", held, err, closed.canceled)
	}
	all := &fakeReceipts{delivered: map[string]bool{"a": true, "b": true}}
	transfers := files()
	if held, err := awaitAppReceipts(t.Context(), all, wait, transfers); err != nil || held || transfers[1].State != "delivered" {
		t.Fatalf("a full collection: held=%v err=%v %+v", held, err, transfers)
	}
	interrupted, stop := context.WithCancel(t.Context())
	stop()
	user := &fakeReceipts{delivered: map[string]bool{"a": true}}
	if held, err := awaitAppReceipts(interrupted, user, wait, files()); err == nil || held || len(user.canceled) != 1 || user.canceled[0] != "b" {
		t.Fatalf("an interrupted send: held=%v err=%v canceled=%v", held, err, user.canceled)
	}
}
