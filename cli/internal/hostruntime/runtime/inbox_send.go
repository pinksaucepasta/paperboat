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

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/processlaunch"
)

// sendInboxFile runs pb send on this machine, as its owner would in a terminal: the same sign-in, access checks, audit,
// limits, resume and end-to-end path. pb send refuses when this machine is signed in as another account than user's.
func sendInboxFile(ctx context.Context, user, machine, path string, sent func(int64)) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	self = strings.TrimSuffix(self, " (deleted)") // Linux names it so once an update replaced it
	command := exec.CommandContext(ctx, self, "send", "--json", "--as-account", user, "--to", machine, "--", path)
	processlaunch.ConfigureBackground(command)
	return runInboxSend(command, sent)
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
	log.Printf("sending an Inbox file for the console failed: %v code=%q", exit, refused.Error.Code)
	return server.InboxSendFailed{Code: refused.Error.Code}
}
