package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
)

type readProbe struct{ reads int }

func (r *readProbe) Read([]byte) (int, error) { r.reads++; return 0, io.EOF }
func (*readProbe) Close() error               { return nil }

type revocableBody struct {
	started chan struct{}
	closed  chan struct{}
	once    sync.Once
}

type closingFileAuthorizer struct {
	authorization Authorization
	closed        *atomic.Int32
}

func (a *closingFileAuthorizer) Authorize(context.Context, protocol.Frame) (Authorization, error) {
	return a.authorization, nil
}
func (a *closingFileAuthorizer) CloseAuthorization() { a.closed.Add(1) }

func (b *revocableBody) Read([]byte) (int, error) {
	b.once.Do(func() { close(b.started) })
	<-b.closed
	return 0, net.ErrClosed
}
func (b *revocableBody) Close() error {
	select {
	case <-b.closed:
	default:
		close(b.closed)
	}
	return nil
}

// sentBy is who the Inbox says sent the file at path.
func sentBy(t *testing.T, path string) string {
	t.Helper()
	files, _, err := inbox.Entries(filepath.Dir(path), 0, inbox.ScanLimit)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file.Name == filepath.Base(path) {
			return file.Sender.String()
		}
	}
	t.Fatalf("%s is not listed", path)
	return ""
}

