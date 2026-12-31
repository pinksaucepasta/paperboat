package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

// TeamInboxFile is one file of a sealed list; the server never sees it.
type TeamInboxFile = storedfiles.File

type TeamInboxRequest struct {
	StoredUploaded bool `json:"stored_uploaded"`
	Stored         bool `json:"stored"`
	// HeldMachineID is the machine that keeps a stored send's sealed files when no storage does, and Waiting why they have
	// not arrived: uploading, approval, holder_offline, holder_signed_out, destination_offline, destination_starting
	// or delivering.
	HeldMachineID          string `json:"held_machine_id,omitempty"`
	HeldMachineName        string `json:"held_machine_name,omitempty"`
	Waiting                string `json:"waiting,omitempty"`
	RequestID              string `json:"request_id"`
	TeamID                 string `json:"team_id"`
	SenderAccount          string `json:"sender_account"`
	SenderName             string `json:"sender_name"`
	RecipientAccount       string `json:"recipient_account"`
	SourceMachineID        string `json:"source_machine_id"`
	SourceMachineName      string `json:"source_machine_name"`
	DestinationMachineID   string `json:"destination_machine_id"`
	DestinationMachineName string `json:"destination_machine_name"`
	BatchID                string `json:"batch_id"`
	ManifestDigest         string `json:"manifest_digest"`
	// The server knows only the number of files and their total size. SealedManifest is the list, absent for an own machine.
	SealedManifest []byte `json:"sealed_manifest,omitempty"`
	FileCount      int    `json:"file_count"`
	TotalBytes     int64  `json:"total_bytes"`
	// Files is what one of this person's machines said when it opened the list (Name).
	Files []TeamInboxFile `json:"files,omitempty"`
	// FilesDiffer says that Files are not the number of files or the size the sender declared.
	FilesDiffer        bool      `json:"files_differ,omitempty"`
	Status             string    `json:"status"`
	DecisionGeneration uint64    `json:"decision_generation"`
	ExpiresAt          time.Time `json:"expires_at"`
	// The sender's progress on an approved request (TransferProgress).
	TransferMode   string `json:"transfer_mode,omitempty"`
	TransferState  string `json:"transfer_state,omitempty"`
	PauseReason    string `json:"pause_reason,omitempty"`
	CommittedBytes int64  `json:"committed_bytes"`
}

// From is who sends, in words; the server names nobody who is not in the team with this person any more.
func (r TeamInboxRequest) From() string { return cmp.Or(r.SenderName, "a teammate") }

type TeamInboxPolicy struct {
	Acceptance   string `json:"acceptance"`
	ReceiptEmail bool   `json:"receipt_email"`
	Generation   uint64 `json:"generation"`
}

func (c *Client) TeamInboxPolicy(ctx context.Context) (TeamInboxPolicy, error) {
	var out TeamInboxPolicy
	err := c.do(ctx, http.MethodGet, "/v1/team-inbox/policy", nil, &out)
	return out, err
}

func (c *Client) SetTeamInboxPolicy(ctx context.Context, policy TeamInboxPolicy) (TeamInboxPolicy, error) {
	var out TeamInboxPolicy
	err := c.do(ctx, http.MethodPut, "/v1/team-inbox/policy", map[string]any{"acceptance": policy.Acceptance, "receipt_email": policy.ReceiptEmail, "expected_generation": policy.Generation}, &out)
	return out, err
}

func (c *Client) CreateTeamInboxRequest(ctx context.Context, request TeamInboxRequest, operationID string) (TeamInboxRequest, error) {
	var out TeamInboxRequest
	body := map[string]any{"request_id": request.RequestID, "operation_id": operationID, "source_machine_id": request.SourceMachineID, "destination_machine_id": request.DestinationMachineID, "batch_id": request.BatchID, "expires_at": request.ExpiresAt, "file_count": request.FileCount, "total_bytes": request.TotalBytes}
	err := c.do(ctx, http.MethodPost, "/v1/team-inbox/requests", body, &out)
	return out, err
}

// TeamInboxSendMode is what a sender needs before it prepares a send: whether the machine is its own, which gets no
// list, else the host keys to seal the list's key to, by machine.
type TeamInboxSendMode struct {
	Own      bool              `json:"own"`
	Stored   bool              `json:"stored"` // kept in the recipient team's bucket until accepted
	HostKeys map[string][]byte `json:"host_keys"`
}

func (c *Client) TeamInboxSendMode(ctx context.Context, source, destination, holder string) (TeamInboxSendMode, error) {
	var out TeamInboxSendMode
	query := url.Values{"source_machine_id": {source}, "destination_machine_id": {destination}}
	if holder != "" {
		query.Set("holder_machine_id", holder)
	}
	err := c.do(ctx, http.MethodGet, "/v1/team-inbox/send-mode?"+query.Encode(), nil, &out)
	if err == nil && !out.Own && out.HostKeys == nil {
		err = errors.New("the server's send mode answer is incomplete; retry")
	}
	return out, err
}

// InboxHolder is a machine that can keep files for an offline computer.
type InboxHolder struct {
	MachineID string `json:"machine_id"`
	Name      string `json:"name"`
}

// InboxHolders is who can keep files for an offline computer: storage (Stored), or one of Holders. NotAllowed says that a
// machine could, but the policy (hold_files) does not let it.
type InboxHolders struct {
	Holders    []InboxHolder `json:"holders"`
	Stored     bool          `json:"stored"`
	NotAllowed bool          `json:"not_allowed"`
}

