package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// A machine's Inbox as the app reads it: the server signs a native stream to the machine and one single-use credential
// per operation; the app sends each request to the machine itself, directly or relayed, never through an edge (the
// console reads it through the server). Everything the server and the machine send is checked, ids and names included.
const (
	MaxMachineInboxItems    = 200     // the machine's newest-first page
	MaxMachineInboxDownload = 2 << 30 // the most the app downloads from an Inbox
	MaxMachineInboxBatch    = 20      // credentials one call signs: few enough to use before they expire (90 s)
	machineInboxListBytes   = 1 << 20
	machineInboxNameBytes   = 1024
)

var machineInboxFileID = regexp.MustCompile(`^[0-9a-f]{16}$`)

// machineInboxMachineID is a machine id as the server gives it; it becomes the request's host name.
var machineInboxMachineID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// ErrMachineInboxInvalid is returned when the server's or the machine's answer about an Inbox broke the contract.
var ErrMachineInboxInvalid = errors.New("the Inbox answer is not valid")

// ErrMachineInboxRefused is returned when the machine did not accept the operation's credential (it ran out, or was already used).
// A new request gets a new one.
var ErrMachineInboxRefused = errors.New("the machine refused the Inbox credential")

// ErrMachineInboxTooLarge is returned when a download declared more than MaxMachineInboxDownload bytes.
var ErrMachineInboxTooLarge = fmt.Errorf("%w: the file is over the download limit", ErrMachineInboxInvalid)

// ValidMachineInboxFileID reports whether id has the form the server gives Inbox files.
func ValidMachineInboxFileID(id string) bool { return machineInboxFileID.MatchString(id) }

type MachineInboxFile struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Size       int64     `json:"size"`
	ReceivedAt time.Time `json:"received_at"`
}

func machineInboxPath(machineID string) string {
	return "/v1/machines/" + url.PathEscape(machineID) + "/inbox"
}

// MachineInboxCredential is one single-use Inbox operation on one machine (and one file, except a listing).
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

