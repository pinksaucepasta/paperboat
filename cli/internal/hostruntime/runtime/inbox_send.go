//go:build darwin || linux || windows

package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/processlaunch"
)

// sendInboxFile runs pb send on this machine, as its owner would in a terminal: the same sign-in, access checks, audit,
// limits, resume and end-to-end path. pb send refuses when this machine is signed in as another account than user's.
// The item is at path inside the Inbox at root; --inside keeps a link put on its way after it was checked from sending a
// file outside the Inbox.
func sendInboxFile(ctx context.Context, user, machine, holder, root, path string, sent func(int64)) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	self = strings.TrimSuffix(self, " (deleted)") // Linux names it so once an update replaced it
	command := exec.CommandContext(ctx, self, "send", "--json", "--as-account", user, "--to", machine, "--hold-on", holder, "--inside", root, "--", path)
	processlaunch.ConfigureBackground(command)
	return runInboxSend(command, sent)
}

// pushHeldFiles hands the sealed file at path, which this machine keeps for request, to the computer it is for, with
// this machine's sign-in: the one place that opens that connection.
func pushHeldFiles(ctx context.Context, request, path string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	command := exec.CommandContext(ctx, strings.TrimSuffix(self, " (deleted)"), "__push-held-files", "--json", request, path)
	processlaunch.ConfigureBackground(command)
	return runInboxSend(command, func(int64) {})
}

// machineSignIn is the id of the pb sign-in on this machine, "" when nobody is signed in.
func machineSignIn() (string, error) {
	cfg, err := config.Load("")
	if err != nil || cfg.ServerURL == "" {
		return "", err
	}
	store, err := config.ProfileStoreFor(cfg)
	if err != nil {
		return "", err
	}
	profile, err := store.Load(cfg.ServerURL)
	if errors.Is(err, config.ErrNoCredentials) {
		return "", nil
	}
	return profile.CLIClientSessionID, err
}

func runInboxSend(command *exec.Cmd, sent func(int64)) error {
	var answer bytes.Buffer
	command.Stdout = &answer
	progress, err := command.StderrPipe()
	if err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		return err
	}
	started := false // pb send reports its first progress once the server accepted the send
	for lines := bufio.NewScanner(progress); lines.Scan(); {
		var event struct {
			Event string `json:"event"`
			Sent  int64  `json:"bytes_sent"`
		}
		if json.Unmarshal(lines.Bytes(), &event) == nil && event.Event == "transfer_progress" {
			started = true
			sent(event.Sent)
		}
	}
	_, _ = io.Copy(io.Discard, progress) // after a line too long to read, so pb is never held up
	err = command.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return err
	}
	var refused struct {
		Error struct {
			Code     string `json:"code"`
			Category string `json:"category"`
		} `json:"error"`
	}
	_ = json.Unmarshal(answer.Bytes(), &refused)
	if !started && refused.Error.Category == "authentication" {
		return server.ErrInboxSendNotSignedIn
	}
	log.Printf("a send by this machine failed: %v code=%q", exit, refused.Error.Code)
	return server.InboxSendFailed{Code: refused.Error.Code}
}
