package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"

	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/remotepath"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

type TransferDestinationDefault struct {
	Configured bool         `json:"configured"`
	Machine    *UserMachine `json:"machine"`
}

func (c *Client) TransferDestinationDefault(ctx context.Context) (TransferDestinationDefault, error) {
	var out TransferDestinationDefault
	err := c.do(ctx, http.MethodGet, "/v1/transfer-destination-default", nil, &out)
	return out, err
}

func (c *Client) SetTransferDestinationDefault(ctx context.Context, machineID string) (TransferDestinationDefault, error) {
	var out TransferDestinationDefault
	err := c.do(ctx, http.MethodPut, "/v1/transfer-destination-default", map[string]string{"machine_id": machineID}, &out)
	return out, err
}

func (c *Client) ClearTransferDestinationDefault(ctx context.Context) error {
	return c.do(ctx, http.MethodDelete, "/v1/transfer-destination-default", nil, nil)
}

func (c *Client) TerminalSessionTransferDestination(ctx context.Context, sessionID string) (TransferDestinationDefault, error) {
	var out TransferDestinationDefault
	err := c.do(ctx, http.MethodGet, "/v1/terminal-sessions/"+url.PathEscape(sessionID)+"/transfer-destination", nil, &out)
	return out, err
}

func (c *Client) SetTerminalSessionTransferDestination(ctx context.Context, sessionID, machineID string) (TransferDestinationDefault, error) {
	var out TransferDestinationDefault
	err := c.do(ctx, http.MethodPut, "/v1/terminal-sessions/"+url.PathEscape(sessionID)+"/transfer-destination", map[string]string{"machine_id": machineID}, &out)
	return out, err
}

func (c *Client) ClearTerminalSessionTransferDestination(ctx context.Context, sessionID string) error {
	return c.do(ctx, http.MethodDelete, "/v1/terminal-sessions/"+url.PathEscape(sessionID)+"/transfer-destination", nil, nil)
}

// TerminalSession is a machine's session. Its title, folders, program, size and attached count come from the machine
// (Describe); the server does not know them.
type TerminalSession struct {
	Title             string `json:"title"`
	CurrentDirectory  string `json:"current_directory,omitempty"`
	ForegroundProcess string `json:"foreground_process,omitempty"`
	// Status is what its program says about its work; absent when it says nothing.
	Status         *terminaldetails.Status `json:"status,omitempty"`
	StartedIn      string                  `json:"started_in"`
	Machine        string                  `json:"machine"`
	ID             string                  `json:"id"`
	Name           string                  `json:"name"`
	Named          bool                    `json:"named"` // a person chose Name
	IsDefault      bool                    `json:"is_default"`
	State          string                  `json:"state"`
	AttachedCount  *int                    `json:"attached_count"`
	Columns        *int                    `json:"columns,omitempty"`
	Rows           *int                    `json:"rows,omitempty"`
	LastActiveAt   *time.Time              `json:"last_active_at"`
	CreatedAt      time.Time               `json:"created_at"`
	UpdatedAt      time.Time               `json:"updated_at"`
	EvictedSession *TerminalSession        `json:"evicted_session,omitempty"`
}

// AuthMaterial is short-lived auth material scoped by paperboat-server for a
// specific connect descriptor. The protocol contract defines the exact token format.
type AuthMaterial = terminalprotocol.Auth

const ConnectionSchemaV1 = terminalprotocol.DescriptorSchemaV1

// Environment identifies the enrolled machine behind a terminal descriptor.
type Environment = terminalprotocol.Environment

// Terminal is the CLI-safe Paperboat WebSocket attach descriptor from
// cli-connect. It carries client-safe Paperboat route URLs, not raw VM
// addresses or SSH credentials.
type Terminal = terminalprotocol.Terminal

type FileTransferPolicy = terminalprotocol.FileTransferPolicy

const AutomaticTransferLimit = terminalprotocol.AutomaticTransferLimit

type FileTransfer = terminalprotocol.FileTransfer

