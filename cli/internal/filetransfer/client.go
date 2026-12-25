package filetransfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/reattach"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

const contentType = "application/offset+octet-stream"

// replayedHeader marks a create response the receiver served from a previous
// identical request (same batch content or a journaled outcome) rather than a
// fresh insert. A replayed create starts with one HEAD: the journal path can
// hold the original outcome with a stale offset, while recoverBatch re-reads
// the live rows (but shares the same marker, so it is not distinguished).
const replayedHeader = "X-Paperboat-Replayed"

const operationRecoveryWindow = 10 * time.Second

type Auth struct {
	Token     string
	ExpiresAt time.Time
}
type Binding struct {
	SourceMachineID      string
	DestinationMachineID string
	InitiatingUserID     string
}
type Policy struct {
	Revision               string `json:"revision"`
	MaxBatchFiles          int    `json:"max_batch_files"`
	MaxConcurrentTransfers int    `json:"max_concurrent_transfers"`
	RetentionSeconds       int64  `json:"retention_seconds"`
	DeliveryTimeoutSeconds int64  `json:"delivery_timeout_seconds"`
	MaxPendingSpoolBytes   int64  `json:"max_pending_spool_bytes"`
}
type Source struct {
	Basename     string
	Size         int64
	SHA256       [sha256.Size]byte
	Reader       io.ReadSeeker
	Folder       *Folder // set when the source is a folder: Reader streams its tar
	OriginalName string  // the name on disk when Basename was changed for the receiver, else ""
	guard        *sourceGuard
}
type Manifest struct {
	TransferID           string    `json:"transfer_id"`
	BatchID              string    `json:"batch_id"`
	SourceMachineID      string    `json:"source_machine_id"`
	DestinationMachineID string    `json:"destination_machine_id"`
	InitiatingUserID     string    `json:"initiating_user_id"`
	SessionID            string    `json:"session_id,omitempty"`
	Basename             string    `json:"basename"`
	Size                 int64     `json:"size"`
	SHA256               string    `json:"sha256"`
	Directory            bool      `json:"directory,omitempty"` // the bytes are the tar of a folder, to be unpacked
	CommittedOffset      int64     `json:"committed_offset"`
	State                string    `json:"state"`
	ResultCode           string    `json:"result_code,omitempty"`
	ReceiptPath          string    `json:"receipt_path,omitempty"`
	CreatedAt            time.Time `json:"created_at"`
	ExpiresAt            time.Time `json:"expires_at"`
}
type Batch struct {
	BatchID   string     `json:"batch_id"`
	Transfers []Manifest `json:"transfers"`
	Paths     []string   `json:"-"`
	FileIDs   []string   `json:"-"` // the ids of the delivered items in the receiving machine's Inbox, "" when it named none
}
type completion struct {
	Transfer Manifest `json:"transfer"`
	Result   struct {
		Code   string `json:"code"`
		Path   string `json:"path"`
		FileID string `json:"file_id"`
	} `json:"result"`
}

type Error struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	StatusCode int    `json:"-"`
	RequestID  string `json:"requestId,omitempty"`
	Retryable  bool   `json:"retryable"`
	// NeededBytes and FreeBytes come with "insufficient_storage" when the receiver measured the
	// shortage before accepting the files.
	NeededBytes, FreeBytes uint64 `json:"-"`
	// FileBytes, FileLimit and FileSystem come with "file_too_large": the file's size and the receiving file
	// system's per-file limit and name.
	FileBytes, FileLimit uint64 `json:"-"`
	FileSystem           string `json:"-"`
	// OSError is the receiver's operating system's own words for a storage failure it will not retry
	// ("read-only file system"), sent with "storage_unavailable".
	OSError string `json:"-"`
	cause   error
}

func (e *Error) Error() string {
	code := e.Code
	if !validResultCode(code) {
		code = "http_error"
	}
	if e.StatusCode != 0 {
		if status := http.StatusText(e.StatusCode); status != "" {
			return fmt.Sprintf("file transfer failed: %s (HTTP %d %s)", code, e.StatusCode, status)
		}
		return fmt.Sprintf("file transfer failed: %s (HTTP %d)", code, e.StatusCode)
	}
	if e.Message != "" {
		return fmt.Sprintf("file transfer failed (%s): %s", code, e.Message)
	}
	return "file transfer failed: " + code
}

// DiagnosticStatus exposes only the bounded HTTP status to the local
// classifier. Response messages and identifiers remain outside diagnostics.
func (e *Error) DiagnosticStatus() int {
	if e == nil {
		return 0
	}
	return e.StatusCode
}

// DiagnosticCode keeps remote result codes from becoming local event classes.
func (*Error) DiagnosticCode() string { return "file_transfer_failed" }

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

func responseFailure(cause error) error {
	if cause == nil {
		return nil
	}
	return &Error{Code: "http_error", cause: cause}
}

// ApprovedList is the sealed file list a teammate was asked about and the key that opens it (cli/internal/storedmanifest).
type ApprovedList struct{ SealedManifest, ManifestKey []byte }