func (c *Client) TeamInboxHolders(ctx context.Context, source, destination string) (InboxHolders, error) {
	var out InboxHolders
	query := url.Values{"source_machine_id": {source}, "destination_machine_id": {destination}}
	err := c.do(ctx, http.MethodGet, "/v1/team-inbox/holders?"+query.Encode(), nil, &out)
	return out, err
}

// FileListGrants asks the server for the right to have this person's machines open the file lists of requests.
func (c *Client) FileListGrants(ctx context.Context, requests []string) ([]terminaldetails.Grant, error) {
	var out []terminaldetails.Grant
	for page := range slices.Chunk(requests, 200) {
		var answer struct {
			Grants []terminaldetails.Grant `json:"grants"`
		}
		if err := c.do(ctx, http.MethodPost, "/v1/team-inbox/files", map[string]any{"request_ids": page}, &answer); err != nil {
			return nil, err
		}
		out = append(out, answer.Grants...)
	}
	return out, nil
}

// Name adds the opened file list, nil when no machine opened it, and notes when it is not what the sender declared.
func (r *TeamInboxRequest) Name(files []TeamInboxFile) {
	r.Files = files
	r.FilesDiffer = files != nil && !storedfiles.Declared(files, r.FileCount, r.TotalBytes)
}

// TeamInboxRequestsPage reads at most maxItems requests and the server's total (PQ-04).
func (c *Client) TeamInboxRequestsPage(ctx context.Context, filters url.Values, maxItems int) ([]TeamInboxRequest, int, error) {
	return collectOffsetInventoryPage[TeamInboxRequest](ctx, c, "/v1/team-inbox/requests", filters, maxItems)
}

// PendingTeamInboxRequests filters at the authorization-owning server before
// pagination so newer history cannot hide an actionable approval.
func (c *Client) PendingTeamInboxRequests(ctx context.Context) ([]TeamInboxRequest, error) {
	return collectOffsetInventory[TeamInboxRequest](ctx, c, "/v1/team-inbox/requests", url.Values{"state": {"pending"}, "owner": {"mine"}})
}

// PendingInboxCount is the number of Team Inbox requests in this client's workspace waiting for account.
func (c *Client) PendingInboxCount(ctx context.Context, account string) (int, error) {
	requests, err := c.PendingTeamInboxRequests(ctx)
	count := 0
	for _, request := range requests {
		if request.RecipientAccount == account && request.Status == "pending" {
			count++
		}
	}
	return count, err
}

func (c *Client) TeamInboxRequest(ctx context.Context, requestID string) (TeamInboxRequest, error) {
	var out TeamInboxRequest
	err := c.do(ctx, http.MethodGet, "/v1/team-inbox/requests/"+url.PathEscape(requestID), nil, &out)
	return out, err
}

func (c *Client) DecideTeamInboxRequest(ctx context.Context, requestID, action string, generation uint64, machines ...string) (TeamInboxRequest, error) {
	var out TeamInboxRequest
	err := c.do(ctx, http.MethodPost, "/v1/team-inbox/requests/"+url.PathEscape(requestID)+"/"+action, map[string]any{"expected_generation": generation, "machine_id": func() string {
		if len(machines) == 1 {
			return machines[0]
		}
		return ""
	}()}, &out)
	return out, err
}

func (c *Client) CompleteTeamInboxRequest(ctx context.Context, requestID, digest string) error {
	return c.do(ctx, http.MethodPost, "/v1/team-inbox/requests/"+url.PathEscape(requestID)+"/complete", map[string]string{"manifest_digest": digest}, &TeamInboxRequest{})
}

// CancelTeamInboxRequest takes back the sender's files that wait: the sealed copy is deleted.
func (c *Client) CancelTeamInboxRequest(ctx context.Context, requestID string) (TeamInboxRequest, error) {
	var out TeamInboxRequest
	err := c.do(ctx, http.MethodPost, "/v1/team-inbox/requests/"+url.PathEscape(requestID)+"/cancel", struct{}{}, &out)
	return out, err
}

// HeldFilesDescriptor is the upload of a held send's sealed files: the sender's to the machine that keeps them or, with
// holder, from that machine to the computer they are for.
func (c *Client) HeldFilesDescriptor(ctx context.Context, requestID, holder string) (AppDeliveryGrant, error) {
	var out AppDeliveryGrant
	body := map[string]string{}
	if holder != "" {
		body["holder_machine_id"] = holder
	}
	err := c.do(ctx, http.MethodPost, "/v1/team-inbox/requests/"+url.PathEscape(requestID)+"/held/descriptor", body, &out)
	return out, err
}

// TransferProgress is the sender's report on a transfer it started from an approved request: its
// mode, state (sending, paused, done, failed), pause reason and committed bytes.
type TransferProgress struct {
	TransferMode   string `json:"transfer_mode"`
	TransferState  string `json:"transfer_state"`
	PauseReason    string `json:"pause_reason,omitempty"`
	CommittedBytes int64  `json:"committed_bytes"`
}

func (c *Client) ReportTransferProgress(ctx context.Context, requestID string, progress TransferProgress) error {
	return c.do(ctx, http.MethodPost, "/v1/team-inbox/requests/"+url.PathEscape(requestID)+"/progress", progress, &TeamInboxRequest{})
}