func fileTransferTestHandler(t *testing.T) (*FileTransferHandler, *store.Store) {
	t.Helper()
	root := t.TempDir()
	durable, err := store.Open(context.Background(), store.Config{Root: filepath.Join(root, "state")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = durable.Close() })
	service, err := filetransfer.New(filetransfer.Config{Root: filepath.Join(root, "files"), LocalMachineID: "machine_host", Store: durable})
	if err != nil {
		t.Fatal(err)
	}
	journal, _ := operation.NewJournal(32)
	handler, err := NewNativeFileTransferHandler(FileTransferHandlerConfig{Service: service, Journal: journal, Authorizer: func(token string) (Authorizer, error) {
		if token != "token" {
			return nil, errors.New("invalid")
		}
		return authorizerFunc(func(context.Context, protocol.Frame) (Authorization, error) {
			return Authorization{JournalBinding: "env:1:cli:1", EnvironmentID: "env_1", MachineID: "machine_host", SourceMachineID: "machine_client", UserID: "user_1", ClientID: "cli_1", SessionID: "ses_1", Sender: inbox.Sender{Name: "Ana", Machine: "laptop"}}, nil
		}), nil
	}, AuthorizeCreate: func(authorization Authorization, request CreateFileTransferRequest) bool {
		return request.DestinationMachineID == authorization.MachineID && request.InitiatingUserID == authorization.UserID
	}})
	if err != nil {
		t.Fatal(err)
	}
	return handler, durable
}
func addressedTransferRequest(batchID, sessionID string, files []filetransfer.File) CreateFileTransferRequest {
	return CreateFileTransferRequest{BatchID: batchID, SourceMachineID: "machine_client", DestinationMachineID: "machine_host", InitiatingUserID: "user_1", SessionID: sessionID, Files: files}
}
func transferRequest(method, url string, body []byte) *http.Request {
	request := httptest.NewRequest(method, url, bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer token")
	request.Header.Set(HeaderRequestID, "req_ft")
	request.Header.Set(HeaderOperationID, "operation_ft_1")
	return request
}
func transferDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestFileTransferAuthorizationStorageFailureIsUnavailableAndPrivate(t *testing.T) {
	handler, _ := fileTransferTestHandler(t)
	const privateText = "private credential store details"
	handler.config.Authorizer = func(string) (Authorizer, error) {
		return authorizerFunc(func(context.Context, protocol.Frame) (Authorization, error) {
			return Authorization{}, &auth.Error{Code: auth.KeyUnknown, Cause: errors.New(privateText)}
		}), nil
	}
	var faults []errorreport.Fault
	restore := errorreport.InstallFaultObserver(func(_ context.Context, fault errorreport.Fault) {
		faults = append(faults, fault)
	})
	defer restore()

	request := transferRequest(http.MethodGet, "http://helper.test/v1/file-transfers", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "storage_unavailable") || strings.Contains(response.Body.String(), privateText) {
		t.Fatalf("authorization failure response = %d %s", response.Code, response.Body.String())
	}
	if len(faults) != 1 || faults[0].Stage != "peer_authority" || faults[0].Code != "peer_authority_failed" || strings.Contains(strings.Join(faults[0].ErrorChain, ","), privateText) {
		t.Fatalf("authorization fault = %#v", faults)
	}
}

func TestFileTransferUnknownCredentialRemainsExpectedDenial(t *testing.T) {
	handler, _ := fileTransferTestHandler(t)
	handler.config.Authorizer = func(string) (Authorizer, error) {
		return authorizerFunc(func(context.Context, protocol.Frame) (Authorization, error) {
			return Authorization{}, &auth.Error{Code: auth.SignatureInvalid}
		}), nil
	}
	var faults atomic.Int32
	restore := errorreport.InstallFaultObserver(func(context.Context, errorreport.Fault) { faults.Add(1) })
	defer restore()

	request := transferRequest(http.MethodGet, "http://helper.test/v1/file-transfers", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized || faults.Load() != 0 {
		t.Fatalf("credential rejection = %d %s, faults=%d", response.Code, response.Body.String(), faults.Load())
	}
}

func TestFileTransferLookupFailureIsNotReportedAsMissingResource(t *testing.T) {
	handler, durable := fileTransferTestHandler(t)
	if err := durable.Close(); err != nil {
		t.Fatal(err)
	}
	var faults []errorreport.Fault
	restore := errorreport.InstallFaultObserver(func(_ context.Context, fault errorreport.Fault) {
		faults = append(faults, fault)
	})
	defer restore()

	request := transferRequest(http.MethodGet, "http://helper.test/v1/file-transfers/ft_unknown", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "storage_unavailable") {
		t.Fatalf("store failure response = %d %s", response.Code, response.Body.String())
	}
	if len(faults) != 1 || faults[0].Stage != "peer_authority" || faults[0].Code != "file_transfer_failed" {
		t.Fatalf("store failure fault = %#v", faults)
	}
}

func TestFileTransferHTTPResumesCompletesAndRangesOpaqueContent(t *testing.T) {
	handler, _ := fileTransferTestHandler(t)
	data := []byte("abcdefgh")
	input, _ := json.Marshal(addressedTransferRequest("fb_1", "ses_1", []filetransfer.File{{Basename: "archive.dat", Size: int64(len(data)), SHA256: transferDigest(data)}}))
	request := transferRequest(http.MethodPost, "http://helper.test/v1/file-transfers", input)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("create=%d %s", response.Code, response.Body.String())
	}
	var created createFileTransferResponse
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil || len(created.Transfers) != 1 {
		t.Fatalf("created=%#v err=%v", created, err)
	}
	id := created.Transfers[0].ID
	for _, part := range []struct {
		offset int64
		chunk  []byte
	}{{0, data[:3]}, {3, data[3:]}} {
		request = transferRequest(http.MethodPatch, "http://helper.test/v1/file-transfers/"+id+"/content", part.chunk)
		request.Header.Set("Content-Type", "application/offset+octet-stream")
		request.Header.Set(HeaderUploadOffset, strconv.FormatInt(part.offset, 10))
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusNoContent {
			t.Fatalf("patch=%d %s", response.Code, response.Body.String())
		}
	}
	// PATCH carries no digest by design: the whole-file sha256 is verified once,
	// at Complete. Wrong bytes must fail there, not at any PATCH.
	bad := []byte("abcXefgh")
	badInput, _ := json.Marshal(addressedTransferRequest("fb_bad", "ses_1", []filetransfer.File{{Basename: "corrupt.dat", Size: int64(len(bad)), SHA256: transferDigest(data)}}))
	request = transferRequest(http.MethodPost, "http://helper.test/v1/file-transfers", badInput)
	request.Header.Set(HeaderOperationID, "operation_ft_bad")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("bad create=%d %s", response.Code, response.Body.String())
	}
	var badCreated createFileTransferResponse
	_ = json.Unmarshal(response.Body.Bytes(), &badCreated)
	badID := badCreated.Transfers[0].ID
	request = transferRequest(http.MethodPatch, "http://helper.test/v1/file-transfers/"+badID+"/content", bad)
	request.Header.Set("Content-Type", "application/offset+octet-stream")
	request.Header.Set(HeaderUploadOffset, "0")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("bad patch=%d %s", response.Code, response.Body.String())
	}
	request = transferRequest(http.MethodPost, "http://helper.test/v1/file-transfers/"+badID+"/complete", nil)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnprocessableEntity || !strings.Contains(response.Body.String(), "digest_mismatch") {
		t.Fatalf("bad complete=%d %s", response.Code, response.Body.String())
	}
	if manifest, err := handler.config.Service.Get(context.Background(), badID); err != nil || manifest.State != "canceled" {
		t.Fatalf("bad manifest=%#v err=%v", manifest, err)
	}
	if _, err := handler.config.Service.PublishedPath(context.Background(), badID); err == nil {
		t.Fatal("corrupt upload was published")
	}
	request = transferRequest(http.MethodHead, "http://helper.test/v1/file-transfers/"+id+"/content", nil)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || response.Header().Get(HeaderUploadOffset) != "8" || response.Header().Get("ETag") == "" {
		t.Fatalf("head=%d headers=%v", response.Code, response.Header())
	}
	for attempt := 0; attempt < 2; attempt++ {
		request = transferRequest(http.MethodPost, "http://helper.test/v1/file-transfers/"+id+"/complete", nil)
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("complete attempt=%d status=%d %s", attempt, response.Code, response.Body.String())
		}
		var done completeFileTransferResponse
		if err := json.Unmarshal(response.Body.Bytes(), &done); err != nil {
			t.Fatal(err)
		}
		listed, err := inbox.Find(filepath.Dir(done.Result.Path), done.Result.FileID) // what a share link names
		if err != nil || listed.Name != filepath.Base(done.Result.Path) {
			t.Fatalf("the sender was told the id %q of %s: %+v, %v", done.Result.FileID, done.Result.Path, listed, err)
		}
		if got := sentBy(t, done.Result.Path); got != "Ana on laptop" {
			t.Fatalf("the file is from %q", got)
		}
	}
	etag := `"sha256:` + transferDigest(data) + `"`
	request = transferRequest(http.MethodGet, "http://helper.test/v1/file-transfers/"+id+"/content", nil)
	request.Header.Set("If-Match", etag)
	request.Header.Set("Range", "bytes=2-5")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	// Published means in the Inbox: the spool content moved there, so there is nothing to range over any more.
	if response.Code == http.StatusPartialContent || !strings.Contains(response.Body.String(), "invalid_path") {
		t.Fatalf("download=%d body=%q headers=%v", response.Code, response.Body.String(), response.Header())
	}
}

