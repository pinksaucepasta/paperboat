package server

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
)

type LocalFileTransferConfig struct {
	Token            string
	MachineID        string
	Service          *filetransfer.Service
	ResolveRecipient func(sessionID, destinationMachineID string) (string, error)
	// EligibleDestinations is the machines typing into a session now: where pb send inside it may send.
	EligibleDestinations func(sessionID string) ([]string, error)
}

type LocalFileTransferHandler struct {
	config LocalFileTransferConfig
}

type localFileTransferCreate struct {
	BatchID              string              `json:"batch_id"`
	DestinationMachineID string              `json:"destination_machine_id"`
	InitiatingUserID     string              `json:"initiating_user_id"`
	SessionID            string              `json:"session_id"`
	ExpiresAt            time.Time           `json:"expires_at"`
	Files                []filetransfer.File `json:"files"`
}

func NewNativeLocalFileTransferHandler(config LocalFileTransferConfig) (*LocalFileTransferHandler, error) {
	if len(config.Token) < 32 || config.MachineID == "" || config.Service == nil || config.ResolveRecipient == nil || config.EligibleDestinations == nil {
		return nil, ErrInvalidConfiguration
	}
	return &LocalFileTransferHandler{config: config}, nil
}

func (h *LocalFileTransferHandler) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	if !h.authorized(request) {
		writeHTTPError(writer, request.Header.Get(HeaderRequestID), "not_found", http.StatusNotFound, false)
		return
	}
	relative := strings.TrimPrefix(path.Clean(request.URL.Path), "/v1/local-file-transfers")
	if relative == "." || relative == "" || relative == "/" {
		h.create(writer, request)
		return
	}
	parts := strings.Split(strings.Trim(relative, "/"), "/")
	if len(parts) == 1 && parts[0] == "destinations" {
		h.destinations(writer, request)
		return
	}
	if len(parts) == 1 {
		h.status(writer, request, parts[0])
		return
	}
	if len(parts) == 2 && parts[1] == "content" {
		h.content(writer, request, parts[0])
		return
	}
	if len(parts) == 2 && parts[1] == "complete" {
		h.complete(writer, request, parts[0])
		return
	}
	writeHTTPError(writer, request.Header.Get(HeaderRequestID), "not_found", http.StatusNotFound, false)
}

func (h *LocalFileTransferHandler) authorized(request *http.Request) bool {
	values := request.Header.Values("Authorization")
	if len(values) != 1 || !strings.HasPrefix(values[0], "Bearer ") {
		return false
	}
	token := strings.TrimPrefix(values[0], "Bearer ")
	return len(token) == len(h.config.Token) && subtle.ConstantTimeCompare([]byte(token), []byte(h.config.Token)) == 1
}

func (h *LocalFileTransferHandler) create(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost || request.URL.RawQuery != "" {
		methodNotAllowed(writer, http.MethodPost)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, 2<<20))
	if err != nil {
		writeHTTPError(writer, request.Header.Get(HeaderRequestID), "invalid_request", http.StatusBadRequest, false)
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var input localFileTransferCreate
	if decoder.Decode(&input) != nil || decoder.Decode(&struct{}{}) != io.EOF || input.BatchID == "" || input.SessionID == "" || input.DestinationMachineID == "" || input.InitiatingUserID == "" || !input.ExpiresAt.After(serverclock.Now().UTC()) || input.ExpiresAt.Nanosecond() != 0 {
		writeHTTPError(writer, request.Header.Get(HeaderRequestID), "invalid_request", http.StatusBadRequest, false)
		return
	}
	h.createNative(writer, request, input)
}

func (h *LocalFileTransferHandler) createNative(writer http.ResponseWriter, request *http.Request, input localFileTransferCreate) {
	clientID, err := h.config.ResolveRecipient(input.SessionID, input.DestinationMachineID)
	if err != nil {
		if errors.Is(err, filetransfer.ErrNoActiveWriter) {
			writeHTTPError(writer, request.Header.Get(HeaderRequestID), "recipient_unavailable", http.StatusConflict, true)
			return
		}
		writeFileTransferError(request.Context(), "peer_authority", writer, request.Header.Get(HeaderRequestID), err)
		return
	}
	if clientID == "" {
		writeHTTPError(writer, request.Header.Get(HeaderRequestID), "recipient_unavailable", http.StatusConflict, true)
		return
	}
	if existing, found, matches, recoverErr := h.recover(request, input, clientID); recoverErr != nil {
		writeFileTransferError(request.Context(), "command", writer, request.Header.Get(HeaderRequestID), recoverErr)
		return
	} else if found {
		if !matches {
			writeHTTPError(writer, request.Header.Get(HeaderRequestID), "idempotency_conflict", http.StatusConflict, false)
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"batch_id": input.BatchID, "transfers": existing})
		return
	}
	created, err := h.config.Service.Create(request.Context(), filetransfer.CreateRequest{BatchID: input.BatchID, SourceMachineID: h.config.MachineID, DestinationMachineID: input.DestinationMachineID, InitiatingUserID: input.InitiatingUserID, SessionID: input.SessionID, DeliveryClientID: clientID, Files: input.Files})
	if err != nil {
		writeFileTransferError(request.Context(), "command", writer, request.Header.Get(HeaderRequestID), err)
		return
	}
	writeJSON(writer, http.StatusCreated, map[string]any{"batch_id": input.BatchID, "transfers": created})
}

