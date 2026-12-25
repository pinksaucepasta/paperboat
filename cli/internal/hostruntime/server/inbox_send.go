package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"path/filepath"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	// maxInboxSends bounds the remembered sends (a page that asks late learns how one ended); maxRunningInboxSends those that run at once (the others wait).
	maxInboxSends        = 256
	maxRunningInboxSends = 4
)

// InboxSendFailed is a send that did not arrive, with pb send's own error code.
type InboxSendFailed struct{ Code string }

func (e InboxSendFailed) Error() string { return "inbox send failed: " + e.Code }

// ErrInboxSendNotSignedIn means that the machine is not signed in as the asker, and nothing was sent.
var ErrInboxSendNotSignedIn = errors.New("this machine is not signed in as the asker")

// inboxSends are the Inbox files this machine sends on to other machines because a browser or the app asked it to. They
// belong to the machine, not to the asker's connection, so they go on when the page or the app closes.
type inboxSends struct {
	mu      sync.Mutex
	sends   map[string]*inboxSend
	running chan struct{}
}

type inboxSend struct {
	user, file, machine, holder string
	ended                       time.Time
	state                       machinechannel.InboxSend
}

// sendInboxFile is SendInboxFile for the console's machine channel.
func (d *Dispatcher) sendInboxFile(authorization Authorization, root string, request machinechannel.Request) operation.Outcome {
	state, code := d.SendInboxFile(authorization.UserID, root, request)
	if code != "" {
		return failure(code)
	}
	return result(state)
}

// SendInboxFile starts the send request.SendID names for user, or says how far it is when it was started before: a
// client asks with the same request and Poll until it ends. One send belongs to one person, file and destination.
func (d *Dispatcher) SendInboxFile(user, root string, request machinechannel.Request) (machinechannel.InboxSend, string) {
	refused := func(code string) (machinechannel.InboxSend, string) { return machinechannel.InboxSend{}, code }
	if d.config.SendInboxFile == nil || user == "" {
		return refused("capability_disabled")
	}
	if len(request.SendID) < 16 || len(request.SendID) > 64 || request.MachineID == "" || len(request.MachineID) > 128 || len(request.HolderID) > 128 {
		return refused("invalid_request")
	}
	s := &d.inboxSends
	s.mu.Lock()
	defer s.mu.Unlock()
	if known := s.sends[request.SendID]; known != nil {
		if known.user != user || known.file != request.FileID || known.machine != request.MachineID || known.holder != request.HolderID {
			return refused("not_found_or_forbidden")
		}
		return known.state, ""
	}
	if request.Poll {
		return refused("not_found_or_forbidden") // forgotten by a restart: starting it again could send it twice
	}
	file, err := inbox.Find(root, request.FileID)
	if err == nil && file.Folder {
		file.Size, err = inbox.Size(root, request.FileID)
	}
	if err != nil {
		return refused(inboxFailure("send", err).ErrorCode)
	}
	if len(s.sends) >= maxInboxSends {
		oldest := ""
		for id, send := range s.sends {
			if !send.ended.IsZero() && (oldest == "" || send.ended.Before(s.sends[oldest].ended)) {
				oldest = id
			}
		}
		if oldest == "" {
			return refused("resource_limit")
		}
		delete(s.sends, oldest)
	}
	if s.sends == nil {
		s.sends, s.running = map[string]*inboxSend{}, make(chan struct{}, maxRunningInboxSends)
	}
	send := &inboxSend{user: user, file: request.FileID, machine: request.MachineID, holder: request.HolderID, state: machinechannel.InboxSend{State: machinechannel.InboxSendStarting, Size: file.Size}}
	s.sends[request.SendID] = send
	go func() {
		defer safego.Report()
		s.running <- struct{}{}
		defer func() { <-s.running }()
		// Looked at again now that it is this send's turn: a link put in its place meanwhile is not sent.
		if _, err := inbox.Find(root, send.file); err != nil {
			s.mu.Lock()
			defer s.mu.Unlock()
			send.ended, send.state.State, send.state.Error = time.Now(), machinechannel.InboxSendFailed, "operation_failed"
			return
		}
		err := d.config.SendInboxFile(context.Background(), send.user, send.machine, send.holder, filepath.Join(root, file.Name), func(sent int64) {
			s.mu.Lock()
			send.state.State, send.state.Sent = machinechannel.InboxSendSending, min(max(send.state.Sent, sent), send.state.Size)
			s.mu.Unlock()
		})
		var content machinechannel.InboxSend
		if errors.Is(err, ErrInboxSendNotSignedIn) && file.Folder {
			// A browser carries one file; a folder needs the machine's own pb send.
			content, err = machinechannel.InboxSend{State: machinechannel.InboxSendNotSignedIn, Size: file.Size}, nil
		} else if errors.Is(err, ErrInboxSendNotSignedIn) {
			content, err = inboxFileContent(root, send.file)
		}
		if err == nil && content.State == "" && request.Remove {
			// The page put the file here only to be sent on; one that stays is an extra file in the Inbox, not a failure.
			_ = inbox.Remove(root, send.file)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		send.ended = time.Now()
		if content.State != "" {
			send.state = content
			return
		}
		if err == nil {
			send.state.State, send.state.Sent = machinechannel.InboxSendSent, send.state.Size
			return
		}
		send.state.State, send.state.Error = machinechannel.InboxSendFailed, "operation_failed"
		if failed, ok := err.(InboxSendFailed); ok && failed.Code != "" {
			send.state.Error = failed.Code
		}
	}()
	return send.state, ""
}

// inboxFileContent names the file's content for a browser that carries it instead.
func inboxFileContent(root, id string) (machinechannel.InboxSend, error) {
	handle, file, err := inbox.Open(root, id)
	if err != nil {
		return machinechannel.InboxSend{}, err
	}
	defer handle.Close()
	digest := sha256.New()
	if n, err := io.Copy(digest, handle); err != nil || n != file.Size {
		return machinechannel.InboxSend{}, errors.Join(errInboxFileChanged, err)
	}
	return machinechannel.InboxSend{State: machinechannel.InboxSendNotSignedIn, Size: file.Size, Etag: inboxEtag(file), SHA256: hex.EncodeToString(digest.Sum(nil))}, nil
}
