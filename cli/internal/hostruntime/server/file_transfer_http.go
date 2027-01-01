package server

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"io"
	"io/fs"
	"net/http"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
)

const (
	HeaderUploadOffset = "Upload-Offset"
	HeaderUploadLength = "Upload-Length"
	HeaderUploadDigest = "Upload-Digest"
)

type FileTransferHandlerConfig struct {
	Service               *filetransfer.Service
	Journal               *operation.Journal
	Authorizer            AuthorizerFactory
	AuthorizeCreate       func(Authorization, CreateFileTransferRequest) bool
	ResolveDeliveryClient func(Authorization, CreateFileTransferRequest) (string, error)
	Owns                  func(Authorization, store.FileTransfer) bool
	MaxCreateBytes        int64
}

type FileTransferHandler struct {
	config FileTransferHandlerConfig
}

// NewNativeFileTransferHandler serves hash-verified application records over
// an authenticated native stream.
func NewNativeFileTransferHandler(config FileTransferHandlerConfig) (*FileTransferHandler, error) {
	if config.MaxCreateBytes == 0 {
		config.MaxCreateBytes = 2 << 20
	}
	if config.Service == nil || config.Journal == nil || config.Authorizer == nil || config.AuthorizeCreate == nil || config.MaxCreateBytes < 1024 || config.MaxCreateBytes > 2<<20 {
		return nil, ErrInvalidConfiguration
	}
	return &FileTransferHandler{config: config}, nil
}

type CreateFileTransferRequest struct {
	BatchID              string              `json:"batch_id"`
	SourceMachineID      string              `json:"source_machine_id"`
	DestinationMachineID string              `json:"destination_machine_id"`
	InitiatingUserID     string              `json:"initiating_user_id"`
	SessionID            string              `json:"session_id,omitempty"`
	Files                []filetransfer.File `json:"files,omitempty"`
	// SealedManifest and ManifestKey prove that Files is the list a teammate approved (shared/storedfiles).
	SealedManifest []byte `json:"sealed_manifest,omitempty"`
	ManifestKey    []byte `json:"manifest_key,omitempty"`
}

type createFileTransferResponse struct {
	BatchID   string               `json:"batch_id"`
	Transfers []store.FileTransfer `json:"transfers"`
}

type completeFileTransferResponse struct {
	Transfer store.FileTransfer `json:"transfer"`
	Result   struct {
		Code string `json:"code"`
		Path string `json:"path,omitempty"`
		// FileID is the item's id in this machine's Inbox, for a share link to it.
		FileID string `json:"file_id,omitempty"`
	} `json:"result"`
}

func (h *FileTransferHandler) Capabilities() []string { return []string{"file-transfer.v1"} }

func (h *FileTransferHandler) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	requestID := request.Header.Get(HeaderRequestID)
	authorization, release, ok := h.authorize(writer, request, requestID)
	if !ok {
		return
	}
	defer release()
	if authorization.Revoked != nil && authorization.Revoked.Load() {
		writeHTTPError(writer, requestID, "canceled", http.StatusUnauthorized, false)
		return
	}
	if authorization.RevokedSignal != nil {
		ctx, cancel := context.WithCancel(request.Context())
		defer cancel()
		go func() {
			select {
			case <-authorization.RevokedSignal:
				cancel()
				interruptTransferBody(writer, request)
			case <-ctx.Done():
			}
		}()
		request = request.WithContext(ctx)
	}
	relative := strings.TrimPrefix(path.Clean(request.URL.Path), "/v1/file-transfers")
	if relative == "." || relative == "" || relative == "/" {
		h.serveCollection(writer, request, requestID, authorization)
		return
	}
	if relative == "/policy" {
		if request.Method != http.MethodGet || request.URL.RawQuery != "" {
			methodNotAllowed(writer, http.MethodGet)
			return
		}
		writer.Header().Set("Cache-Control", "no-store")
		writeJSON(writer, http.StatusOK, map[string]any{"file_transfer_policy": h.config.Service.Policy()})
		return
	}
	if relative == "/pending" {
		h.servePending(writer, request, requestID, authorization)
		return
	}
	parts := strings.Split(strings.Trim(relative, "/"), "/")
	if len(parts) < 1 || len(parts) > 3 || parts[0] == "" {
		writeHTTPError(writer, requestID, "not_found", http.StatusNotFound, false)
		return
	}
	id := parts[0]
	if len(parts) == 1 {
		h.serveManifest(writer, request, requestID, authorization, id)
		return
	}
	if len(parts) != 2 {
		writeHTTPError(writer, requestID, "not_found", http.StatusNotFound, false)
		return
	}
	switch parts[1] {
	case "content":
		h.serveContent(writer, request, requestID, authorization, id)
	case "complete":
		h.serveComplete(writer, request, requestID, authorization, id)
	case "receipt":
		h.serveReceipt(writer, request, requestID, authorization, id)
	default:
		writeHTTPError(writer, requestID, "not_found", http.StatusNotFound, false)
	}
}