type Client struct {
	Endpoint        string
	HTTPClient      *http.Client
	RefreshAuth     func(context.Context) (Auth, error)
	MaxConcurrent   int
	DeliveryTimeout time.Duration
	// Held leaves a batch for another client in the machine's spool once it is uploaded: SendBatch does not wait for
	// the receipts (WaitReceipt does), and the machine keeps the files until they are collected or its retention ends.
	Held bool
	// Waiting is told when a transfer pauses: an Unlimited one for a direct connection or the account's own relay,
	// any one for a machine the server calls offline (DestinationName names it in the message).
	Waiting         func(message string)
	DestinationName string
	// Approved shows the receiving machine that a batch is the one its owner, a teammate, approved.
	Approved ApprovedList
	// Committed is told each file's progress: the offset as bytes go to the transport (at most one MiB apart, so it may
	// run ahead of the receiver's durable offset), the receiver's confirmed offset when it answers, never backwards.
	Committed func(transferID string, offset int64)
	retryWait func(context.Context, int) error
	// stallTimeout is how long a stream may accept no bytes before it is cut; zero is nativeStallTimeout. Read by the
	// transport's body goroutines, so it is set before the first send and never changed.
	stallTimeout time.Duration
	// renewDelay is the pause before the n-th renewal in a row without progress (a field only so tests can shorten it).
	renewDelay func(int) time.Duration
	authMu     sync.RWMutex
	refreshMu  sync.Mutex
	renewals   int // renewals since the last committed chunk, guarded by refreshMu
	// renewingSince is when the first of those renewals was granted, guarded by refreshMu.
	renewingSince time.Time
	now           func() time.Time // nil: time.Now (a field only so tests can move the clock)
	auth          Auth
	binding       Binding
	native        bool
}

func NewClient(endpoint string, auth Auth, binding Binding, client *http.Client) *Client {
	if client == nil {
		client = &http.Client{Transport: httptransport.Default(), Timeout: 5 * time.Minute}
	}
	return &Client{Endpoint: strings.TrimRight(endpoint, "/"), HTTPClient: client, MaxConcurrent: 2, DeliveryTimeout: 10 * time.Minute, retryWait: waitOperationRetry, renewDelay: renewalDelay, auth: auth, binding: binding}
}

func (c *Client) UpdateAuth(auth Auth) { c.setAuth(auth) }

func (c *Client) WithTransport(transport http.RoundTripper) *Client {
	if c == nil || transport == nil {
		return nil
	}
	clone := NewClient(c.Endpoint, c.currentAuth(), c.binding, &http.Client{Transport: transport, Timeout: c.HTTPClient.Timeout})
	clone.RefreshAuth = c.RefreshAuth
	clone.MaxConcurrent = c.MaxConcurrent
	clone.DeliveryTimeout = c.DeliveryTimeout
	clone.Held = c.Held
	clone.retryWait = c.retryWait
	clone.renewDelay = c.renewDelay
	clone.native = c.native
	return clone
}

func (c *Client) Close() error {
	if c == nil || c.HTTPClient == nil || c.HTTPClient.Transport == nil {
		return nil
	}
	if closer, ok := c.HTTPClient.Transport.(io.Closer); ok {
		return closer.Close()
	}
	if closer, ok := c.HTTPClient.Transport.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
	return nil
}

func (c *Client) VerifyPolicy(ctx context.Context, expected Policy) error {
	u, err := url.Parse(c.Endpoint)
	if err != nil {
		return err
	}
	u.Path, u.RawPath, u.RawQuery, u.Fragment = strings.TrimRight(u.Path, "/")+"/policy", "", "", ""
	response, err := c.requestWithHeaders(ctx, http.MethodGet, u.String(), operationID("policy", u.Host), nil)
	if err != nil {
		return err
	}
	var capability struct {
		Policy Policy `json:"file_transfer_policy"`
	}
	var decodeErr error
	if response.Body == nil {
		decodeErr = errors.New("file transfer policy response body is missing")
	} else {
		decoder := json.NewDecoder(io.LimitReader(response.Body, 1<<20))
		decodeErr = decoder.Decode(&capability)
		decodeErr = errors.Join(decodeErr, response.Body.Close())
	}
	if decodeErr != nil {
		return responseFailure(decodeErr)
	}
	if capability.Policy != expected {
		return errors.New("file transfer policy mismatch")
	}
	return nil
}

// ErrHeldBatchEnded means that the machine gave up an earlier upload of this batch (idle for too long, or canceled) and deleted
// what it had. The files need a new batch.
var ErrHeldBatchEnded = errors.New("the machine no longer holds the start of this batch")

