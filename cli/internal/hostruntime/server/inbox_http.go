package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/sharedfolder"
	"github.com/pinksaucepasta/paperboat/cli/internal/transfername"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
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
	// Transfers is the spool a file is held in for an app; without it the machine holds none.
	Transfers    *filetransfer.Service
	Capabilities CapabilityGate
}

// NewInboxHandler serves the Paperboat Inbox. On a native stream GET /v1/inbox-files lists it,
// GET /v1/inbox-files/{id} streams one file, DELETE removes it and POST has this machine send it on to another. Of a folder, GET ?folder={path} lists one level and
// ?path={path} streams a file in it, under the same credential to read that id. For the control plane HEAD answers a file's size
// and POST holds a copy in the file-transfer spool for the app the credential names. Each call carries a
// single-use credential bound to this machine and one operation (and one file); the file is found
// by its id in the Inbox folder, never by a path the caller supplies. Nothing is kept anywhere else.
func NewInboxHandler(config InboxHandlerConfig) (http.Handler, error) {
	config.MachineID = strings.TrimSpace(config.MachineID)
	if config.Authorizer == nil || config.MachineID == "" || config.InboxPath == nil {
		return nil, errors.New("invalid inbox handler configuration")
	}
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
			listing, err := listInbox(root)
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
			serveInboxHold(writer, request, config, root, id, claims)
			return
		}
		if request.Method == http.MethodHead {
			serveInboxSize(writer, root, id)
			return
		}
		if folder := request.URL.Query(); folder.Has("folder") {
			listing, err := listInboxFolder(root, id, folder.Get("folder"))
			serveInboxListing(writer, listing, err)
			return
		}
		serveInboxRead(writer, request, root, id)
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
}

// inboxListing is the Inbox, newest first, or one level of a folder in it, folders first and then by name. Total counts
// every file and folder there, Items holds the first inboxListLimit, or inboxFolderLimit in a folder.
type inboxListing struct {
	Total int         `json:"total"`
	Items []inboxItem `json:"items"`
}

func listInbox(root string) (inboxListing, error) {
	return listingOf(inbox.Entries(root, inboxListLimit))
}

func listInboxFolder(root, id, path string) (inboxListing, error) {
	folder, _, err := inbox.OpenFolder(root, id)
	if err != nil {
		return inboxListing{}, err
	}
	defer folder.Close()
	return listingOf(inbox.FolderEntries(folder, path, inboxFolderLimit))
}

func listingOf(files []inbox.File, total int, err error) (inboxListing, error) {
	answer := inboxListing{Total: total, Items: make([]inboxItem, 0, len(files))}
	for _, file := range files {
		answer.Items = append(answer.Items, inboxItem{ID: file.ID, Name: file.Name, Size: file.Size, ReceivedAt: file.ReceivedAt, Folder: file.Folder, Items: file.Items})
	}
	return answer, err
}