// ConnectionDescriptor is the cli-connect / connection-status descriptor. When
// Connectable is false the machine is not ready yet; Status/Reason explain why
// and the caller should poll ConnectionReadiness.
type ConnectionDescriptor = terminalprotocol.Descriptor

type ExecDescriptor = terminalprotocol.Operation

type SSHDescriptor = ExecDescriptor

// NormalizeConnectionDescriptor checks the descriptor's schema and the parts the client acts on: the environment kind,
// the terminal protocol, and a well-formed file-transfer endpoint (trimmed of a trailing slash).
func NormalizeConnectionDescriptor(r *ConnectionDescriptor) error {
	if r.Schema != ConnectionSchemaV1 {
		return errors.New("paperboat-server returned an unsupported connection descriptor schema")
	}
	if r.Environment.ID == "" {
		return nil
	}
	if r.Environment.Kind != terminalprotocol.EnvironmentMachine {
		return errors.New("paperboat-server returned an invalid environment kind")
	}
	if r.Terminal != nil && r.Terminal.Protocol != terminalprotocol.TerminalSubprotocol {
		return errors.New("invalid canonical terminal protocol")
	}
	if r.FileTransfer != nil {
		u, err := url.Parse(r.FileTransfer.Endpoint)
		if err != nil || u.Scheme == "" || u.Host == "" || strings.TrimRight(u.Path, "/") == "" {
			return errors.New("invalid canonical file transfer endpoint")
		}
		r.FileTransfer.Endpoint = strings.TrimRight(r.FileTransfer.Endpoint, "/")
	}
	return nil
}

// UserMachineConnectionDescriptor obtains the default terminal session's short-lived
// Paperboat descriptor. It deliberately does not accept a client-supplied
// route or connector credential.
func (c *Client) UserMachineConnectionDescriptor(ctx context.Context, machineID string) (ConnectionDescriptor, error) {
	return c.UserMachineConnectionDescriptorForSession(ctx, machineID, "")
}

// UserMachineConnectionDescriptorWithSessionCreate creates a durable terminal
// session and issues the connection descriptor in one round trip. The
// idempotency key makes retried requests resolve the same durable session. clientStarts says this client starts the
// shell itself, in a folder the server is not told.
func (c *Client) UserMachineConnectionDescriptorWithSessionCreate(ctx context.Context, machineID, name, idempotencyKey string, clientStarts bool) (ConnectionDescriptor, TerminalSession, error) {
	if strings.TrimSpace(machineID) == "" || strings.TrimSpace(idempotencyKey) == "" || c.sourceMachineID == "" {
		return ConnectionDescriptor{}, TerminalSession{}, errors.New("machine identity and idempotency key are required")
	}
	var out struct {
		Descriptor      ConnectionDescriptor `json:"descriptor"`
		TerminalSession TerminalSession      `json:"terminal_session"`
	}
	create := map[string]any{"name": name, "idempotency_key": idempotencyKey, "client_starts": clientStarts}
	// A busy 503 is asked again: the idempotency key resolves a repeat to the same session.
	err := c.doIssuance(ctx, http.MethodPost, "/v1/machines/"+url.PathEscape(machineID)+"/connection-descriptor", map[string]any{
		"source_machine_id": c.sourceMachineID,
		"create_session":    create,
	}, &out, false)
	if err == nil {
		err = NormalizeConnectionDescriptor(&out.Descriptor)
	}
	if err == nil && out.TerminalSession.ID == "" {
		err = errors.New("server did not return the created terminal session")
	}
	return out.Descriptor, out.TerminalSession, err
}

