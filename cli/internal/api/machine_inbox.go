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

	"github.com/google/uuid"
)

// A machine's Inbox as the console's Files page reads it (console/lib/files.ts): the newest files with the server's
// total, each file's bytes as a raw stream, and deletes. Everything the server sends is checked, ids and names included.
const (
	MaxMachineInboxItems    = 200     // the server's newest-first page
	MaxMachineInboxDownload = 2 << 30 // the server refuses a larger download (file_too_large)
	machineInboxListBytes   = 1 << 20
	machineInboxNameBytes   = 1024
)

var machineInboxFileID = regexp.MustCompile(`^[0-9a-f]{16}$`)

// ErrMachineInboxInvalid: the server's answer about a machine's Inbox broke the contract.
var ErrMachineInboxInvalid = errors.New("the server's Inbox answer is not valid")

// ErrMachineInboxTooLarge: a download declared more than MaxMachineInboxDownload bytes.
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

// MachineInbox lists the newest files in a machine's Inbox and the server's total.
func (c *Client) MachineInbox(ctx context.Context, machineID string) ([]MachineInboxFile, int, error) {
	var out struct {
		Total *int                `json:"total"`
		Items *[]MachineInboxFile `json:"items"`
	}
	if err := c.doRequestMetaLimited(ctx, http.MethodGet, machineInboxPath(machineID), nil, &out, nil, true, nil, machineInboxListBytes); err != nil {
		return nil, 0, err
	}
	if out.Total == nil || out.Items == nil || len(*out.Items) > MaxMachineInboxItems || *out.Total < len(*out.Items) {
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
func (c *Client) MachineInboxContent(ctx context.Context, machineID, fileID string) (io.ReadCloser, int64, error) {
	if !ValidMachineInboxFileID(fileID) {
		return nil, 0, fmt.Errorf("%w: file id", ErrMachineInboxInvalid)
	}
	req, _, reference, path, err := c.newRequest(ctx, http.MethodGet, machineInboxPath(machineID)+"/"+fileID+"/content", nil, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/octet-stream, application/json")
	streaming := *c.http
	streaming.Timeout = 0
	resp, err := streaming.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("call GET %s: %w", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		var envelope apiEnvelope
		decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&envelope)
		return nil, 0, c.responseError(resp, path, reference, envelope, decodeErr)
	}
	if resp.ContentLength < 0 {
		resp.Body.Close()
		return nil, 0, fmt.Errorf("%w: the download has no length", ErrMachineInboxInvalid)
	}
	if resp.ContentLength > MaxMachineInboxDownload {
		resp.Body.Close()
		return nil, 0, ErrMachineInboxTooLarge
	}
	return resp.Body, resp.ContentLength, nil
}

// DeleteMachineInboxFile removes one file; each call carries its own Idempotency-Key, so a repeat after a lost answer
// is the same delete.
func (c *Client) DeleteMachineInboxFile(ctx context.Context, machineID, fileID string) error {
	if !ValidMachineInboxFileID(fileID) {
		return fmt.Errorf("%w: file id", ErrMachineInboxInvalid)
	}
	return c.doWithHeaders(ctx, http.MethodDelete, machineInboxPath(machineID)+"/"+fileID, nil, nil, http.Header{"Idempotency-Key": {uuid.NewString()}})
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
