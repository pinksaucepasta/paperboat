package server

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	clienttransfer "github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/sharedfolder"
	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	inboxFilesPath        = "/v1/inbox-files/"
	inboxListPath         = "/v1/inbox-files"
	inboxListLimit        = 200
	inboxFolderLimit      = 1000
	inboxOperationHeader  = "X-Paperboat-Operation-Id"
	inboxReadCapability   = "inbox.read.v1"
	inboxDeleteCapability = "inbox.delete.v1"
	inboxSendCapability   = "inbox.send.v1"
	inboxListCapability   = "inbox.list.v1"
	inboxHoldCapability   = "inbox.hold.v1"
	inboxSizeCapability   = "inbox.size.v1"
)

type InboxHandlerConfig struct {
	Authorizer AuthorizerFactory
	MachineID  string
	InboxPath  func() (string, error)
	// Native serves a client's own end-to-end encrypted stream: list, read, delete. Without it the handler serves the
	// control plane's route through an edge, which may learn one file's size and have a file held, never a name or a byte.
	Native bool
	// Send has the machine send a file or folder on to another machine for a person (Dispatcher.SendInboxFile), Native only.
	Send func(user, root string, request machinechannel.Request) (machinechannel.InboxSend, string)
	// Archive is the zip of a folder a native read asks for (Dispatcher.InboxArchive); without it a folder is not read.
	Archive func(root, id, etag string) (*sharedfolder.Archive, string, error)
	// Transfers is the spool a file is held in for an app; without it the machine holds none.
	Transfers    *filetransfer.Service
	Capabilities CapabilityGate
}

// NewInboxHandler serves the Paperboat Inbox. On a native stream GET /v1/inbox-files lists it,
// GET /v1/inbox-files/{id} streams one file, or the zip of a folder, DELETE removes it and POST has this machine send it on
// to another. An id names an item at any depth; of a folder, GET ?folder lists its level. For the control plane HEAD answers a file's size
// and POST holds a copy in the file-transfer spool for the app the credential names. Each call carries a
// single-use credential bound to this machine and one operation (and one file); the file is found
// by its id in the Inbox folder, never by a path the caller supplies. Nothing is kept anywhere else.
func NewInboxHandler(config InboxHandlerConfig) (http.Handler, error) {
	config.MachineID = strings.TrimSpace(config.MachineID)
	if config.Authorizer == nil || config.MachineID == "" || config.InboxPath == nil {
		return nil, errors.New("invalid inbox handler configuration")
	}
	holds := &inboxHolds{running: map[string]*inboxHold{}}
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		listing := request.URL.Path == inboxListPath
		id, ok := strings.CutPrefix(request.URL.Path, inboxFilesPath)
		if !listing && (!ok || !inbox.ValidFileID(id)) {
			rejectInbox(writer, http.StatusNotFound, "inbox_file_not_found", "path")
			return
		}
		var capability, class string
		switch {
		case config.Native && request.Method == http.MethodGet && listing:
			capability, class = inboxListCapability, "inbox_list"
		case config.Native && request.Method == http.MethodGet:
			capability, class = inboxReadCapability, "inbox_read"
		case config.Native && request.Method == http.MethodDelete && !listing:
			capability, class = inboxDeleteCapability, "inbox_delete"
		case config.Native && request.Method == http.MethodPost && !listing && config.Send != nil:
			capability, class = inboxSendCapability, "inbox_send"
		case !config.Native && request.Method == http.MethodHead && !listing:
			capability, class = inboxSizeCapability, "inbox_size"
		case !config.Native && request.Method == http.MethodPost && !listing && config.Transfers != nil:
			capability, class = inboxHoldCapability, "inbox_hold"
		default:
			rejectInbox(writer, http.StatusMethodNotAllowed, "method_not_allowed", "method")
			return
		}
		operationID := request.Header.Get(inboxOperationHeader)
		if len(operationID) < 8 || len(operationID) > 128 || strings.Trim(operationID, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
			rejectInbox(writer, http.StatusBadRequest, "invalid_request", "operation")
			return
		}
		token, ok := bearerToken(request.Header.Values("Authorization"))
		if !ok {
			rejectInbox(writer, http.StatusUnauthorized, "unauthenticated", "bearer")
			return
		}
		authorizer, err := config.Authorizer(token)
		if err != nil {
			rejectInbox(writer, http.StatusUnauthorized, "unauthenticated", "authorizer")
			return
		}
		if closer, ok := authorizer.(interface{ CloseAuthorization() }); ok {
			defer closer.CloseAuthorization()
		}
		authorized, err := authorizer.Authorize(request.Context(), protocol.Frame{Type: "request", Version: protocol.ProtocolVersion, OperationID: operationID, Capability: capability})
		if err != nil || authorized.MachineID != config.MachineID {
			rejectInbox(writer, http.StatusForbidden, "forbidden", "authorization")
			return
		}
		claims, ok := authorized.Value.(auth.Claims)
		wantKind, wantResource := "inbox_file", id
		if listing {
			wantKind, wantResource = "inbox", config.MachineID
		}
		if !ok || claims.CredentialClass != class || claims.ResourceKind != wantKind || claims.ResourceID != wantResource || claims.OperationID != operationID ||
			class == "inbox_hold" && (claims.SessionID == "" || claims.DeliveryClientID == "" || claims.DeliveryClientID == config.MachineID || claims.MaxBytes < 1) ||
			claims.AccountID == "" || claims.ActorID == "" || claims.Subject != claims.ActorID || claims.MachineID != config.MachineID || claims.ExpiresAt <= 0 {
			rejectInbox(writer, http.StatusForbidden, "forbidden", "claims")
			return
		}
		if config.Capabilities != nil && !config.Capabilities.Enabled(capability) {
			rejectInbox(writer, http.StatusConflict, "capability_disabled", "capability")
			return
		}
		root, err := config.InboxPath()
		if err != nil || root == "" {
			rejectInbox(writer, http.StatusServiceUnavailable, "inbox_unavailable", "path")
			return
		}
		if listing {
			listing, err := listInbox(root, 0)
			serveInboxListing(writer, listing, err)
			return
		}
		if request.Method == http.MethodDelete {
			serveInboxDelete(writer, root, id)
			return
		}
		if class == "inbox_send" {
			serveInboxSend(writer, request, config, root, id, claims.ActorID)
			return
		}
		if request.Method == http.MethodPost {
			serveInboxHold(writer, request, holds, config, root, id, claims)
			return
		}
		if request.Method == http.MethodHead {
			serveInboxSize(writer, root, id)
			return
		}
		if request.URL.Query().Has("folder") {
			listing, err := listInboxFolder(root, id)
			serveInboxListing(writer, listing, err)
			return
		}
		serveInboxRead(writer, request, config, root, id)
	}), nil
}