// UserMachineConnectionDescriptorForSession connects a durable terminal session belonging
// to an enrolled machine.
func (c *Client) UserMachineConnectionDescriptorForSession(ctx context.Context, machineID, terminalSessionID string) (ConnectionDescriptor, error) {
	var out ConnectionDescriptor
	var values map[string]string
	if c.sourceMachineID != "" {
		values = map[string]string{"source_machine_id": c.sourceMachineID}
	}
	if terminalSessionID != "" {
		if values == nil {
			values = make(map[string]string)
		}
		values["terminal_session_id"] = terminalSessionID
	}
	var body any
	if values != nil {
		body = values
	}
	// A busy 503 is asked again: a repeat only issues the connection again.
	err := c.doIssuance(ctx, http.MethodPost, "/v1/machines/"+url.PathEscape(machineID)+"/connection-descriptor", body, &out, false)
	if err == nil {
		err = NormalizeConnectionDescriptor(&out)
	}
	return out, err
}

func (c *Client) MachineExecDescriptor(ctx context.Context, machineID, operationID string) (ExecDescriptor, error) {
	return c.machineOperationDescriptor(ctx, "exec-descriptor", "exec:operate", "exec", machineID, operationID)
}

// MachineSSHDescriptor is a managed SSH operation credential, for a session the server authorizes per operation (an
// API token or recipe sign-in): hosts hold no standing SSH rule for it.
func (c *Client) MachineSSHDescriptor(ctx context.Context, machineID, operationID string) (SSHDescriptor, error) {
	return c.machineOperationDescriptor(ctx, "ssh-descriptor", "ssh:operate", "ssh", machineID, operationID)
}

func (c *Client) machineOperationDescriptor(ctx context.Context, route, scope, kind, machineID, operationID string) (ExecDescriptor, error) {
	if strings.TrimSpace(machineID) == "" || len(operationID) < 8 || len(operationID) > 128 || c.sourceMachineID == "" {
		return ExecDescriptor{}, errors.New("machine, source machine, and operation IDs are required")
	}
	var out ExecDescriptor
	err := c.doIssuance(ctx, http.MethodPost, "/v1/machines/"+url.PathEscape(machineID)+"/"+route, operationDescriptorRequest{SourceMachineID: c.sourceMachineID, OperationID: operationID}, &out, false)
	if err == nil {
		err = validateOperationDescriptor(out, machineID, operationID, scope, kind)
	}
	return out, err
}

// operationDescriptorRequest asks for an exec or SSH descriptor. The operation runs over the native peer connection,
// direct or relayed, so the descriptor names no address and needs no edge.
type operationDescriptorRequest struct {
	SourceMachineID string `json:"source_machine_id"`
	OperationID     string `json:"operation_id"`
}

func validateOperationDescriptor(out ExecDescriptor, machineID, operationID, expectedScope, operationKind string) error {
	if out.OperationID != operationID || out.Environment.ID == "" || out.Environment.Kind != "machine" || out.Environment.ResourceID != machineID || out.Environment.State != "ready" || !remotepath.Absolute(out.Environment.Root) ||
		out.Auth.Method != "bearer" || out.Auth.Token == "" || len(out.Auth.Scopes) != 1 || out.Auth.Scopes[0] != expectedScope || out.ExpiresAt.IsZero() || out.Auth.ExpiresAt.IsZero() || !out.ExpiresAt.Equal(out.Auth.ExpiresAt) {
		return fmt.Errorf("invalid %s descriptor", operationKind)
	}
	return nil
}

func (c *Client) MachineFileTransferDescriptor(ctx context.Context, destinationMachineID, sourceMachineID, sessionID string) (FileTransfer, error) {
	return c.MachineFileTransferDescriptorForRequest(ctx, destinationMachineID, sourceMachineID, sessionID, "", "", TransferDeclaration{})
}

// TransferDeclaration is what a send declares for its credential: the mode and the batch total in
// bytes. The server signs an automatic credential with max_bytes = Bytes. Zero declares nothing.
type TransferDeclaration struct {
	Mode  string
	Bytes int64
}