func TestFileTransferHTTPCreateIsIdempotentAndOffsetConflictReportsCommittedOffset(t *testing.T) {
	handler, _ := fileTransferTestHandler(t)
	data := []byte("x")
	input, _ := json.Marshal(addressedTransferRequest("fb_1", "ses_1", []filetransfer.File{{Basename: "x", Size: 1, SHA256: transferDigest(data)}}))
	var first createFileTransferResponse
	for attempt := 0; attempt < 2; attempt++ {
		request := transferRequest(http.MethodPost, "http://helper.test/v1/file-transfers", input)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusCreated {
			t.Fatalf("attempt=%d status=%d", attempt, response.Code)
		}
		var got createFileTransferResponse
		_ = json.Unmarshal(response.Body.Bytes(), &got)
		if attempt == 0 {
			first = got
		} else if got.Transfers[0].ID != first.Transfers[0].ID || response.Header().Get(HeaderReplayed) != "true" {
			t.Fatalf("replay=%#v headers=%v", got, response.Header())
		}
	}
	id := first.Transfers[0].ID
	request := transferRequest(http.MethodPatch, "http://helper.test/v1/file-transfers/"+id+"/content", data)
	request.Header.Set("Content-Type", "application/offset+octet-stream")
	request.Header.Set(HeaderUploadOffset, "1")
	request.Header.Set(HeaderUploadDigest, "sha256="+transferDigest(data))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusConflict {
		t.Fatalf("conflict=%d %s", response.Code, response.Body.String())
	}
}

func TestFileTransferHTTPAuthenticatesBeforeReadingCreateBody(t *testing.T) {
	handler, _ := fileTransferTestHandler(t)
	probe := &readProbe{}
	request := transferRequest(http.MethodPost, "http://helper.test/v1/file-transfers", nil)
	request.Header.Set("Authorization", "Bearer wrong")
	request.Body = probe
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized || probe.reads != 0 {
		t.Fatalf("status=%d reads=%d", response.Code, probe.reads)
	}
}