// NativeFilesHandler serves the Inbox routes beside file transfers on a native file_transfer stream, so a client that
// reaches the machine itself (direct or relayed, never through an edge) lists, reads and deletes its Inbox. Each
// request carries the same single-use Inbox credential the control plane sends through the edge, checked by inbox; a
// file-transfer credential never passes it.
func NativeFilesHandler(transfers, inbox http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == inboxListPath || strings.HasPrefix(request.URL.Path, inboxFilesPath) {
			inbox.ServeHTTP(writer, request)
			return
		}
		transfers.ServeHTTP(writer, request)
	})
}

type inboxItem struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Size       int64     `json:"size"`
	ReceivedAt time.Time `json:"received_at"`
	Folder     bool      `json:"folder,omitempty"`
	Items      int       `json:"items,omitempty"` // what a delivered folder holds, at most inbox.CountLimit
	// Who sent a delivered item, when the machine knows. The server never gets a listing.
	SenderName    string `json:"sender_name,omitempty"`
	SenderMachine string `json:"sender_machine,omitempty"`
}

// inboxListing is the Inbox, newest first, or one level of a folder in it, folders first and then by name. Total counts
// every file and folder there, Items holds inboxListLimit of the Inbox (a browser asks on by offset), or the first
// inboxFolderLimit in a folder.
type inboxListing struct {
	Total int         `json:"total"`
	Items []inboxItem `json:"items"`
	// LeftOut: the folder also holds links, which are not listed.
	LeftOut bool `json:"left_out,omitempty"`
}

// listInbox is the Inbox from its offset-th newest file on, at most inboxListLimit.
func listInbox(root string, offset int) (inboxListing, error) {
	return listingOf(inbox.Entries(root, offset, inboxListLimit))
}