// Interrupt the transport read before closing net/http's body: Close itself
// waits for a blocked Read and otherwise cannot release an active sender.
func interruptTransferBody(writer http.ResponseWriter, request *http.Request) {
	_ = http.NewResponseController(writer).SetReadDeadline(time.Now())
	_ = request.Body.Close()
}

func (h *FileTransferHandler) authorize(writer http.ResponseWriter, request *http.Request, requestID string) (Authorization, func(), bool) {
	release := func() {}
	token, ok := bearerToken(request.Header.Values("Authorization"))
	if !ok {
		writeHTTPError(writer, requestID, "unauthorized", http.StatusUnauthorized, false)
		return Authorization{}, release, false
	}
	cached, _ := request.Context().Value(httpAdmissionKey{}).(*httpAdmission)
	if cached != nil {
		cached.mu.Lock()
		defer cached.mu.Unlock()
		if cached.authorization != nil {
			if cached.token != token || cached.lifetime.Check() != nil {
				writeHTTPError(writer, requestID, "unauthorized", http.StatusUnauthorized, false)
				return Authorization{}, release, false
			}
			return *cached.authorization, release, true
		}
	}
	authorizer, err := h.config.Authorizer(token)
	if err != nil {
		writeHTTPError(writer, requestID, "unauthorized", http.StatusUnauthorized, false)
		return Authorization{}, release, false
	}
	if authorizer == nil {
		reportAuthorizationFailure(request.Context(), ErrInvalidConfiguration)
		writeHTTPError(writer, requestID, "storage_unavailable", http.StatusServiceUnavailable, true)
		return Authorization{}, release, false
	}
	if closer, ok := authorizer.(AuthorizationCloser); ok {
		release = closer.CloseAuthorization
	}
	frame := protocol.Frame{Type: "request", Version: protocol.ProtocolVersion, RequestID: requestID, OperationID: request.Header.Get(HeaderOperationID), Capability: "file-transfer.v1"}
	authz, err := authorizer.Authorize(request.Context(), frame)
	if err == nil && authz.JournalBinding != "" && cached != nil {
		err = cached.keep(token, authz, release)
		if err == nil {
			release = func() {}
		}
	}
	if err != nil || authz.JournalBinding == "" {
		release()
		if reportAuthorizationFailure(request.Context(), err) {
			writeHTTPError(writer, requestID, "storage_unavailable", http.StatusServiceUnavailable, true)
		} else {
			writeHTTPError(writer, requestID, "unauthorized", http.StatusUnauthorized, false)
		}
		return Authorization{}, func() {}, false
	}
	return authz, release, true
}

