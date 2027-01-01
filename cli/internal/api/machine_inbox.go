package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// A machine's Inbox as the app reads it: the server signs a native stream to the machine and one single-use credential
// per operation; the app sends each request to the machine itself, directly or relayed, never through an edge (the
// console reads it through the server). Everything the server and the machine send is checked, ids and names included.
const (
	MaxMachineInboxItems       = 200     // the machine's newest-first page
	MaxMachineInboxDownload    = 2 << 30 // the most the app downloads from an Inbox
	MaxMachineInboxBatch       = 20      // credentials one call signs: few enough to use before they expire (90 s)
	machineInboxListBytes      = 1 << 20
	maxMachineInboxFolderItems = 1000 // one level of a folder in it
	machineInboxNameBytes      = 1024
)

var machineInboxFileID = lazyre.New(`^[0-9a-f]{16}$`)

// machineInboxMachineID is a machine id as the server gives it; it becomes the request's host name.
var machineInboxMachineID = lazyre.New(`^[A-Za-z0-9_-]{1,128}$`)

// ErrMachineInboxInvalid is returned when the server's or the machine's answer about an Inbox broke the contract.
var ErrMachineInboxInvalid = errors.New("the Inbox answer is not valid")

// ErrMachineInboxRefused is returned when the machine did not accept the operation's credential (it ran out, or was already used).
// A new request gets a new one.
var ErrMachineInboxRefused = errors.New("the machine refused the Inbox credential")

// ErrMachineInboxTooLarge is returned when a download declared more than MaxMachineInboxDownload bytes.
var ErrMachineInboxTooLarge = fmt.Errorf("%w: the file is over the download limit", ErrMachineInboxInvalid)

// ValidMachineInboxFileID reports whether id has the form the server gives Inbox files.
func ValidMachineInboxFileID(id string) bool { return machineInboxFileID.MatchString(id) }

// MachineInboxFile is a file or folder in a machine's Inbox; Items is what a folder holds itself, counted up to 1000.
type MachineInboxFile struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Size       int64     `json:"size"`
	ReceivedAt time.Time `json:"received_at"`
	Folder     bool      `json:"folder"`
	Items      int       `json:"items"`
	// Who sent it, when the machine knows.
	SenderName    string `json:"sender_name"`
	SenderMachine string `json:"sender_machine"`
}

func machineInboxPath(machineID string) string {
	return "/v1/machines/" + url.PathEscape(machineID) + "/inbox"
}