func TestFileTransferHTTPRejectsSessionOutsideCredentialBinding(t *testing.T) {
	handler, _ := fileTransferTestHandler(t)
	input, _ := json.Marshal(addressedTransferRequest("fb_1", "ses_other", []filetransfer.File{{Basename: "x", Size: 0, SHA256: transferDigest(nil)}}))
	request := transferRequest(http.MethodPost, "http://helper.test/v1/file-transfers", input)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestFileTransferHTTPPendingIsRecipientPinnedAndReceiptIsRelative(t *testing.T) {
	handler, _ := fileTransferTestHandler(t)
	data := []byte("delivery")
	created, err := handler.config.Service.Create(context.Background(), filetransfer.CreateRequest{BatchID: "fb_send", SourceMachineID: "machine_host", DestinationMachineID: "machine_client", InitiatingUserID: "user_1", SessionID: "ses_1", DeliveryClientID: "cli_1", Files: []filetransfer.File{{Basename: "delivery.bin", Size: int64(len(data)), SHA256: transferDigest(data)}}})
	if err != nil {
		t.Fatal(err)
	}
	id := created[0].ID
	if _, err := handler.config.Service.Append(context.Background(), id, 0, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if _, err := handler.config.Service.Complete(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	request := transferRequest(http.MethodGet, "http://helper.test/v1/file-transfers/pending?session_id=ses_1&wait_seconds=0", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !bytes.Contains(response.Body.Bytes(), []byte(id)) {
		t.Fatalf("pending=%d %s", response.Code, response.Body.String())
	}
	receipt, _ := json.Marshal(map[string]any{"result_code": "stored", "path": "Paperboat Inbox/delivery.bin"})
	request = transferRequest(http.MethodPost, "http://helper.test/v1/file-transfers/"+id+"/receipt", receipt)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("receipt=%d %s", response.Code, response.Body.String())
	}
	manifest, err := handler.config.Service.Get(context.Background(), id)
	if err != nil || manifest.State != "delivered" || manifest.ReceiptPath != "Paperboat Inbox/delivery.bin" {
		t.Fatalf("manifest=%#v err=%v", manifest, err)
	}
	request = transferRequest(http.MethodGet, "http://helper.test/v1/file-transfers/pending?session_id=ses_1&wait_seconds=0", nil)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || bytes.Contains(response.Body.Bytes(), []byte(id)) {
		t.Fatalf("redelivery=%d %s", response.Code, response.Body.String())
	}
}

// Only a collection credential collects as the phone it names. An upload credential names the phone too, and gets nothing.
func TestFileTransferHTTPOnlyACollectionCredentialCollectsForAPhone(t *testing.T) {
	handler, _ := fileTransferTestHandler(t)
	created, err := handler.config.Service.Create(t.Context(), filetransfer.CreateRequest{BatchID: "fb_phone", SourceMachineID: "machine_host", DestinationMachineID: "machine_phone", InitiatingUserID: "user_1", SessionID: "ses_1", DeliveryClientID: "machine_phone", Files: []filetransfer.File{{Basename: "x.bin", Size: 0, SHA256: transferDigest(nil)}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := handler.config.Service.Complete(t.Context(), created[0].ID); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, direction, phone, session string
		collects                        bool
	}{
		{"the phone's collection", "receive", "machine_phone", "ses_1", true},
		{"an upload naming the phone", "", "machine_phone", "ses_1", false},
		{"another phone's collection", "receive", "machine_other", "ses_1", false},
		{"the phone's collection of another delivery", "receive", "machine_phone", "ses_2", false},
	} {
		handler.config.Authorizer = func(string) (Authorizer, error) {
			return authorizerFunc(func(context.Context, protocol.Frame) (Authorization, error) {
				return Authorization{JournalBinding: "env:1:cli:1", EnvironmentID: "env_1", MachineID: "machine_host", SourceMachineID: "machine_sender", UserID: "user_1", ClientID: "session_1", SessionID: test.session, DeliveryClientID: test.phone, TransferDirection: test.direction}, nil
			}), nil
		}
		pending, content := httptest.NewRecorder(), httptest.NewRecorder()
		handler.ServeHTTP(pending, transferRequest(http.MethodGet, "http://helper.test/v1/file-transfers/pending?session_id="+test.session+"&wait_seconds=0", nil))
		handler.ServeHTTP(content, transferRequest(http.MethodGet, "http://helper.test/v1/file-transfers/"+created[0].ID+"/content", nil))
		if listed := bytes.Contains(pending.Body.Bytes(), []byte(created[0].ID)); listed != test.collects || (content.Code == http.StatusOK) != test.collects {
			t.Errorf("%s: listed %v, content %d; want collects=%v", test.name, listed, content.Code, test.collects)
		}
	}
}

func TestFileTransferHTTPRejectsUnknownOrPathBearingFailureReceipt(t *testing.T) {
	for _, input := range []struct{ code, path string }{
		{"made_up", ""},
		{"storage_unavailable", "Paperboat Inbox/x"},
		{"stored", "/absolute/x"},
	} {
		if validReceipt(input.code, input.path) {
			t.Fatalf("accepted receipt %#v", input)
		}
	}
}

func TestFileTransferHTTPAgentCreatePinsResolvedWriter(t *testing.T) {
	handler, _ := fileTransferTestHandler(t)
	handler.config.ResolveDeliveryClient = func(_ Authorization, request CreateFileTransferRequest) (string, error) {
		if request.SourceMachineID != "machine_host" || request.DestinationMachineID != "machine_client" || request.SessionID != "ses_1" {
			return "", errors.New("invalid")
		}
		return "cli_writer", nil
	}
	handler.config.AuthorizeCreate = func(_ Authorization, request CreateFileTransferRequest) bool {
		return request.SourceMachineID == "machine_host"
	}
	input, _ := json.Marshal(CreateFileTransferRequest{BatchID: "fb_agent", SourceMachineID: "machine_host", DestinationMachineID: "machine_client", InitiatingUserID: "user_1", SessionID: "ses_1", Files: []filetransfer.File{{Basename: "x", Size: 0, SHA256: transferDigest(nil)}}})
	request := transferRequest(http.MethodPost, "http://helper.test/v1/file-transfers", input)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if bytes.Contains(response.Body.Bytes(), []byte("client_id")) {
		t.Fatalf("response exposed internal recipient: %s", response.Body.String())
	}
	var result createFileTransferResponse
	_ = json.Unmarshal(response.Body.Bytes(), &result)
	persisted, err := handler.config.Service.Get(context.Background(), result.Transfers[0].ID)
	if err != nil || persisted.DeliveryClientID != "cli_writer" {
		t.Fatalf("persisted=%#v err=%v", persisted, err)
	}
	handler.config.ResolveDeliveryClient = func(Authorization, CreateFileTransferRequest) (string, error) {
		return "", errors.New("writer changed")
	}
	request = transferRequest(http.MethodPost, "http://helper.test/v1/file-transfers", input)
	request.Header.Set(HeaderOperationID, "operation_ft_recovered")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated || response.Header().Get(HeaderReplayed) != "true" {
		t.Fatalf("recovery status=%d headers=%v body=%s", response.Code, response.Header(), response.Body.String())
	}
	var recovered createFileTransferResponse
	_ = json.Unmarshal(response.Body.Bytes(), &recovered)
	if recovered.Transfers[0].ID != result.Transfers[0].ID {
		t.Fatalf("recovered=%#v", recovered)
	}
}

func TestFileTransferHTTPRevocationInterruptsBlockedUploadAndReleasesWatcher(t *testing.T) {
	handler, _ := fileTransferTestHandler(t)
	data := []byte("x")
	created, err := handler.config.Service.Create(context.Background(), filetransfer.CreateRequest{BatchID: "fb_revoke", SourceMachineID: "machine_client", DestinationMachineID: "machine_host", InitiatingUserID: "user_1", SessionID: "ses_1", Files: []filetransfer.File{{Basename: "x", Size: 1, SHA256: transferDigest(data)}}})
	if err != nil {
		t.Fatal(err)
	}
	revoked := &atomic.Bool{}
	signal := make(chan struct{})
	closed := &atomic.Int32{}
	handler.config.Authorizer = func(string) (Authorizer, error) {
		return &closingFileAuthorizer{authorization: Authorization{JournalBinding: "env:1:cli:1", EnvironmentID: "env_1", MachineID: "machine_host", UserID: "user_1", ClientID: "cli_1", SessionID: "ses_1", Revoked: revoked, RevokedSignal: signal}, closed: closed}, nil
	}
	body := &revocableBody{started: make(chan struct{}), closed: make(chan struct{})}
	request := transferRequest(http.MethodPatch, "http://helper.test/v1/file-transfers/"+created[0].ID+"/content", nil)
	request.Header.Set("Content-Type", "application/offset+octet-stream")
	request.Header.Set(HeaderUploadOffset, "0")
	request.Body = body
	request.Header.Set(HeaderUploadDigest, "sha256="+transferDigest(data))
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		handler.ServeHTTP(response, request)
		close(done)
	}()
	select {
	case <-body.started:
	case <-time.After(time.Second):
		t.Fatal("upload body was not read")
	}
	revoked.Store(true)
	close(signal)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("revocation did not interrupt upload")
	}
	if response.Code != 499 || closed.Load() != 1 {
		t.Fatalf("status=%d watcher closes=%d body=%s", response.Code, closed.Load(), response.Body.String())
	}
	manifest, err := handler.config.Service.Get(context.Background(), created[0].ID)
	if err != nil || manifest.CommittedOffset != 0 {
		t.Fatalf("manifest=%#v err=%v", manifest, err)
	}
}

func TestFileTransferHTTPDeleteInterruptsBlockedUpload(t *testing.T) {
	handler, _ := fileTransferTestHandler(t)
	created, err := handler.config.Service.Create(context.Background(), filetransfer.CreateRequest{BatchID: "fb_cancel_active", SourceMachineID: "machine_client", DestinationMachineID: "machine_host", InitiatingUserID: "user_1", SessionID: "ses_1", Files: []filetransfer.File{{Basename: "x", Size: 1, SHA256: transferDigest([]byte("x"))}}})
	if err != nil {
		t.Fatal(err)
	}
	id := created[0].ID
	body := &revocableBody{started: make(chan struct{}), closed: make(chan struct{})}
	patchRequest := transferRequest(http.MethodPatch, "http://helper.test/v1/file-transfers/"+id+"/content", nil)
	patchRequest.Header.Set("Content-Type", "application/offset+octet-stream")
	patchRequest.Header.Set(HeaderUploadOffset, "0")
	patchRequest.Body = body
	patchRequest.Header.Set(HeaderUploadDigest, "sha256="+transferDigest([]byte("x")))
	patchResponse := httptest.NewRecorder()
	patchDone := make(chan struct{})
	go func() {
		handler.ServeHTTP(patchResponse, patchRequest)
		close(patchDone)
	}()
	select {
	case <-body.started:
	case <-time.After(time.Second):
		t.Fatal("upload body was not read")
	}
	deleteResponse := httptest.NewRecorder()
	handler.ServeHTTP(deleteResponse, transferRequest(http.MethodDelete, "http://helper.test/v1/file-transfers/"+id, nil))
	if deleteResponse.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d body=%s", deleteResponse.Code, deleteResponse.Body.String())
	}
	select {
	case <-patchDone:
	case <-time.After(time.Second):
		t.Fatal("delete did not interrupt upload")
	}
	select {
	case <-body.closed:
	default:
		t.Fatal("delete completed before it closed the blocked upload body")
	}
	if patchResponse.Code != 499 {
		t.Fatalf("patch status=%d body=%s", patchResponse.Code, patchResponse.Body.String())
	}
	transfer, err := handler.config.Service.Get(context.Background(), id)
	if err != nil || transfer.State != "canceled" {
		t.Fatalf("transfer=%#v err=%v", transfer, err)
	}
}

// A Create refused because the destination is at its transfer limit is not remembered under its
// operation ID, so the sender's retry gets a slot once one frees.
func TestFileTransferHTTPBusyCreateRefusalIsNotReplayedToTheRetry(t *testing.T) {
	handler, _ := fileTransferTestHandler(t)
	data := []byte("x")
	files := []filetransfer.File{{Basename: "x", Size: 1, SHA256: transferDigest(data)}}
	var held []string
	for _, batch := range []string{"fb_busy_1", "fb_busy_2"} {
		created, err := handler.config.Service.Create(context.Background(), filetransfer.CreateRequest{BatchID: batch, SourceMachineID: "machine_client", DestinationMachineID: "machine_host", InitiatingUserID: "user_1", SessionID: "ses_1", Files: files})
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, created[0].ID)
	}
	input, _ := json.Marshal(addressedTransferRequest("fb_busy_3", "ses_1", files))
	send := func() *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, transferRequest(http.MethodPost, "http://helper.test/v1/file-transfers", input))
		return response
	}
	if response := send(); response.Code != http.StatusTooManyRequests || !strings.Contains(response.Body.String(), "resource_limit") {
		t.Fatalf("a third transfer: status=%d %s", response.Code, response.Body.String())
	}
	deleted := httptest.NewRecorder()
	handler.ServeHTTP(deleted, transferRequest(http.MethodDelete, "http://helper.test/v1/file-transfers/"+held[0], nil))
	if deleted.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d %s", deleted.Code, deleted.Body.String())
	}
	if response := send(); response.Code != http.StatusCreated || response.Header().Get(HeaderReplayed) != "" {
		t.Fatalf("the retry after a slot freed: status=%d replayed=%q %s", response.Code, response.Header().Get(HeaderReplayed), response.Body.String())
	}
}