func (h *FileTransferHandler) serveCollection(writer http.ResponseWriter, request *http.Request, requestID string, authorization Authorization) {
	if request.Method == http.MethodGet {
		if authorization.SourceMachineID == "" || authorization.UserID == "" {
			writeHTTPError(writer, requestID, "not_found_or_forbidden", http.StatusNotFound, false)
			return
		}
		limit := 50
		if raw := request.URL.Query().Get("limit"); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1 || parsed > 200 {
				writeHTTPError(writer, requestID, "invalid_request", http.StatusBadRequest, false)
				return
			}
			limit = parsed
		}
		offset := 0
		if raw := request.URL.Query().Get("offset"); raw != "" {
			value, err := strconv.Atoi(raw)
			if err != nil || value < 0 {
				writeHTTPError(writer, requestID, "invalid_request", http.StatusBadRequest, false)
				return
			}
			offset = value
		}
		sessionID := request.URL.Query().Get("session_id")
		if authorization.SessionID != "" && sessionID != authorization.SessionID {
			writeHTTPError(writer, requestID, "not_found_or_forbidden", http.StatusNotFound, false)
			return
		}
		if !protocol.ValidFileTransferHistoryFilters(request.URL.Query().Get("q"), request.URL.Query().Get("state")) {
			writeHTTPError(writer, requestID, "invalid_request", http.StatusBadRequest, false)
			return
		}
		page, err := h.config.Service.List(request.Context(), authorization.SourceMachineID, authorization.UserID, sessionID, limit, offset, request.URL.Query().Get("q"), request.URL.Query().Get("state"))
		if err != nil {
			writeFileTransferError(request.Context(), "command", writer, requestID, err)
			return
		}
		writeJSON(writer, http.StatusOK, page)
		return
	}
	if request.Method != http.MethodPost {
		methodNotAllowed(writer, http.MethodGet, http.MethodPost)
		return
	}
	operationID := request.Header.Get(HeaderOperationID)
	if len(operationID) < 8 || len(operationID) > 128 {
		writeHTTPError(writer, requestID, "invalid_request", http.StatusBadRequest, false)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, h.config.MaxCreateBytes))
	if err != nil {
		writeHTTPError(writer, requestID, "invalid_request", http.StatusBadRequest, false)
		return
	}
	var input CreateFileTransferRequest
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || decoder.Decode(&struct{}{}) != io.EOF || input.BatchID == "" || input.SourceMachineID == "" || input.DestinationMachineID == "" || input.InitiatingUserID == "" || authorization.SessionID != "" && input.SessionID != authorization.SessionID || !h.config.AuthorizeCreate(authorization, input) {
		writeHTTPError(writer, requestID, "invalid_request", http.StatusBadRequest, false)
		return
	}
	if len(input.Files) == 0 {
		writeHTTPError(writer, requestID, "invalid_request", http.StatusBadRequest, false)
		return
	}
	if transfers, exists, matches, recoverErr := h.recoverBatch(request.Context(), authorization, input); recoverErr != nil {
		writeFileTransferError(request.Context(), "command", writer, requestID, recoverErr)
		return
	} else if exists {
		if !matches {
			writeHTTPError(writer, requestID, "operation_conflict", http.StatusConflict, false)
			return
		}
		writer.Header().Set(HeaderReplayed, "true")
		writeJSON(writer, http.StatusCreated, createFileTransferResponse{BatchID: input.BatchID, Transfers: transfers})
		return
	}
	canonical, _ := json.Marshal(struct {
		Binding string                    `json:"binding"`
		Request CreateFileTransferRequest `json:"request"`
	}{authorization.JournalBinding, input})
	clientID := ""
	var resolveErr error
	if h.config.ResolveDeliveryClient != nil {
		clientID, resolveErr = h.config.ResolveDeliveryClient(authorization, input)
	}
	if resolveErr != nil {
		writeFileTransferError(request.Context(), "peer_authority", writer, requestID, resolveErr)
		return
	}
	var createFailure error
	outcome, replay, err := h.config.Journal.Execute(request.Context(), operationID, canonical, func(ctx context.Context) operation.Outcome {
		create := filetransfer.CreateRequest{BatchID: input.BatchID, SourceMachineID: input.SourceMachineID, DestinationMachineID: input.DestinationMachineID, InitiatingUserID: input.InitiatingUserID, SessionID: input.SessionID, DeliveryClientID: clientID, Files: input.Files, MaxBytes: transferMaxBytes(authorization), TransferMode: transferMode(authorization)}
		transfers, createErr := h.config.Service.Create(ctx, create)
		if createErr != nil {
			createFailure = createErr
			code := fileTransferErrorCode(createErr)
			return operation.Outcome{ErrorCode: code, Forget: code == "resource_limit"}
		}
		encoded, marshalErr := json.Marshal(createFileTransferResponse{BatchID: input.BatchID, Transfers: transfers})
		if marshalErr != nil {
			createFailure = marshalErr
			return operation.Outcome{ErrorCode: "storage_unavailable"}
		}
		return operation.Outcome{Result: encoded}
	})
	if err != nil {
		code := operationErrorCode(err)
		if code == "storage_unavailable" {
			reportFileTransferFailure(request.Context(), "command", err)
		}
		writeHTTPError(writer, requestID, code, operationHTTPStatus(code), false)
		return
	}
	if outcome.ErrorCode != "" {
		if createFailure != nil {
			reportFileTransferFailure(request.Context(), "command", createFailure)
		}
		writeHTTPErrorDetails(writer, requestID, outcome.ErrorCode, fileTransferHTTPStatus(outcome.ErrorCode), false, insufficientStorageDetails(createFailure))
		return
	}
	if replay {
		writer.Header().Set(HeaderReplayed, "true")
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(http.StatusCreated)
	_, _ = writer.Write(outcome.Result)
}

