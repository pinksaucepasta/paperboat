package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/sharedfolder"
	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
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
	if !ok || !listsInbox && !inbox.ValidFileID(request.FileID) || request.Offset < 0 || listsInbox && request.Offset > inbox.ScanLimit {
		return failure("invalid_request")
	}
	if !authorization.BrowserInbox {
		return failure("not_found_or_forbidden")
	}
	if authorization.ChannelUsed != nil {
		authorization.ChannelUsed()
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
		listing, err := listInbox(root, int(request.Offset))
		if !listsInbox {
			listing, err = listInboxFolder(root, request.FileID)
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
	handle, declared, err := d.openInboxRange(ctx, root, request)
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
	observeInbox("inbox_"+stage, err)
	return failure(machinechannel.ErrorInboxUnavailable)
}

// inboxContent is what a read reads: a file, or a folder's zip.
type inboxContent interface {
	io.ReaderAt
	io.Closer
}

// maxInboxArchives bounds the remembered folder layouts, the least recently used going first; one unused for
// inboxArchiveLife is forgotten too. A forgotten one is made again and is the same one while the folder is unchanged,
// with the crcs of the files it has read from disk (keepSums), so a download that goes on after a restart does not read a
// huge folder again.
const (
	maxInboxArchives = 4
	inboxArchiveLife = 10 * time.Minute
	maxInboxSums     = 16
	inboxSumsLife    = 7 * 24 * time.Hour
)

// inboxArchives are the layouts of the folders being downloaded, by Etag, so each range of one does not read the whole
// folder's list of files again, nor the files already read.
type inboxArchives struct {
	sums     string     // the folder of the crc files, one named by each layout's tag; empty: none are kept
	scan     sync.Mutex // one folder is read at a time: a big one costs the disk and memory
	mu       sync.Mutex
	archives map[string]*inboxArchive
}

type inboxArchive struct {
	id, root string
	used     time.Time
	forget   *time.Timer
	*sharedfolder.Archive
}

// archive is the layout etag names of the folder id, or the folder's present one, packed under name.
func (a *inboxArchives) archive(root, id, name, etag string) (*sharedfolder.Archive, error) {
	if known := a.use(etag, root, id); known != nil {
		return known, nil
	}
	a.scan.Lock()
	defer a.scan.Unlock()
	if known := a.use(etag, root, id); known != nil {
		return known, nil // another range of the same download read it meanwhile
	}
	archive, err := sharedfolder.ScanArchive(sharedfolder.Source{Name: name, Folder: func() (*os.Root, error) {
		folder, _, err := inbox.OpenFolder(root, id)
		return folder, err
	}})
	if err != nil {
		return nil, err
	}
	key := inboxArchiveEtag(archive)
	// The same layout again: the remembered one has read the files already.
	if known := a.use(key, root, id); known != nil {
		return known, nil
	}
	if a.sums != "" {
		if err := a.keepSums(archive); err != nil {
			diagnosticlog.TryWarn("crcs of an inbox folder are not kept", "error", err)
		}
	}
	a.keep(key, &inboxArchive{id: id, root: root, Archive: archive})
	return archive, nil
}

// keepSums gives archive the crcs on disk and removes the crc files of downloads long over.
func (a *inboxArchives) keepSums(archive *sharedfolder.Archive) error {
	if err := os.MkdirAll(a.sums, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(a.sums)
	if err != nil {
		return err
	}
	written := map[string]time.Time{}
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && entry.Name() != archive.Tag {
			written[entry.Name()] = info.ModTime()
		}
	}
	names := slices.SortedFunc(maps.Keys(written), func(x, y string) int { return written[y].Compare(written[x]) })
	for i, name := range names {
		if i >= maxInboxSums-1 || time.Since(written[name]) > inboxSumsLife {
			_ = os.Remove(filepath.Join(a.sums, name))
		}
	}
	return archive.KeepSums(filepath.Join(a.sums, archive.Tag))
}

// use is the remembered layout key names of that folder, nil without one.
func (a *inboxArchives) use(key, root, id string) *sharedfolder.Archive {
	a.mu.Lock()
	defer a.mu.Unlock()
	known := a.archives[key]
	if known == nil || known.id != id || known.root != root {
		return nil
	}
	known.used = time.Now()
	known.forget.Reset(inboxArchiveLife)
	return known.Archive
}

func (a *inboxArchives) keep(key string, entry *inboxArchive) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.archives == nil {
		a.archives = map[string]*inboxArchive{}
	}
	if old := a.archives[key]; old != nil {
		old.forget.Stop()
	}
	entry.used = time.Now()
	entry.forget = time.AfterFunc(inboxArchiveLife, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.archives[key] == entry && time.Since(entry.used) >= inboxArchiveLife {
			delete(a.archives, key)
		}
	})
	a.archives[key] = entry
	if len(a.archives) <= maxInboxArchives {
		return
	}
	oldest := ""
	for other, known := range a.archives {
		if other != key && (oldest == "" || known.used.Before(a.archives[oldest].used)) {
			oldest = other
		}
	}
	a.archives[oldest].forget.Stop()
	delete(a.archives, oldest)
}