// MachineInboxCredential is one single-use Inbox operation on one machine (and one file or folder, except a listing).
type MachineInboxCredential struct {
	FileID      string    `json:"file_id"`
	OperationID string    `json:"operation_id"`
	Token       string    `json:"token"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// MachineInboxAccess is a native stream grant on the machine and the operations to send over it.
type MachineInboxAccess struct {
	Stream      AppDeliveryGrant         `json:"stream"`
	Credentials []MachineInboxCredential `json:"credentials"`
}

// MachineInboxNative is POST /v1/machines/{id}/inbox/native: operation "list" with no files, or "read", "delete" or
// "send" with up to MaxMachineInboxBatch files. Credentials come back in the order of fileIDs.
func (c *Client) MachineInboxNative(ctx context.Context, machineID, operation string, fileIDs []string) (MachineInboxAccess, error) {
	want := fileIDs
	if operation == "list" {
		want = []string{""}
	}
	if operation != "list" && operation != "read" && operation != "delete" && operation != "send" || operation == "list" && len(fileIDs) != 0 || len(want) == 0 || len(want) > MaxMachineInboxBatch {
		return MachineInboxAccess{}, fmt.Errorf("name list, or read, delete or send with 1 to %d files", MaxMachineInboxBatch)
	}
	if !machineInboxMachineID.MatchString(machineID) {
		return MachineInboxAccess{}, fmt.Errorf("%w: machine id", ErrMachineInboxInvalid)
	}
	body := map[string]any{"operation": operation}
	if operation != "list" {
		for _, id := range fileIDs {
			if !ValidMachineInboxFileID(id) {
				return MachineInboxAccess{}, fmt.Errorf("%w: file id", ErrMachineInboxInvalid)
			}
		}
		body["file_ids"] = fileIDs
	}
	var out MachineInboxAccess
	if err := c.do(ctx, http.MethodPost, machineInboxPath(machineID)+"/native", body, &out); err != nil {
		return MachineInboxAccess{}, err
	}
	stream := out.Stream.Descriptor
	if out.Stream.DeliveryID == "" || out.Stream.EnvironmentID == "" || stream.SourceMachineID != machineID || stream.Auth.Method != "bearer" || stream.Auth.Token == "" || len(out.Credentials) != len(want) {
		return MachineInboxAccess{}, fmt.Errorf("%w: the stream grant or the credentials do not match the request", ErrMachineInboxInvalid)
	}
	for i, credential := range out.Credentials {
		if credential.FileID != want[i] || credential.Token == "" || len(credential.OperationID) < 8 || len(credential.OperationID) > 128 || strings.ContainsAny(credential.OperationID, " \t\r\n") {
			return MachineInboxAccess{}, fmt.Errorf("%w: a credential does not match its file", ErrMachineInboxInvalid)
		}
	}
	return out, nil
}

// machineInboxCall sends one Inbox operation to the machine's own Inbox routes over h, the native stream to it. A
// refusal comes back as an *APIError with the machine's code.
func machineInboxCall(ctx context.Context, h *http.Client, method, machineID string, credential MachineInboxCredential, query url.Values, extra http.Header, body io.Reader) (*http.Response, error) {
	if !machineInboxMachineID.MatchString(machineID) {
		return nil, fmt.Errorf("%w: machine id", ErrMachineInboxInvalid)
	}
	path := "/v1/inbox-files"
	if credential.FileID != "" {
		path += "/" + credential.FileID
	}
	target := "https://" + machineID + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	for name, values := range extra {
		req.Header[name] = values
	}
	req.Header.Set("Authorization", "Bearer "+credential.Token)
	req.Header.Set("X-Paperboat-Operation-Id", credential.OperationID)
	resp, err := h.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call %s %s on the machine: %w", method, path, err)
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close()
	var refusal struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&refusal)
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("%w (HTTP %d %s)", ErrMachineInboxRefused, resp.StatusCode, refusal.Error.Code)
	}
	return nil, &APIError{Status: resp.StatusCode, Code: refusal.Error.Code, Message: "the machine refused the Inbox request"}
}

// MachineInbox lists the newest files in a machine's Inbox and its total.
func MachineInbox(ctx context.Context, h *http.Client, machineID string, credential MachineInboxCredential) ([]MachineInboxFile, int, error) {
	files, total, _, err := machineInboxListing(ctx, h, machineID, credential, nil, MaxMachineInboxItems)
	return files, total, err
}

// MachineInboxFolder lists one level of the folder credential names, at any depth of the Inbox. leftOut says the folder
// holds links, which are not listed.
func MachineInboxFolder(ctx context.Context, h *http.Client, machineID string, credential MachineInboxCredential) (files []MachineInboxFile, total int, leftOut bool, err error) {
	if !ValidMachineInboxFileID(credential.FileID) {
		return nil, 0, false, fmt.Errorf("%w: file id", ErrMachineInboxInvalid)
	}
	return machineInboxListing(ctx, h, machineID, credential, url.Values{"folder": {""}}, maxMachineInboxFolderItems)
}

func machineInboxListing(ctx context.Context, h *http.Client, machineID string, credential MachineInboxCredential, query url.Values, most int) ([]MachineInboxFile, int, bool, error) {
	resp, err := machineInboxCall(ctx, h, http.MethodGet, machineID, credential, query, nil, nil)
	if err != nil {
		return nil, 0, false, err
	}
	defer resp.Body.Close()
	var out struct {
		Total   *int                `json:"total"`
		Items   *[]MachineInboxFile `json:"items"`
		LeftOut bool                `json:"left_out"`
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, machineInboxListBytes+1))
	if err != nil {
		return nil, 0, false, fmt.Errorf("read the machine's Inbox list: %w", err)
	}
	if len(body) > machineInboxListBytes || json.Unmarshal(body, &out) != nil || out.Total == nil || out.Items == nil || len(*out.Items) > most || *out.Total < len(*out.Items) {
		return nil, 0, false, fmt.Errorf("%w: missing or inconsistent total and items", ErrMachineInboxInvalid)
	}
	seen := map[string]bool{}
	for _, f := range *out.Items {
		if !ValidMachineInboxFileID(f.ID) || seen[f.ID] || f.Name == "" || len(f.Name) > machineInboxNameBytes || !utf8.ValidString(f.Name) || len(f.SenderName) > machineInboxNameBytes || len(f.SenderMachine) > machineInboxNameBytes || f.Size < 0 || f.Items < 0 || f.ReceivedAt.IsZero() {
			return nil, 0, false, fmt.Errorf("%w: a file has an invalid id, name, size or time", ErrMachineInboxInvalid)
		}
		seen[f.ID] = true
	}
	return *out.Items, *out.Total, out.LeftOut, nil
}

// MachineInboxDownload is an open Inbox file. Body starts at Offset of the file's Size bytes (0 unless a resume was
// accepted); ETag names the version of the file being read, to resume it later.
type MachineInboxDownload struct {
	Body         io.ReadCloser
	Size, Offset int64
	ETag         string
}

// MachineInboxContent opens a file's bytes, or the rest of them from resume when etag still names the file the caller
// started on (Range with If-Range). A machine that sends the whole file instead (the file changed, or it serves no
// ranges) gives Offset 0: the caller starts over. The caller reads at most Size-Offset bytes (the declared length,
// never over MaxMachineInboxDownload) and closes Body. The stream has no overall timeout: the caller bounds it.
func MachineInboxContent(ctx context.Context, h *http.Client, machineID string, credential MachineInboxCredential, resume int64, etag string) (MachineInboxDownload, error) {
	if !ValidMachineInboxFileID(credential.FileID) {
		return MachineInboxDownload{}, fmt.Errorf("%w: file id", ErrMachineInboxInvalid)
	}
	var extra http.Header
	if resume > 0 && etag != "" {
		extra = http.Header{"Range": {fmt.Sprintf("bytes=%d-", resume)}, "If-Range": {etag}}
	}
	resp, err := machineInboxCall(ctx, h, http.MethodGet, machineID, credential, nil, extra, nil)
	if err != nil {
		return MachineInboxDownload{}, err
	}
	out := MachineInboxDownload{Body: resp.Body, Size: resp.ContentLength, ETag: resp.Header.Get("ETag")}
	switch {
	case resp.StatusCode == http.StatusOK && resp.ContentLength >= 0:
	case resp.StatusCode == http.StatusPartialContent && extra != nil && resp.ContentLength >= 0:
		var first, last, total int64
		if n, _ := fmt.Sscanf(resp.Header.Get("Content-Range"), "bytes %d-%d/%d", &first, &last, &total); n != 3 || first != resume || last != total-1 || total-resume != resp.ContentLength {
			resp.Body.Close()
			return MachineInboxDownload{}, fmt.Errorf("%w: the resumed download names another range", ErrMachineInboxInvalid)
		}
		out.Size, out.Offset = total, resume
	default:
		resp.Body.Close()
		return MachineInboxDownload{}, fmt.Errorf("%w: the download has no length", ErrMachineInboxInvalid)
	}
	if out.Size > MaxMachineInboxDownload {
		resp.Body.Close()
		return MachineInboxDownload{}, ErrMachineInboxTooLarge
	}
	return out, nil
}

// DeleteMachineInboxFile removes one file; the credential is the operation, so a repeat needs a new one.
func DeleteMachineInboxFile(ctx context.Context, h *http.Client, machineID string, credential MachineInboxCredential) error {
	if !ValidMachineInboxFileID(credential.FileID) {
		return fmt.Errorf("%w: file id", ErrMachineInboxInvalid)
	}
	resp, err := machineInboxCall(ctx, h, http.MethodDelete, machineID, credential, nil, nil, nil)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	return resp.Body.Close()
}

// SendMachineInboxFile has the machine send the file or folder credential names itself, as pb send there; it goes on when the
// app is gone. ask is machinechannel.ActionInboxSend's.
func SendMachineInboxFile(ctx context.Context, h *http.Client, machineID string, credential MachineInboxCredential, ask machinechannel.Request) (machinechannel.InboxSend, error) {
	body, err := json.Marshal(ask)
	if err != nil || !ValidMachineInboxFileID(credential.FileID) {
		return machinechannel.InboxSend{}, errors.Join(fmt.Errorf("%w: file id", ErrMachineInboxInvalid), err)
	}
	resp, err := machineInboxCall(ctx, h, http.MethodPost, machineID, credential, nil, nil, bytes.NewReader(body))
	if err != nil {
		return machinechannel.InboxSend{}, err
	}
	defer resp.Body.Close()
	var out machinechannel.InboxSend
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&out); err != nil || out.State == "" || out.Sent < 0 || out.Size < 0 {
		return machinechannel.InboxSend{}, errors.Join(fmt.Errorf("%w: the send has no state", ErrMachineInboxInvalid), err)
	}
	return out, nil
}

// ShareMachineInboxFiles makes one share link (a file temporary tunnel) for 1 to 100 files and folders of a machine's Inbox until
// expiresAt, for these people besides its owner when it is private (allowed), and returns the temporary tunnel id; the link appears on the temporary tunnel once the edge routes it (GetTunnelLease).
func (c *Client) ShareMachineInboxFiles(ctx context.Context, machineID string, fileIDs []string, accessMode string, allowed []string, expiresAt time.Time) (string, error) {
	if connectorprotocol.SharedFileIDs(strings.Join(fileIDs, ",")) == nil {
		return "", fmt.Errorf("%w: file ids", ErrMachineInboxInvalid)
	}
	var response TunnelMutation
	body := map[string]any{"file_ids": fileIDs, "access_mode": strings.ToLower(accessMode), "expires_at": expiresAt.UTC()}
	if len(allowed) > 0 {
		body["allowed_emails"] = allowed
	}
	if err := c.doRequestMeta(ctx, http.MethodPost, machineInboxPath(machineID)+"/share", body, &response, http.Header{"Idempotency-Key": {"operation_" + uuid.NewString()}}, true, nil); err != nil {
		return "", err
	}
	if response.Tunnel.Schema != "" {
		return response.Tunnel.ID, validateTunnel(response.Tunnel)
	}
	if err := validateOperation(&response.Operation, tunnelv1.Kind, response.Operation.ResourceID); err != nil {
		return "", err
	}
	return response.Operation.ResourceID, nil
}

var (
	// ErrInboxShareNotReady: the link exists, but no edge serves it yet.
	ErrInboxShareNotReady = errors.New("the share link is not ready yet")
	// ErrInboxShareEnded: the link ended before it was ready, as when its machine went offline.
	ErrInboxShareEnded = errors.New("the share link ended before it was ready")
)

const (
	inboxShareReadyWait = 30 * time.Second // the console's Share dialog shows the link once the edge routes it
	inboxShareReadyPoll = time.Second
)

// WaitInboxShare returns the link ShareMachineInboxFiles made once an edge serves it, after a bounded wait.
func (c *Client) WaitInboxShare(ctx context.Context, tunnelID string) (TunnelLease, error) {
	for deadline := time.Now().Add(inboxShareReadyWait); ; {
		lease, err := c.GetTunnelLease(ctx, tunnelID)
		if err != nil {
			return TunnelLease{}, err
		}
		if lease.Endpoint != "" && (lease.State == "ready" || lease.State == "origin_unavailable") {
			return lease, nil
		}
		if lease.EndpointState == "ended" {
			return TunnelLease{}, ErrInboxShareEnded
		}
		if time.Now().After(deadline) {
			return TunnelLease{}, ErrInboxShareNotReady
		}
		select {
		case <-ctx.Done():
			return TunnelLease{}, errors.Join(ErrInboxShareNotReady, ctx.Err())
		case <-time.After(inboxShareReadyPoll):
		}
	}
}

// SetFileTransferMode changes only the account's default transfer mode, "automatic" or "unlimited"
// (PATCH /v1/me/preferences).
func (c *Client) SetFileTransferMode(ctx context.Context, mode string) error {
	return c.do(ctx, http.MethodPatch, "/v1/me/preferences", map[string]string{"file_transfer_mode": mode}, &struct{}{})
}