func (h *FileTransferHandler) recoverBatch(ctx context.Context, authorization Authorization, input CreateFileTransferRequest) ([]store.FileTransfer, bool, bool, error) {
	existing, err := h.config.Service.Batch(ctx, input.BatchID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, false, false, nil
		}
		return nil, false, false, err
	}
	if len(existing) != len(input.Files) {
		return nil, true, false, nil
	}
	ordered := make([]store.FileTransfer, len(input.Files))
	used := make([]bool, len(existing))
	for inputIndex, file := range input.Files {
		matched := -1
		for existingIndex, transfer := range existing {
			if used[existingIndex] || transfer.SourceMachineID != input.SourceMachineID || transfer.DestinationMachineID != input.DestinationMachineID || transfer.InitiatingUserID != input.InitiatingUserID || transfer.SessionID != input.SessionID || h.config.ResolveDeliveryClient == nil && transfer.DeliveryClientID != "" {
				continue
			}
			if transfer.Basename == file.Basename && transfer.Size == file.Size && transfer.SHA256 == file.SHA256 {
				matched = existingIndex
				break
			}
		}
		if matched < 0 {
			return nil, true, false, nil
		}
		used[matched] = true
		ordered[inputIndex] = existing[matched]
	}
	return ordered, true, true, nil
}