func (c *Client) sendBatchPlaintext(ctx context.Context, batchID, sessionID string, sources []Source) (Batch, error) {
	if c.binding.SourceMachineID == "" || c.binding.DestinationMachineID == "" || c.binding.InitiatingUserID == "" || c.binding.SourceMachineID == c.binding.DestinationMachineID || len(sources) < 1 || len(sources) > DefaultMaxBatchFiles {
		return Batch{}, errors.New("file transfer batch must contain at least one file and at most the batch bound")
	}
	files := make([]map[string]any, len(sources))
	for i, source := range sources {
		if source.Reader == nil || source.Size < 0 {
			return Batch{}, errors.New("invalid file transfer source")
		}
		files[i] = map[string]any{"basename": source.Basename, "size": source.Size, "sha256": hex.EncodeToString(source.SHA256[:])}
		if source.Folder != nil {
			files[i]["directory"] = true
		}
	}
	create := map[string]any{"batch_id": batchID, "source_machine_id": c.binding.SourceMachineID, "destination_machine_id": c.binding.DestinationMachineID, "initiating_user_id": c.binding.InitiatingUserID, "session_id": sessionID, "files": files}
	if c.Approved.SealedManifest != nil {
		create["sealed_manifest"], create["manifest_key"] = c.Approved.SealedManifest, c.Approved.ManifestKey
	}
	payload, _ := json.Marshal(create)
	var batch Batch
	// The create response already carries the receiver's durable offset per
	// transfer: a fresh (non-replayed) create starts from it with no HEAD.
	// A replayed create may carry a stale journal outcome (see
	// serveCollection/recoverBatch), so it starts with one HEAD as before.
	createHeader, err := c.retryJSONRequestHeader(ctx, http.MethodPost, c.Endpoint, operationID("create", batchID), "application/json", 0, payload, &batch)
	replayedCreate := err == nil && createHeader.Get(replayedHeader) == "true"
	if err != nil {
		if c.native {
			if errors.Is(ctx.Err(), context.Canceled) || (!retryableTransferFailure(err) && !receiverBusy(err)) {
				return Batch{BatchID: batchID}, err
			}
			return Batch{BatchID: batchID}, &ResumeRequiredError{BatchID: batchID, Err: err}
		}
		return Batch{}, err
	}
	if len(batch.Transfers) != len(sources) {
		return Batch{}, errors.New("file transfer create returned wrong manifest count")
	}
	if c.native {
		seen := make(map[string]bool, len(batch.Transfers))
		for index, manifest := range batch.Transfers {
			source := sources[index]
			if batch.BatchID != batchID || manifest.TransferID == "" || seen[manifest.TransferID] || manifest.BatchID != batchID || manifest.SourceMachineID != c.binding.SourceMachineID || manifest.DestinationMachineID != c.binding.DestinationMachineID || manifest.InitiatingUserID != c.binding.InitiatingUserID || manifest.SessionID != sessionID || manifest.Basename != source.Basename || manifest.Size != source.Size || manifest.SHA256 != hex.EncodeToString(source.SHA256[:]) {
				return batch, errors.New("file transfer manifest does not match the requested batch")
			}
			seen[manifest.TransferID] = true
			if c.Held && (manifest.State == "canceled" || manifest.State == "failed") {
				return batch, ErrHeldBatchEnded
			}
		}
	}
	workers := c.MaxConcurrent
	if workers < 1 {
		workers = 2
	}
	if workers > 2 {
		workers = 2
	}
	// trustedInitial is the first-attempt offset per transfer from the create
	// response (-1: HEAD once, i.e. a replayed create or an out-of-range
	// offset). uploadNative validates the offset again before trusting it.
	trustedInitial := make([]int64, len(sources))
	for i := range sources {
		trustedInitial[i] = -1
		if !replayedCreate && batch.Transfers[i].CommittedOffset >= 0 && batch.Transfers[i].CommittedOffset <= sources[i].Size {
			trustedInitial[i] = batch.Transfers[i].CommittedOffset
		}
	}
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan int)
	errs := make(chan error, len(sources))
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				if err := c.uploadOne(workCtx, batch.Transfers[index], sources[index], trustedInitial[index]); err != nil {
					errs <- err
					cancel()
					return
				}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for i := range sources {
			select {
			case jobs <- i:
			case <-workCtx.Done():
				return
			}
		}
	}()
	wg.Wait()
	close(errs)
	if err := <-errs; err != nil {
		return c.failedBatch(ctx, batch, err)
	}
	batch.Paths, batch.FileIDs = make([]string, len(batch.Transfers)), make([]string, len(batch.Transfers))
	for i := range batch.Transfers {
		var completed completion
		if err := c.retryJSONRequest(ctx, http.MethodPost, c.Endpoint+"/"+batch.Transfers[i].TransferID+"/complete", operationID("complete", batch.Transfers[i].TransferID), "", 0, nil, &completed); err != nil {
			return c.failedBatch(ctx, batch, err)
		}
		if completed.Result.Code != "published" && completed.Result.Code != "pending" {
			return Batch{}, errors.Join(errors.New("helper rejected completed transfer"), c.cancelBatch(batch.Transfers))
		}
		if c.native {
			prior := batch.Transfers[i]
			current := completed.Transfer
			if current.TransferID != prior.TransferID || current.BatchID != prior.BatchID || current.SourceMachineID != prior.SourceMachineID || current.DestinationMachineID != prior.DestinationMachineID || current.InitiatingUserID != prior.InitiatingUserID || current.SessionID != prior.SessionID || current.Basename != prior.Basename || current.Size != prior.Size || current.SHA256 != prior.SHA256 || current.CommittedOffset != prior.Size {
				return batch, errors.New("completed transfer does not match the requested file")
			}
		}
		batch.Transfers[i] = completed.Transfer
		batch.Paths[i], batch.FileIDs[i] = completed.Result.Path, completed.Result.FileID
		if completed.Result.Code == "pending" && !c.Held {
			waitDuration := c.DeliveryTimeout
			if waitDuration <= 0 {
				waitDuration = 10 * time.Minute
			}
			waitCtx, cancel := context.WithTimeout(ctx, waitDuration)
			delivered, waitErr := c.WaitReceipt(waitCtx, completed.Transfer.TransferID)
			cancel()
			if waitErr != nil {
				return c.failedBatch(ctx, batch, waitErr)
			}
			batch.Transfers[i] = delivered
			batch.Paths[i] = delivered.ReceiptPath
		}
	}
	return batch, nil
}