// MachineInboxNative is POST /v1/machines/{id}/inbox/native: operation "list" with no files, or "read" or "delete"
// with up to MaxMachineInboxBatch files. Credentials come back in the order of fileIDs.
func (c *Client) MachineInboxNative(ctx context.Context, machineID, operation string, fileIDs []string) (MachineInboxAccess, error) {
	want := fileIDs
	if operation == "list" {
		want = []string{""}
	}
	if operation != "list" && operation != "read" && operation != "delete" || operation == "list" && len(fileIDs) != 0 || len(want) == 0 || len(want) > MaxMachineInboxBatch {
		return MachineInboxAccess{}, fmt.Errorf("name list, or read or delete with 1 to %d files", MaxMachineInboxBatch)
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
func machineInboxCall(ctx context.Context, h *http.Client, method, machineID string, credential MachineInboxCredential) (*http.Response, error) {
	if !machineInboxMachineID.MatchString(machineID) {
		return nil, fmt.Errorf("%w: machine id", ErrMachineInboxInvalid)
	}
	path := "/v1/inbox-files"
	if credential.FileID != "" {
		path += "/" + credential.FileID
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+machineID+path, nil)
	if err != nil {
		return nil, err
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
	resp, err := machineInboxCall(ctx, h, http.MethodGet, machineID, credential)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	var out struct {
		Total *int                `json:"total"`
		Items *[]MachineInboxFile `json:"items"`
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, machineInboxListBytes+1))
	if err != nil {
		return nil, 0, fmt.Errorf("read the machine's Inbox list: %w", err)
	}
	if len(body) > machineInboxListBytes || json.Unmarshal(body, &out) != nil || out.Total == nil || out.Items == nil || len(*out.Items) > MaxMachineInboxItems || *out.Total < len(*out.Items) {
		return nil, 0, fmt.Errorf("%w: missing or inconsistent total and items", ErrMachineInboxInvalid)
	}
	seen := map[string]bool{}
	for _, f := range *out.Items {
		if !ValidMachineInboxFileID(f.ID) || seen[f.ID] || f.Name == "" || len(f.Name) > machineInboxNameBytes || !utf8.ValidString(f.Name) || f.Size < 0 || f.ReceivedAt.IsZero() {
			return nil, 0, fmt.Errorf("%w: a file has an invalid id, name, size or time", ErrMachineInboxInvalid)
		}
		seen[f.ID] = true
	}
	return *out.Items, *out.Total, nil
}

// MachineInboxContent opens a file's bytes. The caller reads at most size bytes (the declared Content-Length, never
// over MaxMachineInboxDownload) and closes the body. The stream has no overall timeout: the caller bounds it.
func MachineInboxContent(ctx context.Context, h *http.Client, machineID string, credential MachineInboxCredential) (io.ReadCloser, int64, error) {
	if !ValidMachineInboxFileID(credential.FileID) {
		return nil, 0, fmt.Errorf("%w: file id", ErrMachineInboxInvalid)
	}
	resp, err := machineInboxCall(ctx, h, http.MethodGet, machineID, credential)
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode != http.StatusOK || resp.ContentLength < 0 {
		resp.Body.Close()
		return nil, 0, fmt.Errorf("%w: the download has no length", ErrMachineInboxInvalid)
	}
	if resp.ContentLength > MaxMachineInboxDownload {
		resp.Body.Close()
		return nil, 0, ErrMachineInboxTooLarge
	}
	return resp.Body, resp.ContentLength, nil
}

// DeleteMachineInboxFile removes one file; the credential is the operation, so a repeat needs a new one.
func DeleteMachineInboxFile(ctx context.Context, h *http.Client, machineID string, credential MachineInboxCredential) error {
	if !ValidMachineInboxFileID(credential.FileID) {
		return fmt.Errorf("%w: file id", ErrMachineInboxInvalid)
	}
	resp, err := machineInboxCall(ctx, h, http.MethodDelete, machineID, credential)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	return resp.Body.Close()
}

// ShareMachineInboxFile makes a share link (a file preview) for one Inbox file until expiresAt and returns the preview
// id; the link appears on the preview once the edge routes it (GetPreviewLease).
func (c *Client) ShareMachineInboxFile(ctx context.Context, machineID, fileID, accessMode string, expiresAt time.Time) (string, error) {
	if !ValidMachineInboxFileID(fileID) {
		return "", fmt.Errorf("%w: file id", ErrMachineInboxInvalid)
	}
	key, err := NewPreviewLeaseIdempotencyKey()
	if err != nil {
		return "", err
	}
	var response previewLeaseCreateResponse
	body := map[string]any{"access_mode": strings.ToLower(accessMode), "expires_at": expiresAt.UTC()}
	if err := c.doRequestMeta(ctx, http.MethodPost, machineInboxPath(machineID)+"/"+fileID+"/share", body, &response, http.Header{"Idempotency-Key": {key}}, true, nil); err != nil {
		return "", err
	}
	if response.Lease != nil {
		if err := validatePreviewLease(*response.Lease); err != nil {
			return "", err
		}
		return response.Lease.ID, nil
	}
	if response.Operation == nil || validatePreviewLeaseOperation(*response.Operation) != nil {
		return "", fmt.Errorf("%w: share response has neither lease nor operation", ErrPreviewLeaseInvalid)
	}
	return response.Operation.ResourceID, nil
}

// SetFileTransferMode changes only the account's default transfer mode, "automatic" or "unlimited"
// (PATCH /v1/me/preferences).
func (c *Client) SetFileTransferMode(ctx context.Context, mode string) error {
	return c.do(ctx, http.MethodPatch, "/v1/me/preferences", map[string]string{"file_transfer_mode": mode}, &struct{}{})
}
