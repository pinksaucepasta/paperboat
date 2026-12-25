package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

// machineChannel answers the console's end-to-end encrypted channel to this machine (shared/machinechannel): its Inbox
// is listed, read in ranges, deleted and sent on from here, and its terminals say what they show, so no name and no byte passes the server or an edge in the clear.
func (d *Dispatcher) machineChannel(ctx context.Context, authorization Authorization, payload json.RawMessage) operation.Outcome {
	var request machinechannel.Request
	if !authorization.BrowserMachine {
		return failure("not_found_or_forbidden")
	}
	if decodeStrict(payload, &request) != nil {
		return failure("invalid_request")
	}
	if request.Action == terminaldetails.Action {
		return d.grantedTerminalDetails(ctx, authorization, request)
	}
	capability, ok := map[string]string{
		machinechannel.ActionInboxList:   inboxListCapability,
		machinechannel.ActionInboxRead:   inboxReadCapability,
		machinechannel.ActionInboxDelete: inboxDeleteCapability,
		machinechannel.ActionInboxSend:   inboxReadCapability,
	}[request.Action]
	if !ok || request.Action != machinechannel.ActionInboxList && !inbox.ValidFileID(request.FileID) {
		return failure("invalid_request")
	}
	if !authorization.BrowserInbox {
		return failure("not_found_or_forbidden")
	}
	if d.config.InboxPath == nil || !d.capabilityEnabled(capability) {
		return failure("capability_disabled")
	}
	root, err := d.config.InboxPath()
	if err != nil || root == "" {
		return failure(machinechannel.ErrorInboxUnavailable)
	}
	switch request.Action {
	case machinechannel.ActionInboxList:
		listing, err := listInbox(root)
		if err != nil {
			return inboxFailure("list", err)
		}
		return result(listing)
	case machinechannel.ActionInboxDelete:
		if err := inbox.Remove(root, request.FileID); err != nil {
			return inboxFailure("delete", err)
		}
		return result(struct{}{})
	case machinechannel.ActionInboxSend:
		if request.Remove && !d.capabilityEnabled(inboxDeleteCapability) {
			return failure("capability_disabled")
		}
		return d.sendInboxFile(authorization, root, request)
	}
	handle, declared, err := openInboxRange(root, request)
	if err != nil {
		return inboxFailure("read", err)
	}
	_ = handle.Close()
	return result(declared)
}

var (
	errInboxFileChanged = errors.New("inbox file changed")
	errInboxRange       = errors.New("inbox range is invalid")
)

func inboxFailure(stage string, err error) operation.Outcome {
	switch {
	case errors.Is(err, inbox.ErrFileNotFound):
		return failure(machinechannel.ErrorInboxFileNotFound)
	case errors.Is(err, errInboxFileChanged):
		return failure(machinechannel.ErrorInboxFileChanged)
	case errors.Is(err, errInboxRange):
		return failure("invalid_request")
	}
	log.Printf("inbox %s failed: %v", stage, err)
	return failure(machinechannel.ErrorInboxUnavailable)
}

// openInboxRange opens the requested file and says which of its bytes the range holds. A range past the file's end is
// shorter (or empty), never padded.
func openInboxRange(root string, request machinechannel.Request) (*os.File, machinechannel.InboxRange, error) {
	if request.Offset < 0 || request.Length < 1 || request.Length > machinechannel.MaxInboxRange {
		return nil, machinechannel.InboxRange{}, errInboxRange
	}
	handle, file, err := inbox.Open(root, request.FileID)
	if err != nil {
		return nil, machinechannel.InboxRange{}, err
	}
	declared := machinechannel.InboxRange{Name: transfername.Portable(file.Name), Size: file.Size, Etag: inboxEtag(file), Offset: request.Offset}
	if request.Etag != "" && request.Etag != declared.Etag {
		err = errInboxFileChanged
	} else if request.Offset > file.Size {
		err = errInboxRange
	}
	if err != nil {
		return nil, machinechannel.InboxRange{}, errors.Join(err, handle.Close())
	}
	declared.Length = min(request.Length, file.Size-request.Offset)
	return handle, declared, nil
}

// openMachineStream streams the bytes an Inbox read declared. The other requests have no stream.
func (d *Dispatcher) openMachineStream(authorization Authorization, payload json.RawMessage, outcome operation.Outcome) (OutputStream, bool, error) {
	var request machinechannel.Request
	var declared machinechannel.InboxRange
	if decodeStrict(payload, &request) != nil || request.Action != machinechannel.ActionInboxRead {
		return nil, false, nil
	}
	if json.Unmarshal(outcome.Result, &declared) != nil || !authorization.BrowserInbox || d.config.InboxPath == nil {
		return nil, false, ErrCredentialPolicy
	}
	root, err := d.config.InboxPath()
	if err != nil {
		return nil, false, err
	}
	request.Etag, request.Length = declared.Etag, max(declared.Length, 1)
	handle, _, err := openInboxRange(root, request)
	if err != nil {
		return nil, false, err
	}
	return &inboxRangeStream{authorization: authorization, handle: handle, offset: declared.Offset, end: declared.Offset + declared.Length}, true, nil
}

// inboxRangeStream sends one declared range in 64 KiB frames whose StartSequence is the byte offset in the file.
type inboxRangeStream struct {
	authorization Authorization
	handle        *os.File
	offset, end   int64
}

func (s *inboxRangeStream) Next(ctx context.Context) (protocol.BinaryFrame, error) {
	if err := ctx.Err(); err != nil {
		return protocol.BinaryFrame{}, err
	}
	if s.authorization.Revoked != nil && s.authorization.Revoked.Load() {
		return protocol.BinaryFrame{}, &StreamError{Code: "credential_revoked"}
	}
	if s.offset == s.end {
		payload, _ := json.Marshal(map[string]string{"event": machinechannel.EventInboxRangeEnd})
		return protocol.BinaryFrame{}, &StreamEnd{Payload: payload}
	}
	data := make([]byte, min(s.end-s.offset, 64<<10))
	if _, err := s.handle.ReadAt(data, s.offset); err != nil {
		if errors.Is(err, io.EOF) { // cut short since the range was declared
			return protocol.BinaryFrame{}, &StreamError{Code: machinechannel.ErrorInboxFileChanged}
		}
		return protocol.BinaryFrame{}, &StreamError{Code: machinechannel.ErrorInboxUnavailable, Cause: err}
	}
	frame := protocol.BinaryFrame{Channel: protocol.Stdout, StartSequence: uint64(s.offset), Data: data}
	s.offset += int64(len(data))
	return frame, nil
}

func (s *inboxRangeStream) Close() error { return s.handle.Close() }