func (c *Client) cancelBatch(transfers []Manifest) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var cleanupErr error
	for _, manifest := range transfers {
		cleanupErr = errors.Join(cleanupErr, c.Cancel(ctx, manifest.TransferID))
	}
	return cleanupErr
}

func (c *Client) WaitReceipt(ctx context.Context, id string) (Manifest, error) {
	for {
		var manifest Manifest
		if err := c.jsonRequest(ctx, http.MethodGet, c.Endpoint+"/"+id, operationID("status", id), "", 0, nil, &manifest); err != nil {
			var responseErr *Error
			if errors.As(err, &responseErr) {
				return Manifest{}, err
			}
			select {
			case <-ctx.Done():
				return Manifest{}, deliveryContextError(ctx)
			case <-time.After(250 * time.Millisecond):
				continue
			}
		}
		switch manifest.State {
		case "delivered":
			return manifest, nil
		case "failed":
			return manifest, fileTransferPhaseFailure("delivery", errors.New("file delivery failed"))
		case "canceled":
			return manifest, fileTransferPhaseFailure("delivery", errors.New("file delivery canceled"))
		}
		select {
		case <-ctx.Done():
			return Manifest{}, deliveryContextError(ctx)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (c *Client) Pending(ctx context.Context, sessionID string, waitSeconds int) ([]Manifest, error) {
	if sessionID == "" || waitSeconds < 0 || waitSeconds > 30 {
		return nil, errors.New("invalid pending transfer request")
	}
	target := c.Endpoint + "/pending?session_id=" + url.QueryEscape(sessionID) + "&wait_seconds=" + strconv.Itoa(waitSeconds)
	var response struct {
		Transfers []Manifest `json:"transfers"`
	}
	if err := c.jsonRequest(ctx, http.MethodGet, target, operationID("pending", sessionID), "", 0, nil, &response); err != nil {
		return nil, err
	}
	for _, manifest := range response.Transfers {
		if manifest.TransferID == "" {
			return nil, errors.New("invalid pending transfer manifest")
		}
	}
	return response.Transfers, nil
}

func (c *Client) Content(ctx context.Context, manifest Manifest, offset int64) (*http.Response, error) {
	if offset < 0 || offset > manifest.Size || len(manifest.SHA256) != 64 {
		return nil, errors.New("invalid content download request")
	}
	headers := make(http.Header)
	headers.Set("If-Match", `"sha256:`+manifest.SHA256+`"`)
	if offset > 0 {
		headers.Set("Range", "bytes="+strconv.FormatInt(offset, 10)+"-")
	}
	return c.requestWithHeaders(ctx, http.MethodGet, c.Endpoint+"/"+manifest.TransferID+"/content", operationID("download", manifest.TransferID), headers)
}

func (c *Client) Receipt(ctx context.Context, id, resultCode, path string) error {
	payload, err := json.Marshal(map[string]string{"result_code": resultCode, "path": path})
	if err != nil {
		return err
	}
	return c.jsonRequest(ctx, http.MethodPost, c.Endpoint+"/"+id+"/receipt", operationID("receipt", id), "application/json", 0, bytes.NewReader(payload), nil)
}

func (c *Client) requestWithHeaders(ctx context.Context, method, target, operation string, headers http.Header) (*http.Response, error) {
	for attempt := 0; attempt < 2; attempt++ {
		if err := c.refreshRequestAdmission(ctx); err != nil {
			return nil, err
		}
		request, err := http.NewRequestWithContext(ctx, method, target, nil)
		if err != nil {
			return nil, err
		}
		request.Header = headers.Clone()
		if request.Header == nil {
			request.Header = make(http.Header)
		}
		credential := c.currentAuth()
		request.Header.Set("Authorization", "Bearer "+credential.Token)
		request.Header.Set("X-Paperboat-Request-ID", operation)
		request.Header.Set("X-Paperboat-Operation-ID", operation)
		response, err := c.HTTPClient.Do(request)
		if err != nil {
			if attempt == 0 && errors.Is(err, errNativeAuthorizationChanged) {
				continue
			}
			return nil, c.afterTransportLoss(ctx, credential, err)
		}
		if response.StatusCode >= 200 && response.StatusCode < 300 {
			return response, nil
		}
		failure := decodeError(response)
		if response.StatusCode == http.StatusUnauthorized && attempt == 0 && c.RefreshAuth != nil && !c.native {
			old := c.currentAuth()
			c.refreshMu.Lock()
			if c.currentAuth() == old {
				fresh, refreshErr := c.RefreshAuth(ctx)
				if refreshErr != nil {
					c.refreshMu.Unlock()
					return nil, errors.Join(failure, refreshErr)
				}
				c.setAuth(fresh)
			}
			c.refreshMu.Unlock()
			continue
		}
		return nil, failure
	}
	return nil, errors.New("file transfer authorization retry exhausted")
}

func (c *Client) uploadOne(ctx context.Context, manifest Manifest, source Source, initialOffset int64) error {
	if c.native {
		return c.uploadNative(ctx, manifest, source, initialOffset)
	}
	for attempts := 0; attempts < 4; attempts++ {
		offset, err := c.Offset(ctx, manifest.TransferID)
		if err != nil {
			var responseErr *Error
			if errors.As(err, &responseErr) {
				return err
			}
			if waitErr := waitOperationRetry(ctx, attempts); waitErr != nil {
				return waitErr
			}
			continue
		}
		if offset == source.Size {
			return nil
		}
		if offset < 0 || offset > source.Size {
			return errors.New("helper returned invalid committed offset")
		}
		err = c.patchRequest(ctx, manifest.TransferID, offset, source)
		if err == nil {
			continue
		}
		var responseErr *Error
		if errors.As(err, &responseErr) {
			return err
		}
		// The request outcome is uncertain. The next HEAD is authoritative.
	}
	return errors.New("file transfer did not reach its declared size")
}

func (c *Client) Offset(ctx context.Context, id string) (int64, error) {
	response, err := c.request(ctx, http.MethodHead, c.Endpoint+"/"+id+"/content", operationID("head", id), "", 0, nil)
	if err != nil {
		return 0, err
	}
	if response.Body == nil {
		return 0, responseFailure(errors.New("file transfer response body is missing"))
	}
	offset, parseErr := strconv.ParseInt(response.Header.Get("Upload-Offset"), 10, 64)
	closeErr := response.Body.Close()
	if parseErr != nil {
		return 0, &Error{Code: "http_error", Message: "helper returned invalid Upload-Offset", cause: errors.Join(parseErr, closeErr)}
	}
	if closeErr != nil {
		return 0, responseFailure(closeErr)
	}
	return offset, nil
}

func (c *Client) Cancel(ctx context.Context, id string) error {
	return c.rawRequest(ctx, http.MethodDelete, c.Endpoint+"/"+id, operationID("cancel", id), "", 0, nil, nil)
}

func (c *Client) Status(ctx context.Context, id string) (Manifest, error) {
	var manifest Manifest
	err := c.retryJSONRequest(ctx, http.MethodGet, c.Endpoint+"/"+id, operationID("status", id), "", 0, nil, &manifest)
	return manifest, err
}

type HistoryPage struct {
	Items      []Manifest                      `json:"items"`
	Pagination protocol.FileTransferPagination `json:"pagination"`
}

func (c *Client) ListPage(ctx context.Context, sessionID string, limit, offset int, query, state string) (HistoryPage, error) {
	if limit < 1 || limit > 200 || offset < 0 || !protocol.ValidFileTransferHistoryFilters(query, state) {
		return HistoryPage{}, errors.New("transfer history requires limit 1-200 and a non-negative offset")
	}
	values := url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
	if sessionID != "" {
		values.Set("session_id", sessionID)
	}
	if query != "" {
		values.Set("q", query)
	}
	if state != "" {
		values.Set("state", state)
	}
	var page HistoryPage
	err := c.retryJSONRequest(ctx, http.MethodGet, c.Endpoint+"?"+values.Encode(), operationID("list", c.binding.DestinationMachineID), "", 0, nil, &page)
	if err != nil {
		return HistoryPage{}, err
	}
	if page.Pagination.Limit != limit || page.Pagination.Offset != offset || page.Pagination.Total < 0 || len(page.Items) > 0 && page.Pagination.Total < offset+len(page.Items) {
		return HistoryPage{}, errors.New("invalid transfer history page metadata")
	}
	if len(page.Items) > limit {
		return HistoryPage{}, errors.New("transfer history exceeds requested limit")
	}
	for _, item := range page.Items {
		if item.SourceMachineID != c.binding.SourceMachineID || item.DestinationMachineID != c.binding.DestinationMachineID || item.InitiatingUserID != c.binding.InitiatingUserID || sessionID != "" && item.SessionID != sessionID {
			return HistoryPage{}, errors.New("transfer history does not match the authorized destination")
		}
	}
	if next := page.Pagination.NextOffset; next != nil && (len(page.Items) == 0 || *next != offset+len(page.Items) || *next >= page.Pagination.Total) {
		return HistoryPage{}, errors.New("transfer history pagination did not advance consistently")
	}
	return page, nil
}
func (c *Client) List(ctx context.Context, sessionID string, limit int) ([]Manifest, error) {
	if limit < 1 || limit > 200 {
		return nil, errors.New("transfer history requires limit 1-200")
	}
	items := []Manifest{}
	for offset := 0; ; {
		page, err := c.ListPage(ctx, sessionID, limit, offset, "", "")
		if err != nil {
			return nil, err
		}
		items = append(items, page.Items...)
		if page.Pagination.NextOffset == nil {
			return items, nil
		}
		offset = *page.Pagination.NextOffset
	}
}

func (c *Client) patchRequest(ctx context.Context, id string, offset int64, source Source) error {
	response, err := c.requestWithBody(ctx, http.MethodPatch, c.Endpoint+"/"+id+"/content", operationID("patch", id), contentType, offset, func() (io.Reader, error) {
		if _, err := source.Reader.Seek(offset, io.SeekStart); err != nil {
			return nil, err
		}
		return io.LimitReader(source.Reader, source.Size-offset), nil
	})
	return errors.Join(err, closeResponseBody(response))
}

func (c *Client) jsonRequest(ctx context.Context, method, url, operation, mediaType string, offset int64, body io.Reader, target any) error {
	_, err := c.jsonRequestHeader(ctx, method, url, operation, mediaType, offset, body, target)
	return err
}

// jsonRequestHeader is jsonRequest that also reports the successful
// attempt's response header, so callers can read transport metadata (the
// create response's replay marker) the decoded body does not carry.
func (c *Client) jsonRequestHeader(ctx context.Context, method, url, operation, mediaType string, offset int64, body io.Reader, target any) (http.Header, error) {
	response, err := c.request(ctx, method, url, operation, mediaType, offset, body)
	if err != nil {
		return nil, err
	}
	header := response.Header.Clone()
	if response.Body == nil {
		return header, responseFailure(errors.New("file transfer response body is missing"))
	}
	var decodeErr error
	if target != nil {
		// An answer from the destination peer: a field a newer peer adds is ignored (AGENTS.md).
		decodeErr = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(target)
	}
	if cause := errors.Join(decodeErr, response.Body.Close()); cause != nil {
		return header, responseFailure(cause)
	}
	return header, nil
}

func closeResponseBody(response *http.Response) error {
	if response == nil || response.Body == nil {
		return nil
	}
	return responseFailure(response.Body.Close())
}

func (c *Client) retryJSONRequest(ctx context.Context, method, url, operation, mediaType string, offset int64, body []byte, target any) error {
	_, err := c.retryJSONRequestHeader(ctx, method, url, operation, mediaType, offset, body, target)
	return err
}

// retryJSONRequestHeader is retryJSONRequest that also reports the successful
// attempt's response header. Only the create path needs it (the replay
// marker); every other caller keeps the headerless form.
func (c *Client) retryJSONRequestHeader(ctx context.Context, method, url, operation, mediaType string, offset int64, body []byte, target any) (http.Header, error) {
	// Initial connection and authorization use the caller and HTTP deadlines.
	// The recovery budget bounds replay after a failure, not first connection
	// establishment while the peer acquires newly granted authority.
	retryCtx := ctx
	if c.native {
		state := newNativeRecovery(ctx)
		var requestCancel context.CancelFunc
		retryCtx, requestCancel = state.requestContext(ctx)
		defer requestCancel()
	}
	var cancel context.CancelFunc
	for attempt := 0; ; attempt++ {
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		header, err := c.jsonRequestHeader(retryCtx, method, url, operation, mediaType, offset, reader, target)
		if err == nil {
			return header, nil
		}
		if c.native {
			if !retryableTransferFailure(err) && !receiverBusy(err) {
				return nil, err
			}
			c.noteWaiting(err)
		} else {
			var remote *Error
			if errors.As(err, &remote) && !transientHTTPStatus(remote.StatusCode) {
				return nil, err
			}
		}
		if cancel == nil {
			if c.native {
				state := newNativeRecovery(ctx)
				retryCtx, cancel = state.afterFailure(ctx)
			} else {
				retryCtx, cancel = context.WithTimeout(ctx, operationRecoveryWindow)
			}
			defer cancel()
		}
		wait := c.retryWait
		if wait == nil {
			wait = waitOperationRetry
		}
		if waitErr := wait(retryCtx, attempt); waitErr != nil {
			if ctx.Err() != nil {
				return nil, callerContextError(ctx)
			}
			return nil, err
		}
	}
}

// 499 is the daemon answering "canceled": its own context ended when its peer stream died (a peer asleep or a
// path that dropped), not a refusal. A resumable transfer waits it out (X-26); a user cancel ends it on the next try.
func transientHTTPStatus(status int) bool {
	switch status {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, 499:
		return true
	default:
		return false
	}
}

func waitOperationRetry(ctx context.Context, attempt int) error {
	delay := 100 * time.Millisecond
	for index := 0; index < attempt && delay < time.Second; index++ {
		delay *= 2
	}
	if delay > time.Second {
		delay = time.Second
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return callerContextError(ctx)
	case <-timer.C:
		return nil
	}
}
func (c *Client) rawRequest(ctx context.Context, method, url, operation, mediaType string, offset int64, body io.Reader, target any) error {
	return c.jsonRequest(ctx, method, url, operation, mediaType, offset, body, target)
}

func (c *Client) request(ctx context.Context, method, url, operation, mediaType string, offset int64, body io.Reader) (*http.Response, error) {
	var replay []byte
	if body != nil {
		var err error
		replay, err = io.ReadAll(body)
		if err != nil {
			return nil, err
		}
	}
	return c.requestWithBody(ctx, method, url, operation, mediaType, offset, func() (io.Reader, error) {
		if replay == nil {
			return nil, nil
		}
		return bytes.NewReader(replay), nil
	})
}

func (c *Client) requestWithBody(ctx context.Context, method, url, operation, mediaType string, offset int64, body func() (io.Reader, error), headers ...http.Header) (*http.Response, error) {
	for attempt := 0; attempt < 2; attempt++ {
		if err := c.refreshRequestAdmission(ctx); err != nil {
			return nil, err
		}
		requestBody, err := body()
		if err != nil {
			return nil, err
		}
		request, err := http.NewRequestWithContext(ctx, method, url, requestBody)
		if err != nil {
			return nil, err
		}
		// A body that knows its length (native segmentReader) sends Content-Length instead of chunked.
		if sized, ok := requestBody.(interface{ Length() int64 }); ok {
			request.ContentLength = sized.Length()
		}
		credential := c.currentAuth()
		request.Header.Set("Authorization", "Bearer "+credential.Token)
		request.Header.Set("X-Paperboat-Request-ID", operation)
		request.Header.Set("X-Paperboat-Operation-ID", operation)
		for _, values := range headers {
			for key, value := range values {
				request.Header[key] = append([]string(nil), value...)
			}
		}
		if mediaType != "" {
			request.Header.Set("Content-Type", mediaType)
		}
		if method == http.MethodPatch {
			request.Header.Set("Upload-Offset", strconv.FormatInt(offset, 10))
		}
		response, err := c.HTTPClient.Do(request)
		if err != nil {
			if attempt == 0 && errors.Is(err, errNativeAuthorizationChanged) {
				continue
			}
			return nil, c.afterTransportLoss(ctx, credential, err)
		}
		if response.StatusCode >= 200 && response.StatusCode < 300 {
			return response, nil
		}
		failure := decodeError(response)
		if response.StatusCode == http.StatusUnauthorized && attempt == 0 && c.RefreshAuth != nil && !c.native {
			old := c.currentAuth()
			c.refreshMu.Lock()
			if c.currentAuth() == old {
				fresh, refreshErr := c.RefreshAuth(ctx)
				if refreshErr != nil {
					c.refreshMu.Unlock()
					return nil, errors.Join(failure, refreshErr)
				}
				c.setAuth(fresh)
			}
			c.refreshMu.Unlock()
			continue
		}
		return nil, failure
	}
	return nil, errors.New("file transfer authorization retry exhausted")
}

// Healthy admitted transfers never renew based on wall-clock TTL. A failed
// native connection needs fresh admission before the durable operation resumes.
func (c *Client) afterTransportLoss(ctx context.Context, previous Auth, err error) error {
	if !c.native || c.RefreshAuth == nil || !retryableTransferFailure(err) {
		return err
	}
	if errors.Is(err, errNativeStalled) {
		// The peer stopped reading but the lease is fine: no new access session for it.
		return err
	}
	if errors.As(err, new(*PathWaitingError)) {
		// The daemon refused the stream for its path, not its admission: the lease stays valid and the next
		// stream opens once a direct or own-relay path returns.
		return err
	}
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	if c.currentAuth() != previous {
		return err
	}
	// A refused stream (the host closes it, the sender sees an EOF) looks like a lost connection, and each renewal opens
	// an access session: without a pause and a bound the sender renewed until the server's operations cap answered 429
	// (X-15). The first renewal is immediate; later ones without a committed chunk between them back off and then stop.
	clock := c.now
	if clock == nil {
		clock = time.Now
	}
	if c.renewals >= maxRenewalsWithoutProgress && clock().Sub(c.renewingSince) >= minRenewingWithoutProgress {
		return errors.Join(err, &nativeAuthorizationFailure{errors.New("the destination keeps refusing the transfer after renewed authorization")})
	}
	if c.renewals > 0 {
		if waitErr := reattach.Wait(ctx, c.renewDelay(c.renewals)); waitErr != nil {
			return errors.Join(err, waitErr)
		}
	}
	fresh, refreshErr := c.RefreshAuth(ctx)
	if refreshErr != nil {
		// a failed renewal opened no session (daemon restarting, machine offline): not counted
		return errors.Join(err, refreshErr)
	}
	if c.renewals == 0 {
		c.renewingSince = clock()
	}
	c.renewals++
	c.setAuth(fresh)
	return err
}

// maxRenewalsWithoutProgress and minRenewingWithoutProgress bound renewals in a row that no committed chunk followed:
// the send ends after at least 8 of them and 5 minutes (about 17 with the backoff below), far shorter than the recovery
// window. The time floor outlasts a peer that sleeps while the server still lists it online (75-104 s until it is
// shown offline; then renewals fail and are not counted): 8 renewals alone were ~40 s and ended sends across a
// sleep (X-26) or a relay path that dropped for a few minutes (X-37).
const (
	maxRenewalsWithoutProgress = 8
	minRenewingWithoutProgress = 5 * time.Minute
)

// renewalDelay is n^2 * 250 ms capped at 30 s, jittered 0.5-1.5x (prior art: ~/ref/tailscale/util/backoff/backoff.go).
func renewalDelay(n int) time.Duration {
	d := min(time.Duration(n*n)*250*time.Millisecond, 30*time.Second)
	return time.Duration(float64(d) * (rand.Float64() + 0.5))
}

func (c *Client) renewalProgressed() {
	c.refreshMu.Lock()
	c.renewals = 0
	c.refreshMu.Unlock()
}

func decodeError(response *http.Response) error {
	failure := &Error{Code: "http_error", StatusCode: response.StatusCode}
	if response.Body == nil {
		return failure
	}
	var envelope struct {
		Code      string `json:"code"`
		RequestID string `json:"requestId"`
		Retryable bool   `json:"retryable"`
		Details   struct {
			NeededBytes uint64 `json:"needed_bytes"`
			FreeBytes   uint64 `json:"free_bytes"`
			FileBytes   uint64 `json:"file_bytes"`
			FileLimit   uint64 `json:"file_limit_bytes"`
			FileSystem  string `json:"file_system"`
			OSError     string `json:"os_error"`
		} `json:"details"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&envelope)
	if decodeErr == nil {
		if validResultCode(envelope.Code) {
			failure.Code = envelope.Code
		}
		if len(envelope.RequestID) <= 128 {
			failure.RequestID = envelope.RequestID
		}
		failure.Retryable = envelope.Retryable
		switch failure.Code {
		case "insufficient_storage":
			failure.NeededBytes, failure.FreeBytes = envelope.Details.NeededBytes, envelope.Details.FreeBytes
		case "storage_unavailable":
			if len(envelope.Details.OSError) <= 200 {
				failure.OSError = envelope.Details.OSError
			}
		case "file_too_large":
			failure.FileBytes, failure.FileLimit = envelope.Details.FileBytes, envelope.Details.FileLimit
			if len(envelope.Details.FileSystem) <= 32 {
				failure.FileSystem = envelope.Details.FileSystem
			}
		}
	} else if decodeErr != io.EOF {
		failure.cause = decodeErr
	}
	failure.cause = errors.Join(failure.cause, response.Body.Close())
	return failure
}

func validResultCode(code string) bool {
	if len(code) < 3 || len(code) > 64 || code[0] < 'a' || code[0] > 'z' {
		return false
	}
	for _, character := range code[1:] {
		if character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '_' {
			continue
		}
		return false
	}
	return true
}

func (c *Client) currentAuth() Auth { c.authMu.RLock(); defer c.authMu.RUnlock(); return c.auth }
func (c *Client) setAuth(auth Auth) { c.authMu.Lock(); c.auth = auth; c.authMu.Unlock() }
func operationID(kind, value string) string {
	sum := sha256.Sum256([]byte(kind + "\x00" + value))
	return "ft_" + kind + "_" + hex.EncodeToString(sum[:16])
}

// Standalone HTTP requests require their own admission proof. Native streams
// keep the proof accepted by their connection until transport loss.
func (c *Client) refreshRequestAdmission(ctx context.Context) error {
	if c.native || c.RefreshAuth == nil {
		return nil
	}
	current := c.currentAuth()
	if current.ExpiresAt.IsZero() || serverclock.Until(current.ExpiresAt) > 30*time.Second {
		return nil
	}
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	current = c.currentAuth()
	if current.ExpiresAt.IsZero() || serverclock.Until(current.ExpiresAt) > 30*time.Second {
		return nil
	}
	fresh, err := c.RefreshAuth(ctx)
	if err != nil {
		return err
	}
	c.setAuth(fresh)
	return nil
}

// noteWaiting tells the caller once per failure that the transfer is paused: for a path, or for an offline machine.
func (c *Client) noteWaiting(err error) {
	var waiting *PathWaitingError
	var offline *machineUnavailable
	var noServer *serverUnavailable
	switch {
	case c.Waiting == nil:
	case receiverBusy(err):
		c.Waiting("Waiting for the destination to finish its other transfers")
	case errors.As(err, &waiting):
		c.Waiting(waiting.Message)
	case errors.As(err, &noServer):
		c.Waiting(fmt.Sprintf("Waiting for Paperboat to be reachable (up to %d min)", int(nativeRecoveryWindow/time.Minute)))
	case errors.As(err, &offline):
		name := c.DestinationName
		if name == "" {
			name = "the destination machine"
		}
		c.Waiting(fmt.Sprintf("Waiting for %s to come back online (up to %d min)", name, int(nativeRecoveryWindow/time.Minute)))
	}
}