func (c *Client) MachineFileTransferDescriptorForRequest(ctx context.Context, destinationMachineID, sourceMachineID, sessionID, requestID, manifestDigest string, declared TransferDeclaration) (FileTransfer, error) {
	if strings.TrimSpace(destinationMachineID) == "" || strings.TrimSpace(sourceMachineID) == "" {
		return FileTransfer{}, errors.New("source and destination machine IDs are required")
	}
	var out FileTransfer
	body := map[string]any{
		"source_machine_id": sourceMachineID,
		"session_id":        sessionID,
	}
	if requestID != "" || manifestDigest != "" {
		body["request_id"], body["manifest_digest"] = requestID, manifestDigest
	}
	if declared.Mode != "" {
		body["transfer_mode"], body["declared_bytes"] = declared.Mode, declared.Bytes
	}
	err := c.do(ctx, http.MethodPost, "/v1/machines/"+url.PathEscape(destinationMachineID)+"/file-transfer-descriptor", body, &out)
	return out, err
}

// ReleaseFileTransferSessions ends a send's credentials after its streams close.
func (c *Client) ReleaseFileTransferSessions(ctx context.Context, ids []string) error {
	for batch := range slices.Chunk(ids, 64) {
		if err := c.do(ctx, http.MethodPost, "/v1/file-transfer-sessions/release", map[string][]string{"access_session_ids": batch}, nil); err != nil {
			return err
		}
	}
	return nil
}

// ReleaseOperationAccess ends the credentials issued to this client for a completed operation.
func (c *Client) ReleaseOperationAccess(ctx context.Context, machineID, operationID, capability string) error {
	return c.do(ctx, http.MethodPost, "/v1/operation-access-sessions/release", map[string]string{
		"machine_id": machineID, "operation_id": operationID, "capability": capability,
	}, nil)
}

// UserMachineConnectionReadiness polls readiness without minting a fresh
// descriptor. Reconnects re-run UserMachineConnectionDescriptor after this reports
// ready, matching the machine connection flow.
func (c *Client) UserMachineConnectionReadiness(ctx context.Context, machineID string) (ConnectionDescriptor, error) {
	return c.UserMachineConnectionReadinessForSession(ctx, machineID, "")
}

// UserMachineConnectionReadinessForSession preserves the selected terminal
// session through readiness polling.
func (c *Client) UserMachineConnectionReadinessForSession(ctx context.Context, machineID, terminalSessionID string) (ConnectionDescriptor, error) {
	var out ConnectionDescriptor
	path := "/v1/machines/" + url.PathEscape(machineID) + "/connection-readiness"
	if terminalSessionID != "" {
		path += "?terminal_session_id=" + url.QueryEscape(terminalSessionID)
	}
	err := c.do(ctx, http.MethodGet, path, nil, &out)
	if err == nil {
		err = NormalizeConnectionDescriptor(&out)
	}
	return out, err
}

// ListUserMachineTerminalSessions lists the durable Paperboat sessions
// for a machine. Session records remain server-owned, so the CLI
// never discovers local paths or connector state through this endpoint.
func (c *Client) ListUserMachineTerminalSessions(ctx context.Context, machineID string) ([]TerminalSession, error) {
	return c.ListUserMachineTerminalSessionsFiltered(ctx, machineID, nil)
}

// ListUserMachineTerminalSessionsPage reads at most maxItems sessions and the server's total (PQ-04).
func (c *Client) ListUserMachineTerminalSessionsPage(ctx context.Context, machineID string, filters url.Values, maxItems int) ([]TerminalSession, int, error) {
	return clientapi.CollectOffsetInventoryPage[TerminalSession](ctx, c.retryingInventoryRequest(), "/v1/machines/"+url.PathEscape(machineID)+"/terminal-sessions", filters, maxItems)
}

func (c *Client) ListUserMachineTerminalSessionsFiltered(ctx context.Context, machineID string, filters url.Values) ([]TerminalSession, error) {
	return clientapi.CollectOffsetInventory[TerminalSession](ctx, c.retryingInventoryRequest(), "/v1/machines/"+url.PathEscape(machineID)+"/terminal-sessions", filters)
}