func (h *LocalFileTransferHandler) recover(request *http.Request, input localFileTransferCreate, clientID string) ([]store.FileTransfer, bool, bool, error) {
	existing, err := h.config.Service.Batch(request.Context(), input.BatchID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, false, false, nil
		}
		return nil, false, false, err
	}
	if len(existing) != len(input.Files) {
		return existing, true, false, nil
	}
	matched := make([]bool, len(existing))
	ordered := make([]store.FileTransfer, len(existing))
	for fileIndex, file := range input.Files {
		found := false
		for index, transfer := range existing {
			if !matched[index] && h.matchesNative(transfer, input, file, clientID) {
				matched[index], found, ordered[fileIndex] = true, true, transfer
				break
			}
		}
		if !found {
			return existing, true, false, nil
		}
	}
	return ordered, true, true, nil
}

func (h *LocalFileTransferHandler) matchesNative(transfer store.FileTransfer, input localFileTransferCreate, file filetransfer.File, clientID string) bool {
	return transfer.Basename == file.Basename && transfer.Size == file.Size && transfer.SHA256 == file.SHA256 && transfer.SourceMachineID == h.config.MachineID && transfer.DestinationMachineID == input.DestinationMachineID && transfer.InitiatingUserID == input.InitiatingUserID && transfer.SessionID == input.SessionID && transfer.DeliveryClientID == clientID
}

// destinations answers pb send inside a terminal session with the machines typing into it, from this host's own
// session manager: no server round trip, so it works with or without an edge. The server still authorizes the send.
// Its scope is the runtime's OS user, as the agent token's is: every session runs as that user, which can already read
// every session's environment and the token, so session_id is a selector, not a credential.
func (h *LocalFileTransferHandler) destinations(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		methodNotAllowed(writer, http.MethodGet)
		return
	}
	sessionID := request.URL.Query().Get("session_id")
	if sessionID == "" || len(sessionID) > 128 {
		writeHTTPError(writer, request.Header.Get(HeaderRequestID), "invalid_request", http.StatusBadRequest, false)
		return
	}
	machineIDs, err := h.config.EligibleDestinations(sessionID)
	if errors.Is(err, session.ErrSessionUnknown) {
		writeHTTPError(writer, request.Header.Get(HeaderRequestID), "not_found", http.StatusNotFound, false)
		return
	}
	if err != nil {
		writeFileTransferError(request.Context(), "command", writer, request.Header.Get(HeaderRequestID), err)
		return
	}
	writeJSON(writer, http.StatusOK, struct {
		MachineIDs []string `json:"machine_ids"`
	}{machineIDs})
}

func (h *LocalFileTransferHandler) status(writer http.ResponseWriter, request *http.Request, id string) {
	if request.Method == http.MethodDelete {
		h.cancel(writer, request, id)
		return
	}
	if request.Method != http.MethodGet {
		methodNotAllowed(writer, http.MethodGet)
		return
	}
	transfer, ok := h.owned(writer, request, id)
	if !ok {
		return
	}
	writeJSON(writer, http.StatusOK, transfer)
}

func (h *LocalFileTransferHandler) content(writer http.ResponseWriter, request *http.Request, id string) {
	if request.Method != http.MethodPatch || request.Header.Get("Content-Type") != "application/offset+octet-stream" {
		methodNotAllowed(writer, http.MethodPatch)
		return
	}
	if _, ok := h.owned(writer, request, id); !ok {
		return
	}
	offset, err := strconv.ParseInt(request.Header.Get(HeaderUploadOffset), 10, 64)
	if err != nil {
		writeHTTPError(writer, request.Header.Get(HeaderRequestID), "invalid_request", http.StatusBadRequest, false)
		return
	}
	updated, err := h.config.Service.Append(request.Context(), id, offset, request.Body)
	if err != nil {
		writeFileTransferError(request.Context(), "delivery", writer, request.Header.Get(HeaderRequestID), err)
		return
	}
	writer.Header().Set(HeaderUploadOffset, strconv.FormatInt(updated.CommittedOffset, 10))
	writer.WriteHeader(http.StatusNoContent)
}

func (h *LocalFileTransferHandler) complete(writer http.ResponseWriter, request *http.Request, id string) {
	if request.Method != http.MethodPost {
		methodNotAllowed(writer, http.MethodPost)
		return
	}
	if _, ok := h.owned(writer, request, id); !ok {
		return
	}
	completed, err := h.config.Service.Complete(request.Context(), id)
	if err != nil {
		writeFileTransferError(request.Context(), "delivery", writer, request.Header.Get(HeaderRequestID), err)
		return
	}
	if completed.State != "pending" && completed.State != "delivered" {
		writeHTTPError(writer, request.Header.Get(HeaderRequestID), "invalid_request", http.StatusConflict, false)
		return
	}
	writeJSON(writer, http.StatusOK, completed)
}

func (h *LocalFileTransferHandler) owns(sourceMachineID string) bool {
	return sourceMachineID == h.config.MachineID
}

func (h *LocalFileTransferHandler) owned(writer http.ResponseWriter, request *http.Request, id string) (store.FileTransfer, bool) {
	transfer, err := h.config.Service.Get(request.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeHTTPError(writer, request.Header.Get(HeaderRequestID), "not_found", http.StatusNotFound, false)
		} else {
			writeFileTransferError(request.Context(), "peer_authority", writer, request.Header.Get(HeaderRequestID), err)
		}
		return store.FileTransfer{}, false
	}
	if !h.owns(transfer.SourceMachineID) {
		writeHTTPError(writer, request.Header.Get(HeaderRequestID), "not_found", http.StatusNotFound, false)
		return store.FileTransfer{}, false
	}
	return transfer, true
}

func (h *LocalFileTransferHandler) cancel(writer http.ResponseWriter, request *http.Request, id string) {
	if _, ok := h.owned(writer, request, id); !ok {
		return
	}
	if err := h.config.Service.Cancel(request.Context(), id); err != nil {
		writeFileTransferError(request.Context(), "delivery", writer, request.Header.Get(HeaderRequestID), err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}