func inboxArchiveEtag(archive *sharedfolder.Archive) string { return `"` + archive.Tag + `"` }

// InboxArchive is the zip of the folder id names: the layout etag names, or the folder's present one, and the name to
// save it as. inbox.ErrFileNotFound: id names no folder.
func (d *Dispatcher) InboxArchive(root, id, etag string) (*sharedfolder.Archive, string, error) {
	folder, entry, err := inbox.OpenFolder(root, id)
	if err != nil {
		return nil, "", err
	}
	if err := folder.Close(); err != nil {
		return nil, "", err
	}
	archive, err := d.inboxArchives.archive(root, id, entry.Name, etag)
	if err != nil {
		return nil, "", err
	}
	return archive, transfername.Portable(entry.Name + ".zip"), nil
}

// openInboxContent opens what request names, a file or a whole folder as a zip, and describes all of it. A zip is read
// until ctx ends.
func (d *Dispatcher) openInboxContent(ctx context.Context, root string, request machinechannel.Request) (inboxContent, machinechannel.InboxRange, error) {
	archive, name, err := d.InboxArchive(root, request.FileID, request.Etag)
	if err == nil {
		return archive.Reader(ctx), machinechannel.InboxRange{Name: name, Size: archive.Size, Etag: inboxArchiveEtag(archive)}, nil
	}
	if !errors.Is(err, inbox.ErrFileNotFound) {
		return nil, machinechannel.InboxRange{}, err
	}
	handle, file, err := inbox.Open(root, request.FileID)
	if err != nil {
		return nil, machinechannel.InboxRange{}, err
	}
	return handle, machinechannel.InboxRange{Name: transfername.Portable(file.Name), Size: file.Size, Etag: inboxEtag(file)}, nil
}

// openInboxRange opens the requested content and says which of its bytes the range holds. A range past the file's end is
// shorter (or empty), never padded.
func (d *Dispatcher) openInboxRange(ctx context.Context, root string, request machinechannel.Request) (inboxContent, machinechannel.InboxRange, error) {
	if request.Offset < 0 || request.Length < 1 || request.Length > machinechannel.MaxInboxRange {
		return nil, machinechannel.InboxRange{}, errInboxRange
	}
	handle, declared, err := d.openInboxContent(ctx, root, request)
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

// openMachineStream streams the bytes an Inbox read declared, until ctx, the stream's, ends. The other requests have no
// stream.
func (d *Dispatcher) openMachineStream(ctx context.Context, authorization Authorization, payload json.RawMessage, outcome operation.Outcome) (OutputStream, bool, error) {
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
	handle, _, err := d.openInboxRange(ctx, root, request)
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