func listInboxFolder(root, id string) (inboxListing, error) {
	files, total, leftOut, err := inbox.ListFolder(root, id, inboxFolderLimit)
	answer, err := listingOf(files, total, err)
	answer.LeftOut = leftOut
	return answer, err
}

func listingOf(files []inbox.File, total int, err error) (inboxListing, error) {
	answer := inboxListing{Total: total, Items: make([]inboxItem, 0, len(files))}
	for _, file := range files {
		answer.Items = append(answer.Items, inboxItem{ID: file.ID, Name: file.Name, Size: file.Size, ReceivedAt: file.ReceivedAt, Folder: file.Folder, Items: file.Items, SenderName: file.Sender.Name, SenderMachine: file.Sender.Machine})
	}
	return answer, err
}

func serveInboxListing(writer http.ResponseWriter, answer inboxListing, err error) {
	if errors.Is(err, inbox.ErrFileNotFound) {
		rejectInbox(writer, http.StatusNotFound, "inbox_file_not_found", "list")
		return
	}
	if err != nil {
		observeInbox("inbox_list", err)
		rejectInbox(writer, http.StatusServiceUnavailable, "inbox_unavailable", "list")
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(writer).Encode(answer)
}

// serveInboxSize answers a file's size, or that of a folder's files together, and nothing else about it.
func serveInboxSize(writer http.ResponseWriter, root, id string) {
	size, err := inbox.Size(root, id)
	if err == nil {
		err = inbox.Pin(root, id) // a size is asked for a link, which has to open after a restart too
	}
	switch {
	case errors.Is(err, inbox.ErrFileNotFound):
		rejectInbox(writer, http.StatusNotFound, "inbox_file_not_found", "size")
		return
	case errors.Is(err, sharedfolder.ErrTooMany):
		rejectInbox(writer, http.StatusRequestEntityTooLarge, "file_too_large", "size")
		return
	case err != nil:
		observeInbox("inbox_size", err)
		rejectInbox(writer, http.StatusInternalServerError, "inbox_unavailable", "size")
		return
	}
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Content-Length", strconv.FormatInt(size, 10))
}

// inboxEtag names a file's content: a reader that continues a file names the size and time it began with.
func inboxEtag(file inbox.File) string {
	return fmt.Sprintf(`"%x-%x"`, file.Size, file.ReceivedAt.UnixNano())
}

func serveInboxDelete(writer http.ResponseWriter, root, id string) {
	switch err := inbox.Remove(root, id); {
	case err == nil:
		writer.Header().Set("Cache-Control", "no-store")
		writer.WriteHeader(http.StatusNoContent)
	case errors.Is(err, inbox.ErrFileNotFound):
		rejectInbox(writer, http.StatusNotFound, "inbox_file_not_found", "delete")
	default:
		observeInbox("inbox_delete", err)
		rejectInbox(writer, http.StatusInternalServerError, "inbox_unavailable", "delete")
	}
}

// serveInboxSend starts sending the file id names to the machine the body names, or says how far that send is.
func serveInboxSend(writer http.ResponseWriter, request *http.Request, config InboxHandlerConfig, root, id, user string) {
	var ask machinechannel.Request
	if err := json.NewDecoder(io.LimitReader(request.Body, 4<<10)).Decode(&ask); err != nil {
		rejectInbox(writer, http.StatusBadRequest, "invalid_request", "send")
		return
	}
	state, code := config.Send(user, root, machinechannel.Request{FileID: id, SendID: ask.SendID, MachineID: ask.MachineID, HolderID: ask.HolderID, Remove: ask.Remove, Poll: ask.Poll})
	if code != "" {
		status := http.StatusConflict
		switch code {
		case "invalid_request":
			status = http.StatusBadRequest
		case machinechannel.ErrorInboxFileNotFound, "not_found_or_forbidden":
			status = http.StatusNotFound
		}
		rejectInbox(writer, status, code, "send")
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(writer).Encode(state)
}

// inboxHoldAnswer is how long a hold waits for the copy before it says that it still runs, below the control plane's 20 s for an
// answer (inboxdispatch.DefaultHeaderTimeout). inboxHoldLimit bounds the copy, inboxHoldKept how long its end is remembered.
var inboxHoldAnswer = 15 * time.Second

const (
	inboxHoldLimit = 30 * time.Minute
	inboxHoldKept  = 5 * time.Minute
)

// inboxHolds are the copies made for apps, by delivery: a copy of a large file on a slow disk outlasts a request, so the
// control plane asks again under the same delivery and finds the copy that runs or has ended.
type inboxHolds struct {
	mu      sync.Mutex
	running map[string]*inboxHold
}

type inboxHold struct {
	done chan struct{}
	size int64
	err  error
}

func (h *inboxHolds) start(delivery string, hold func(context.Context) (int64, error)) *inboxHold {
	h.mu.Lock()
	defer h.mu.Unlock()
	if there := h.running[delivery]; there != nil {
		return there
	}
	started := &inboxHold{done: make(chan struct{}), err: errors.New("the copy broke off")}
	h.running[delivery] = started
	go func() {
		defer safego.Report()
		defer time.AfterFunc(inboxHoldKept, func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			delete(h.running, delivery)
		})
		defer close(started.done)
		ctx, cancel := context.WithTimeout(context.Background(), inboxHoldLimit)
		defer cancel()
		started.size, started.err = hold(ctx)
	}()
	return started
}

// serveInboxHold copies one Inbox file or folder into the file-transfer spool, held for one app, exactly as an upload for
// that app is (browser_file_transfer.go): the delivery is the batch's session and only the app may collect it. It answers
// the size held, which the control plane declares to the app, or 202 while the copy runs.
func serveInboxHold(writer http.ResponseWriter, request *http.Request, holds *inboxHolds, config InboxHandlerConfig, root, id string, claims auth.Claims) {
	hold := holds.start(claims.DeliveryClientID+"\x00"+claims.SessionID+"\x00"+id, func(ctx context.Context) (int64, error) {
		file, err := inbox.Find(root, id)
		if err != nil {
			return 0, err
		}
		return holdInboxFile(ctx, config, root, file, claims)
	})
	wait := time.NewTimer(inboxHoldAnswer)
	defer wait.Stop()
	select {
	case <-hold.done:
	case <-wait.C:
		writer.Header().Set("Cache-Control", "no-store")
		writer.WriteHeader(http.StatusAccepted)
		return
	case <-request.Context().Done():
		return
	}
	size, err := hold.size, hold.err
	var gone *clienttransfer.NotSharedError
	if errors.Is(err, inbox.ErrFileNotFound) || errors.As(err, &gone) {
		rejectInbox(writer, http.StatusNotFound, "inbox_file_not_found", "hold")
		return
	}
	if err != nil {
		observeInbox("inbox_hold", err)
		status, code := http.StatusInternalServerError, "inbox_unavailable"
		var tooLarge *clienttransfer.LimitError
		var changed *clienttransfer.SourceChangedError
		var refused *filetransfer.Error
		switch {
		case errors.As(err, &tooLarge):
			status, code = http.StatusRequestEntityTooLarge, "file_too_large"
		case errors.As(err, &changed):
		case errors.As(err, &refused):
			switch refused.Code {
			case filetransfer.InvalidSize, filetransfer.BatchLimit:
				status, code = http.StatusRequestEntityTooLarge, "file_too_large"
			case filetransfer.ResourceLimit, filetransfer.StorageUnavailable, filetransfer.InsufficientStorage:
				status, code = http.StatusInsufficientStorage, "storage_unavailable"
			}
		}
		rejectInbox(writer, status, code, "hold")
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(writer).Encode(map[string]int64{"size": size})
}

// holdInboxFile holds an Inbox item in the spool and returns the bytes held: a file's, or those of the tar a folder
// travels as. The item is opened below the Inbox without following a link.
func holdInboxFile(ctx context.Context, config InboxHandlerConfig, root string, file inbox.File, claims auth.Claims) (int64, error) {
	batch, err := clienttransfer.PrepareInside(ctx, root, file.Path, clienttransfer.Limits{MaxFileBytes: claims.MaxBytes, MaxBatchBytes: claims.MaxBytes})
	if err != nil {
		return 0, err
	}
	defer func() { _ = batch.Close() }() // only reads
	source := batch.Sources[0]
	transfers, err := config.Transfers.Create(ctx, filetransfer.CreateRequest{
		BatchID: "inbox_batch_" + claims.SessionID, SourceMachineID: config.MachineID, DestinationMachineID: claims.DeliveryClientID, DeliveryClientID: claims.DeliveryClientID,
		InitiatingUserID: claims.ActorID, SessionID: claims.SessionID, TransferMode: claims.TransferMode, MaxBytes: claims.MaxBytes,
		Files: []filetransfer.File{{Basename: source.Basename, Size: source.Size, SHA256: hex.EncodeToString(source.SHA256[:]), Directory: source.Folder != nil}},
	})
	if err != nil {
		return 0, err
	}
	// The bytes that were hashed: Complete checks the copy against the digest, so an item that changes in between fails
	// instead of being delivered half old, half new.
	if _, err = config.Transfers.Append(ctx, transfers[0].ID, 0, io.LimitReader(source.Reader, source.Size)); err == nil {
		_, err = config.Transfers.Complete(ctx, transfers[0].ID)
	}
	if err != nil {
		// The caller may be gone (its context ended): the half copy still leaves the spool.
		return 0, errors.Join(err, config.Transfers.Cancel(context.WithoutCancel(ctx), transfers[0].ID))
	}
	return source.Size, nil
}

// serveInboxRead streams the file id names, or the zip of the folder it names.
func serveInboxRead(writer http.ResponseWriter, request *http.Request, config InboxHandlerConfig, root, id string) {
	handle, file, err := inbox.Open(root, id)
	if errors.Is(err, inbox.ErrFileNotFound) && config.Archive != nil {
		serveInboxZip(writer, request, config, root, id)
		return
	}
	if err != nil {
		rejectInboxRead(writer, err)
		return
	}
	defer handle.Close()
	// Exactly the size read at open: a file that grows while it is read is cut off, not extended.
	content := io.NewSectionReader(contextReaderAt{ctx: request.Context(), reader: handle}, 0, file.Size)
	serveInboxContent(writer, request, transfername.Portable(file.Name), inboxEtag(file), content)
}

func serveInboxZip(writer http.ResponseWriter, request *http.Request, config InboxHandlerConfig, root, id string) {
	// A resumed download names the layout it began with, so its files are not read again.
	archive, name, err := config.Archive(root, id, request.Header.Get("If-Range"))
	if err != nil {
		rejectInboxRead(writer, err)
		return
	}
	reader := archive.Reader(request.Context())
	defer reader.Close()
	serveInboxContent(writer, request, name, inboxArchiveEtag(archive), io.NewSectionReader(reader, 0, archive.Size))
}

func rejectInboxRead(writer http.ResponseWriter, err error) {
	if errors.Is(err, inbox.ErrFileNotFound) {
		rejectInbox(writer, http.StatusNotFound, "inbox_file_not_found", "read")
		return
	}
	observeInbox("inbox_read", err)
	rejectInbox(writer, http.StatusInternalServerError, "inbox_unavailable", "read")
}

func serveInboxContent(writer http.ResponseWriter, request *http.Request, name, etag string, content io.ReadSeeker) {
	header := writer.Header()
	header.Set("Content-Type", "application/octet-stream")
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	// A resuming client sends Range with If-Range set to this tag: the bytes it kept are only continued while the
	// file still has this size and time, otherwise it gets the whole file again (net/http ServeContent).
	header.Set("ETag", etag)
	header.Set("Content-Disposition", "attachment; filename*=UTF-8''"+inboxDispositionName(name))
	http.ServeContent(writer, request, "", time.Time{}, content)
}

type contextReaderAt struct {
	ctx    context.Context
	reader io.ReaderAt
}

func (r contextReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.ReadAt(p, off)
}

func rejectInbox(writer http.ResponseWriter, status int, code, stage string) {
	log.Printf("inbox request rejected stage=%s status=%d", stage, status)
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(map[string]any{"error": map[string]any{"code": code}})
}

// inboxDispositionName percent-encodes a file name for an RFC 5987 extended filename parameter.
func inboxDispositionName(name string) string {
	const unreserved = "!#$&+-.^_`|~"
	var encoded strings.Builder
	for _, b := range []byte(name) {
		switch {
		case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9', strings.IndexByte(unreserved, b) >= 0:
			encoded.WriteByte(b)
		default:
			fmt.Fprintf(&encoded, "%%%02X", b)
		}
	}
	return encoded.String()
}

// observeInbox records why an inbox request was answered "inbox unavailable".
func observeInbox(stage string, err error) {
	errorreport.Current().ObserveFailure(context.Background(), "paperboat-daemon", "transfer", stage, "file_transfer_failed", err)
}