func (h *FileTransferHandler) serveManifest(writer http.ResponseWriter, request *http.Request, requestID string, authorization Authorization, id string) {
	transfer, ok := h.owned(writer, request, requestID, authorization, id)
	if !ok {
		return
	}
	switch request.Method {
	case http.MethodGet:
		writeJSON(writer, http.StatusOK, transfer)
	case http.MethodDelete:
		if err := h.config.Service.Cancel(request.Context(), id); err != nil {
			writeFileTransferError(request.Context(), "delivery", writer, requestID, err)
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	default:
		methodNotAllowed(writer, http.MethodGet, http.MethodDelete)
	}
}

func (h *FileTransferHandler) serveContent(writer http.ResponseWriter, request *http.Request, requestID string, authorization Authorization, id string) {
	transfer, ok := h.owned(writer, request, requestID, authorization, id)
	if !ok {
		return
	}
	etag := `"sha256:` + transfer.SHA256 + `"`
	switch request.Method {
	case http.MethodHead:
		// A canceled transfer has no offset to resume from: a sender whose PATCH was answered "canceled" (499, which it
		// retries, as a dying peer stream answers the same) asks here, and must be told it is over, not that it may go on
		// (a send canceled by the receiver kept retrying for its whole 32 minute recovery window).
		if transfer.State == "canceled" {
			writeFileTransferError(request.Context(), "delivery", writer, requestID, &filetransfer.Error{Code: filetransfer.StateConflict})
			return
		}
		writer.Header().Set(HeaderUploadOffset, strconv.FormatInt(transfer.CommittedOffset, 10))
		writer.Header().Set(HeaderUploadLength, strconv.FormatInt(transfer.Size, 10))
		writer.Header().Set(HeaderUploadDigest, "sha256="+transfer.SHA256)
		writer.Header().Set("ETag", etag)
		writer.WriteHeader(http.StatusNoContent)
	case http.MethodPatch:
		if request.Header.Get("Content-Type") != "application/offset+octet-stream" {
			writeHTTPError(writer, requestID, "invalid_request", http.StatusUnsupportedMediaType, false)
			return
		}
		offset, err := strconv.ParseInt(request.Header.Get(HeaderUploadOffset), 10, 64)
		if err != nil {
			writeHTTPError(writer, requestID, "invalid_request", http.StatusBadRequest, false)
			return
		}
		// Declared-length pre-reject: fail before AppendSegment opens the spool, so nothing is written.
		// Chunked/unknown bodies (ContentLength < 0) skip this and rely on the streaming cap in Service.append.
		if offset == transfer.CommittedOffset && request.ContentLength >= 0 {
			if request.ContentLength > protocol.FileTransferSegmentBytes || request.ContentLength > transfer.Size-offset {
				writeFileTransferError(request.Context(), "delivery", writer, requestID, &filetransfer.Error{Code: filetransfer.InvalidSize})
				return
			}
		}
		stopClose := make(chan struct{})
		go func() {
			select {
			case <-h.config.Service.CancellationSignal(id):
				interruptTransferBody(writer, request)
			case <-request.Context().Done():
			case <-stopClose:
			}
		}()
		updated, err := h.config.Service.AppendSegment(request.Context(), id, offset, request.Body)
		close(stopClose)
		if err != nil {
			writeFileTransferError(request.Context(), "delivery", writer, requestID, err)
			return
		}
		if updated.CommittedOffset < updated.Size {
			holdTransferConnection(request.Context())
		}
		writer.Header().Set(HeaderUploadOffset, strconv.FormatInt(updated.CommittedOffset, 10))
		writer.WriteHeader(http.StatusNoContent)
	case http.MethodGet:
		if match := request.Header.Get("If-Match"); match != "" && match != etag {
			writeHTTPError(writer, requestID, "precondition_failed", http.StatusPreconditionFailed, false)
			return
		}
		file, current, err := h.config.Service.OpenContent(request.Context(), id)
		if err != nil {
			writeFileTransferError(request.Context(), "stream_open", writer, requestID, err)
			return
		}
		defer file.Close()
		writer.Header().Set("ETag", etag)
		writer.Header().Set("Content-Type", "application/octet-stream")
		writer.Header().Set("Accept-Ranges", "bytes")
		http.ServeContent(writer, request, current.Basename, current.CreatedAt, contextReadSeeker{ctx: request.Context(), reader: file})
	default:
		methodNotAllowed(writer, http.MethodHead, http.MethodPatch, http.MethodGet)
	}
}

type contextReadSeeker struct {
	ctx    context.Context
	reader io.ReadSeeker
}

func (r contextReadSeeker) Read(buffer []byte) (int, error) {
	select {
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	default:
		return r.reader.Read(buffer)
	}
}

func (r contextReadSeeker) Seek(offset int64, whence int) (int64, error) {
	return r.reader.Seek(offset, whence)
}

func (h *FileTransferHandler) serveComplete(writer http.ResponseWriter, request *http.Request, requestID string, authorization Authorization, id string) {
	if request.Method != http.MethodPost {
		methodNotAllowed(writer, http.MethodPost)
		return
	}
	_, ok := h.owned(writer, request, requestID, authorization, id)
	if !ok {
		return
	}
	transfer, err := h.config.Service.Complete(request.Context(), id)
	if err != nil {
		writeFileTransferError(request.Context(), "delivery", writer, requestID, err)
		return
	}
	result := completeFileTransferResponse{Transfer: transfer}
	result.Result.Code = "published"
	if transfer.State == "pending" {
		result.Result.Code = "pending"
	}
	if transfer.State == "published" {
		published, err := h.config.Service.PublishedPath(request.Context(), id)
		if err != nil {
			writeFileTransferError(request.Context(), "delivery", writer, requestID, err)
			return
		}
		_ = inbox.NoteSender(published, authorization.Sender) // never fails a delivery
		result.Result.Path = published
		if result.Result.FileID, err = inbox.FileID(filepath.Dir(published), filepath.Base(published)); err != nil {
			writeFileTransferError(request.Context(), "delivery", writer, requestID, err)
			return
		}
	}
	writeJSON(writer, http.StatusOK, result)
}

func (h *FileTransferHandler) servePending(writer http.ResponseWriter, request *http.Request, requestID string, authorization Authorization) {
	if request.Method != http.MethodGet {
		methodNotAllowed(writer, http.MethodGet)
		return
	}
	sessionID := request.URL.Query().Get("session_id")
	if sessionID == "" || authorization.SessionID != "" && sessionID != authorization.SessionID {
		writeHTTPError(writer, requestID, "not_found_or_forbidden", http.StatusNotFound, false)
		return
	}
	waitSeconds, err := strconv.Atoi(request.URL.Query().Get("wait_seconds"))
	if err != nil || waitSeconds < 0 || waitSeconds > 30 {
		writeHTTPError(writer, requestID, "invalid_request", http.StatusBadRequest, false)
		return
	}
	// Pending only observes authorized metadata. An idle poll must not hold
	// native mutation admission while an update drains writes. Worker shutdown
	// and authorization revocation still cancel this request.
	if release, ok := request.Context().Value(releaseHTTPMutationKey{}).(func()); ok {
		release()
	}
	deadline := time.NewTimer(time.Duration(waitSeconds) * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		transfers, err := h.config.Service.Pending(request.Context(), collector(authorization), sessionID, 10)
		if err != nil {
			writeFileTransferError(request.Context(), "delivery", writer, requestID, err)
			return
		}
		if len(transfers) > 0 {
			writeJSON(writer, http.StatusOK, map[string]any{"transfers": transfers})
			return
		}
		if waitSeconds == 0 {
			writeJSON(writer, http.StatusOK, map[string]any{"transfers": []store.FileTransfer{}})
			return
		}
		select {
		case <-request.Context().Done():
			return
		case <-deadline.C:
			writeJSON(writer, http.StatusOK, map[string]any{"transfers": []store.FileTransfer{}})
			return
		case <-ticker.C:
		}
	}
}

func (h *FileTransferHandler) serveReceipt(writer http.ResponseWriter, request *http.Request, requestID string, authorization Authorization, id string) {
	if request.Method != http.MethodPost {
		methodNotAllowed(writer, http.MethodPost)
		return
	}
	transfer, ok := h.owned(writer, request, requestID, authorization, id)
	if !ok {
		return
	}
	var input struct {
		ResultCode string `json:"result_code"`
		Path       string `json:"path"`
	}
	decoder := json.NewDecoder(io.LimitReader(request.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || !validReceipt(input.ResultCode, input.Path) {
		writeHTTPError(writer, requestID, "invalid_request", http.StatusBadRequest, false)
		return
	}
	if err := h.config.Service.Receipt(request.Context(), id, transfer.DeliveryClientID, input.ResultCode, input.Path); err != nil {
		writeFileTransferError(request.Context(), "delivery", writer, requestID, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func validReceipt(code, path string) bool {
	if code == "stored" {
		return path != "" && !strings.HasPrefix(path, "/") && strings.HasPrefix(path, "Paperboat Inbox/")
	}
	if path != "" {
		return false
	}
	switch code {
	case "invalid_path", "invalid_size", "digest_mismatch", "offset_conflict", "recipient_unavailable", "storage_unavailable", "resource_limit", "canceled", "delivery_timeout":
		return true
	default:
		return false
	}
}

// collector is who the credential collects held files as: the phone a collection credential names, else the connected
// client. An upload credential names a phone too, as who may collect, and must not collect as it.
func collector(authorization Authorization) string {
	if authorization.TransferDirection == "receive" {
		return authorization.DeliveryClientID
	}
	return authorization.ClientID
}

func (h *FileTransferHandler) owned(writer http.ResponseWriter, request *http.Request, requestID string, authorization Authorization, id string) (store.FileTransfer, bool) {
	transfer, err := h.config.Service.Get(request.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeHTTPError(writer, requestID, "not_found_or_forbidden", http.StatusNotFound, false)
		} else {
			writeFileTransferError(request.Context(), "peer_authority", writer, requestID, err)
		}
		return store.FileTransfer{}, false
	}
	owned := transfer.DeliveryClientID != "" && transfer.DeliveryClientID == collector(authorization) && (authorization.SessionID == "" || transfer.SessionID == authorization.SessionID)
	if authorization.SourceMachineID != "" && transfer.SourceMachineID == authorization.SourceMachineID && (authorization.UserID == "" || transfer.InitiatingUserID == authorization.UserID) && (authorization.SessionID == "" || transfer.SessionID == authorization.SessionID) {
		owned = true
	}
	if authorization.MachineID != "" && transfer.DestinationMachineID == authorization.MachineID && (authorization.UserID == "" || transfer.InitiatingUserID == authorization.UserID) {
		owned = true
	}
	if h.config.Owns != nil {
		owned = h.config.Owns(authorization, transfer)
	}
	if !owned {
		writeHTTPError(writer, requestID, "not_found_or_forbidden", http.StatusNotFound, false)
		return store.FileTransfer{}, false
	}
	return transfer, true
}
func methodNotAllowed(writer http.ResponseWriter, methods ...string) {
	writer.Header().Set("Allow", strings.Join(methods, ", "))
	http.Error(writer, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
}
func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}
func writeFileTransferError(ctx context.Context, stage string, writer http.ResponseWriter, requestID string, err error) {
	code := reportFileTransferFailure(ctx, stage, err)
	status, permanent := fileTransferHTTPStatus(code), code == "storage_unavailable" && permanentStorageFailure(err)
	if permanent { // a 503 would be retried until the timeout
		status = http.StatusInsufficientStorage
	}
	retryable := code == "storage_unavailable" && !permanent || code == "resource_limit" || code == "update_in_progress" || code == "no_active_writer"
	writeHTTPErrorDetails(writer, requestID, code, status, retryable, insufficientStorageDetails(err))
}

// permanentStorageFailure reports an Inbox write the operating system refuses for a reason waiting will not change.
func permanentStorageFailure(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) || errors.Is(err, syscall.ENAMETOOLONG) || errors.Is(err, syscall.EFBIG) || writeProtected(err)
}

// storageOSError is the operating system's own words for the failure (a read-only file system, access denied),
// without the path it names, so the sender can show the cause.
func storageOSError(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno.Error()
	}
	return ""
}

// insufficientStorageDetails carries how much room the files need and the receiver has, when the
// shortage was measured before anything was sent, so the sender can name both.
func insufficientStorageDetails(err error) map[string]any {
	if osError := storageOSError(err); osError != "" && fileTransferErrorCode(err) == "storage_unavailable" {
		return map[string]any{"os_error": osError}
	}
	var transferErr *filetransfer.Error
	if !errors.As(err, &transferErr) || transferErr == nil {
		return nil
	}
	switch {
	case transferErr.Code == filetransfer.FileTooLarge:
		return map[string]any{"file_bytes": transferErr.FileBytes, "file_limit_bytes": transferErr.FileLimit, "file_system": transferErr.FileSystem}
	case transferErr.Code == filetransfer.InsufficientStorage && transferErr.NeededBytes != 0:
		return map[string]any{"needed_bytes": transferErr.NeededBytes, "free_bytes": transferErr.FreeBytes}
	}
	return nil
}

func reportFileTransferFailure(ctx context.Context, stage string, err error) string {
	code := fileTransferErrorCode(err)
	switch code {
	case "storage_unavailable":
		errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", "transfer", stage, "file_transfer_failed", err)
	case "delivery_timeout":
		errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "transfer", stage, "file_transfer_failed", err)
	}
	return code
}

func fileTransferErrorCode(err error) string {
	var transferErr *filetransfer.Error
	if errors.As(err, &transferErr) && transferErr != nil {
		return string(transferErr.Code)
	}
	if errors.Is(err, store.ErrNotFound) {
		return "not_found"
	}
	if errors.Is(err, store.ErrConflict) {
		return "state_conflict"
	}
	if errors.Is(err, filetransfer.ErrNoActiveWriter) {
		return "no_active_writer"
	}
	if allErrorLeavesMatch(err, func(leaf error) bool { return leaf == context.Canceled || leaf == context.DeadlineExceeded }) {
		if errors.Is(err, context.DeadlineExceeded) {
			return "delivery_timeout"
		}
		return "canceled"
	}
	return "storage_unavailable"
}
func fileTransferHTTPStatus(code string) int {
	switch code {
	case "invalid_path", "not_found":
		return http.StatusNotFound
	case "invalid_size", "batch_limit":
		return http.StatusBadRequest
	case "offset_conflict", "state_conflict":
		return http.StatusConflict
	case "no_active_writer", "recipient_unavailable":
		return http.StatusConflict
	case "digest_mismatch":
		return http.StatusUnprocessableEntity
	case "canceled":
		return 499
	case "resource_limit":
		return http.StatusTooManyRequests
	case "insufficient_storage":
		return http.StatusInsufficientStorage
	case "file_too_large":
		return http.StatusRequestEntityTooLarge
	default:
		return http.StatusServiceUnavailable
	}
}

// transferMode is the credential's signed transfer mode, "" when it carries none.
func transferMode(authorization Authorization) string {
	if claims, ok := authorization.Value.(auth.Claims); ok {
		return claims.TransferMode
	}
	return ""
}

// transferMaxBytes is the signed bound of an Automatic credential (its declared batch total), 0 when none.
func transferMaxBytes(authorization Authorization) int64 {
	if claims, ok := authorization.Value.(auth.Claims); ok {
		return claims.MaxBytes
	}
	return 0
}