func serveInboxListing(writer http.ResponseWriter, answer inboxListing, err error) {
	if errors.Is(err, inbox.ErrFileNotFound) {
		rejectInbox(writer, http.StatusNotFound, "inbox_file_not_found", "list")
		return
	}
	if err != nil {
		log.Printf("inbox list failed: %v", err)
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
	switch {
	case errors.Is(err, inbox.ErrFileNotFound):
		rejectInbox(writer, http.StatusNotFound, "inbox_file_not_found", "size")
		return
	case errors.Is(err, sharedfolder.ErrTooMany):
		rejectInbox(writer, http.StatusRequestEntityTooLarge, "file_too_large", "size")
		return
	case err != nil:
		log.Printf("inbox size failed: %v", err)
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
		log.Printf("inbox delete failed: %v", err)
		rejectInbox(writer, http.StatusInternalServerError, "inbox_unavailable", "delete")
	}
}

// serveInboxSend starts sending the file id names to the machine the body names, or says how far that send is.
func serveInboxSend(writer http.ResponseWriter, request *http.Request, config InboxHandlerConfig, root, id, user string) {
	var ask struct {
		SendID    string `json:"send_id"`
		MachineID string `json:"machine_id"`
		Poll      bool   `json:"poll"`
	}
	if err := json.NewDecoder(io.LimitReader(request.Body, 4<<10)).Decode(&ask); err != nil {
		rejectInbox(writer, http.StatusBadRequest, "invalid_request", "send")
		return
	}
	state, code := config.Send(user, root, machinechannel.Request{FileID: id, SendID: ask.SendID, MachineID: ask.MachineID, Poll: ask.Poll})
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

// serveInboxHold copies one Inbox file into the file-transfer spool, held for one app, exactly as an upload for that app
// is (browser_file_transfer.go): the delivery is the batch's session and only the app may collect it. It answers the
// size held, which the control plane declares to the app.
func serveInboxHold(writer http.ResponseWriter, request *http.Request, config InboxHandlerConfig, root, id string, claims auth.Claims) {
	handle, file, err := inbox.Open(root, id)
	if errors.Is(err, inbox.ErrFileNotFound) {
		rejectInbox(writer, http.StatusNotFound, "inbox_file_not_found", "hold")
		return
	}
	if err != nil {
		log.Printf("inbox hold failed: %v", err)
		rejectInbox(writer, http.StatusInternalServerError, "inbox_unavailable", "hold")
		return
	}
	defer handle.Close()
	if err := holdInboxFile(request.Context(), config, handle, file, claims); err != nil {
		log.Printf("inbox hold failed: %v", err)
		status, code := http.StatusInternalServerError, "inbox_unavailable"
		var refused *filetransfer.Error
		if errors.As(err, &refused) {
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
	_ = json.NewEncoder(writer).Encode(map[string]int64{"size": file.Size})
}

func holdInboxFile(ctx context.Context, config InboxHandlerConfig, handle io.ReaderAt, file inbox.File, claims auth.Claims) error {
	if file.Size > claims.MaxBytes {
		return &filetransfer.Error{Code: filetransfer.InvalidSize}
	}
	// The file as it was when opened, for both reads: Complete checks the copy against the digest, so a file that
	// changes in between fails instead of being delivered half old, half new.
	content := func() io.Reader {
		return io.NewSectionReader(contextReaderAt{ctx: ctx, reader: handle}, 0, file.Size)
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, content()); err != nil {
		return err
	}
	transfers, err := config.Transfers.Create(ctx, filetransfer.CreateRequest{
		BatchID: "inbox_batch_" + claims.SessionID, SourceMachineID: config.MachineID, DestinationMachineID: claims.DeliveryClientID, DeliveryClientID: claims.DeliveryClientID,
		InitiatingUserID: claims.ActorID, SessionID: claims.SessionID, TransferMode: claims.TransferMode, MaxBytes: claims.MaxBytes,
		Files: []filetransfer.File{{Basename: file.Name, Size: file.Size, SHA256: hex.EncodeToString(hash.Sum(nil))}},
	})
	if err != nil {
		return err
	}
	if _, err = config.Transfers.Append(ctx, transfers[0].ID, 0, content()); err == nil {
		_, err = config.Transfers.Complete(ctx, transfers[0].ID)
	}
	if err != nil {
		// The caller may be gone (its context ended): the half copy still leaves the spool.
		return errors.Join(err, config.Transfers.Cancel(context.WithoutCancel(ctx), transfers[0].ID))
	}
	return nil
}

// serveInboxRead streams the file id names, or with ?path= the file at that path inside the folder id names.
func serveInboxRead(writer http.ResponseWriter, request *http.Request, root, id string) {
	handle, file, err := openInboxFile(root, id, request.URL.Query().Get("path"))
	if errors.Is(err, inbox.ErrFileNotFound) {
		rejectInbox(writer, http.StatusNotFound, "inbox_file_not_found", "read")
		return
	}
	if err != nil {
		log.Printf("inbox read failed: %v", err)
		rejectInbox(writer, http.StatusInternalServerError, "inbox_unavailable", "read")
		return
	}
	defer handle.Close()
	header := writer.Header()
	header.Set("Content-Type", "application/octet-stream")
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	// A resuming client sends Range with If-Range set to this tag: the bytes it kept are only continued while the
	// file still has this size and time, otherwise it gets the whole file again (net/http ServeContent).
	header.Set("ETag", inboxEtag(file))
	header.Set("Content-Disposition", "attachment; filename*=UTF-8''"+inboxDispositionName(transfername.Portable(file.Name)))
	// Exactly the size read at open: a file that grows while it is read is cut off, not extended.
	http.ServeContent(writer, request, "", time.Time{}, io.NewSectionReader(contextReaderAt{ctx: request.Context(), reader: handle}, 0, file.Size))
}

func openInboxFile(root, id, path string) (*os.File, inbox.File, error) {
	if path == "" {
		return inbox.Open(root, id)
	}
	folder, _, err := inbox.OpenFolder(root, id)
	if err != nil {
		return nil, inbox.File{}, err
	}
	defer folder.Close()
	return inbox.OpenInFolder(folder, path)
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