func (c *Client) CreateUserMachineTerminalSession(ctx context.Context, machineID, name, idempotencyKey string) (TerminalSession, error) {
	var out TerminalSession
	body := map[string]string{}
	if name != "" {
		body["name"] = name
	}
	path := "/v1/machines/" + url.PathEscape(machineID) + "/terminal-sessions"
	return out, c.doWithHeaders(ctx, http.MethodPost, path, body, &out, http.Header{"Idempotency-Key": []string{idempotencyKey}})
}

// AdoptOfflineTerminalSession registers a session the machine started while Paperboat could not be reached
// (terminal_offline_*) once the machine is online; it is then listed like every other session.
func (c *Client) AdoptOfflineTerminalSession(ctx context.Context, machineID, sessionID string) (TerminalSession, error) {
	var out TerminalSession
	path := "/v1/machines/" + url.PathEscape(machineID) + "/terminal-sessions/" + url.PathEscape(sessionID) + "/adopt"
	err := c.do(ctx, http.MethodPost, path, nil, &out)
	return out, err
}

func (c *Client) RenameUserMachineTerminalSession(ctx context.Context, machineID, sessionID, name string) (TerminalSession, error) {
	var out TerminalSession
	path := "/v1/machines/" + url.PathEscape(machineID) + "/terminal-sessions/" + url.PathEscape(sessionID)
	err := c.do(ctx, http.MethodPatch, path, map[string]string{"name": name}, &out)
	return out, err
}

type TerminalSessionCloseResult struct {
	OperationState string `json:"operation_state"`
}

func (c *Client) CloseUserMachineTerminalSession(ctx context.Context, machineID, sessionID string) (TerminalSessionCloseResult, error) {
	var out TerminalSessionCloseResult
	path := "/v1/machines/" + url.PathEscape(machineID) + "/terminal-sessions/" + url.PathEscape(sessionID) + "/close"
	if err := c.do(ctx, http.MethodPost, path, nil, &out); err != nil {
		return out, err
	}
	if out.OperationState != "pending" && out.OperationState != "applied" {
		return out, &ResponseDecodeError{Err: errors.New("invalid terminal close operation state")}
	}
	return out, nil
}

func (c *Client) DeleteUserMachineTerminalSession(ctx context.Context, machineID, sessionID string) error {
	path := "/v1/machines/" + url.PathEscape(machineID) + "/terminal-sessions/" + url.PathEscape(sessionID)
	return c.do(ctx, http.MethodDelete, path, nil, &struct{}{})
}

// FileTransferMode is the account's default transfer mode, "automatic" or "unlimited" (GET /v1/me/preferences).
func (c *Client) FileTransferMode(ctx context.Context) (string, error) {
	var out struct {
		FileTransferMode string `json:"file_transfer_mode"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/me/preferences", nil, &out); err != nil {
		return "", err
	}
	if out.FileTransferMode != "automatic" && out.FileTransferMode != "unlimited" {
		return "", errors.New("server returned an unknown file transfer mode")
	}
	return out.FileTransferMode, nil
}

// TerminalTheme is the account's default terminal theme: a theme's id or "automatic" (GET /v1/me/preferences).
func (c *Client) TerminalTheme(ctx context.Context) (string, error) {
	var out struct {
		TerminalTheme string `json:"terminal_theme"`
	}
	err := c.do(ctx, http.MethodGet, "/v1/me/preferences", nil, &out)
	return out.TerminalTheme, err
}

// SetHideEmail changes only whether the console and the phone app hide the account's email (PATCH /v1/me/preferences).
func (c *Client) SetHideEmail(ctx context.Context, on bool) error {
	return c.do(ctx, http.MethodPatch, "/v1/me/preferences", map[string]bool{"hide_email": on}, &struct{}{})
}

// SetTerminalTheme changes only the account's default terminal theme (PATCH /v1/me/preferences).
func (c *Client) SetTerminalTheme(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPatch, "/v1/me/preferences", map[string]string{"terminal_theme": id}, &struct{}{})
}
