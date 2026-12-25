package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/sharedfolder"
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
	listsInbox := request.Action == machinechannel.ActionInboxList && request.FileID == ""
	takesPath := request.FileID != "" && (request.Action == machinechannel.ActionInboxList || request.Action == machinechannel.ActionInboxRead)
	if !ok || !listsInbox && !inbox.ValidFileID(request.FileID) || request.Path != "" && !takesPath {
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
		if !listsInbox {
			listing, err = listInboxFolder(root, request.FileID, request.Path)
		}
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
	handle, declared, err := d.openInboxRange(root, request)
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
	case errors.Is(err, errInboxFileChanged), errors.Is(err, sharedfolder.ErrChanged):
		return failure(machinechannel.ErrorInboxFileChanged)
	case errors.Is(err, errInboxRange):
		return failure("invalid_request")
	}
	log.Printf("inbox %s failed: %v", stage, err)
	return failure(machinechannel.ErrorInboxUnavailable)
}

// inboxContent is what a read reads: a file, or a folder's tar.
type inboxContent interface {
	io.ReaderAt
	io.Closer
}

// maxInboxArchives bounds the remembered folder layouts; inboxArchiveLife is how long one is remembered. A forgotten one is
// made again and is the same one while the folder is unchanged.
const (
	maxInboxArchives = 4
	inboxArchiveLife = 10 * time.Minute
)

// inboxArchives are the layouts of the folders being downloaded, by Etag, so each range of one does not read the whole
// folder's list of files again.
type inboxArchives struct {
	mu       sync.Mutex
	archives map[string]inboxArchive
}

type inboxArchive struct {
	id, root string
	made     time.Time
	*sharedfolder.Archive
}

// archive is the layout etag names of the folder id, or the folder's present one.
func (a *inboxArchives) archive(folder *os.Root, root, id, etag string) (*sharedfolder.Archive, error) {
	a.mu.Lock()
	known := a.archives[etag]
	a.mu.Unlock()
	if known.Archive != nil && known.id == id && known.root == root {
		return known.Archive, nil
	}
	archive, err := sharedfolder.ScanArchive(folder)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.archives == nil {
		a.archives = map[string]inboxArchive{}
	}
	key, made := inboxArchiveEtag(archive), time.Now()
	a.archives[key] = inboxArchive{id: id, root: root, made: made, Archive: archive}
	if len(a.archives) > maxInboxArchives {
		oldest := key
		for other, entry := range a.archives {
			if entry.made.Before(a.archives[oldest].made) {
				oldest = other
			}
		}
		delete(a.archives, oldest)
	}
	time.AfterFunc(inboxArchiveLife, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.archives[key].made.Equal(made) {
			delete(a.archives, key)
		}
	})
	return archive, nil
}

func inboxArchiveEtag(archive *sharedfolder.Archive) string { return `"` + archive.Tag + `"` }

// openInboxContent opens what request names, a file, a file inside a folder or a whole folder, and describes all of it.
func (d *Dispatcher) openInboxContent(root string, request machinechannel.Request) (inboxContent, machinechannel.InboxRange, error) {
	describe := func(handle *os.File, file inbox.File, err error) (inboxContent, machinechannel.InboxRange, error) {
		if err != nil {
			return nil, machinechannel.InboxRange{}, err
		}
		return handle, machinechannel.InboxRange{Name: transfername.Portable(file.Name), Size: file.Size, Etag: inboxEtag(file)}, nil
	}
	folder, entry, err := inbox.OpenFolder(root, request.FileID)
	if errors.Is(err, inbox.ErrFileNotFound) && request.Path == "" {
		return describe(inbox.Open(root, request.FileID))
	}
	if err != nil {
		return nil, machinechannel.InboxRange{}, err
	}
	if request.Path != "" {
		defer folder.Close()
		return describe(inbox.OpenInFolder(folder, request.Path))
	}
	archive, err := d.inboxArchives.archive(folder, root, request.FileID, request.Etag)
	if err != nil {
		return nil, machinechannel.InboxRange{}, errors.Join(err, folder.Close())
	}
	return archive.Reader(folder), machinechannel.InboxRange{Name: transfername.Portable(entry.Name + ".tar"), Size: archive.Size, Etag: inboxArchiveEtag(archive)}, nil
}

// openInboxRange opens the requested content and says which of its bytes the range holds. A range past the file's end is
// shorter (or empty), never padded.
func (d *Dispatcher) openInboxRange(root string, request machinechannel.Request) (inboxContent, machinechannel.InboxRange, error) {
	if request.Offset < 0 || request.Length < 1 || request.Length > machinechannel.MaxInboxRange {
		return nil, machinechannel.InboxRange{}, errInboxRange
	}
	handle, declared, err := d.openInboxContent(root, request)
	if err != nil {
		return nil, machinechannel.InboxRange{}, err
	}
	declared.Offset = request.Offset
	if request.Etag != "" && request.Etag != declared.Etag {
		err = errInboxFileChanged
	} else if request.Offset > declared.Size {
		err = errInboxRange
	}
	if err != nil {
		return nil, machinechannel.InboxRange{}, errors.Join(err, handle.Close())
	}
	declared.Length = min(request.Length, declared.Size-request.Offset)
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
	handle, _, err := d.openInboxRange(root, request)
	if err != nil {
		return nil, false, err
	}
	return &inboxRangeStream{authorization: authorization, handle: handle, offset: declared.Offset, end: declared.Offset + declared.Length}, true, nil
}

// inboxRangeStream sends one declared range in 64 KiB frames whose StartSequence is the byte offset in the file.
type inboxRangeStream struct {
	authorization Authorization
	handle        inboxContent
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
		if errors.Is(err, io.EOF) || errors.Is(err, sharedfolder.ErrChanged) { // cut short since the range was declared
			return protocol.BinaryFrame{}, &StreamError{Code: machinechannel.ErrorInboxFileChanged}
		}
		return protocol.BinaryFrame{}, &StreamError{Code: machinechannel.ErrorInboxUnavailable, Cause: err}
	}
	frame := protocol.BinaryFrame{Channel: protocol.Stdout, StartSequence: uint64(s.offset), Data: data}
	s.offset += int64(len(data))
	return frame, nil
}

func (s *inboxRangeStream) Close() error { return s.handle.Close() }
