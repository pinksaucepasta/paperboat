package server

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox/inboxtest"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
)

type capabilitiesOff struct{}

func (capabilitiesOff) Enabled(string) bool { return false }

func inboxFixture(t *testing.T, claimsFor func(id, class string) auth.Claims) (http.Handler, string) {
	t.Helper()
	return inboxFixtureWithFile(t, "report final.pdf", claimsFor)
}

func inboxFixtureWithFile(t *testing.T, file string, claimsFor func(id, class string) auth.Claims) (http.Handler, string) {
	t.Helper()
	return newInboxFixture(t, file, InboxHandlerConfig{Native: true}, claimsFor)
}

// inboxFixtureHolding is the control plane's route: it sizes and holds files, no more.
func inboxFixtureHolding(t *testing.T, file string, transfers *filetransfer.Service, claimsFor func(id, class string) auth.Claims) (http.Handler, string) {
	t.Helper()
	return newInboxFixture(t, file, InboxHandlerConfig{Transfers: transfers}, claimsFor)
}

func newInboxFixture(t *testing.T, file string, config InboxHandlerConfig, claimsFor func(id, class string) auth.Claims) (http.Handler, string) {
	t.Helper()
	root := inboxtest.Key(t, t.TempDir())
	if err := os.WriteFile(filepath.Join(root, file), []byte("hello inbox"), 0o600); err != nil || !storedAs(root, file) {
		t.Skip("this OS cannot store", file) // NTFS refuses ':' and silently drops a trailing dot
	}
	config.MachineID, config.InboxPath = "machine_1", func() (string, error) { return root, nil }
	config.Authorizer = func(token string) (Authorizer, error) {
		if token != "single-use-proof" {
			return nil, errors.New("unknown token")
		}
		return authorizerFunc(func(_ context.Context, frame protocol.Frame) (Authorization, error) {
			class := map[string]string{inboxReadCapability: "inbox_read", inboxDeleteCapability: "inbox_delete", inboxListCapability: "inbox_list", inboxHoldCapability: "inbox_hold", inboxSizeCapability: "inbox_size", inboxSendCapability: "inbox_send"}[frame.Capability]
			if class == "" || frame.OperationID == "" {
				t.Fatalf("frame = %+v", frame)
			}
			return Authorization{MachineID: "machine_1", Value: claimsFor(inboxtest.FileID(file), class)}, nil
		}), nil
	}
	handler, err := NewInboxHandler(config)
	if err != nil {
		t.Fatal(err)
	}
	return handler, root
}

func goodInboxClaims(id, class string) auth.Claims {
	claims := auth.Claims{CredentialClass: class, Subject: "actor_1", ActorID: "actor_1", UserID: "actor_1", AccountID: "account_1", MachineID: "machine_1", ResourceKind: "inbox_file", ResourceID: id, OperationID: "operation_inbox_1", ExpiresAt: 4102444800}
	if class == "inbox_hold" {
		claims.SessionID, claims.DeliveryClientID, claims.TransferMode, claims.MaxBytes = "delivery_1", "app_1", "automatic", 11
	}
	if class == "inbox_list" {
		claims.ResourceKind, claims.ResourceID = "inbox", "machine_1"
	}
	return claims
}

func inboxRequest(method, id string) *http.Request {
	path := inboxFilesPath + id
	if id == "" {
		path = inboxListPath
	}
	request := httptest.NewRequest(method, path, nil)
	request.Header.Set("Authorization", "Bearer single-use-proof")
	request.Header.Set(inboxOperationHeader, "operation_inbox_1")
	return request
}

func TestInboxHandlerStreamsTheFileBoundByTheCredential(t *testing.T) {
	handler, _ := inboxFixture(t, goodInboxClaims)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, inboxRequest(http.MethodGet, inboxtest.FileID("report final.pdf")))
	body, _ := io.ReadAll(recorder.Result().Body)
	if recorder.Code != http.StatusOK || string(body) != "hello inbox" || recorder.Header().Get("Content-Length") != "11" ||
		recorder.Header().Get("Content-Type") != "application/octet-stream" || recorder.Header().Get("X-Content-Type-Options") != "nosniff" ||
		recorder.Header().Get("Content-Disposition") != "attachment; filename*=UTF-8''report%20final.pdf" {
		t.Fatalf("status=%d headers=%v body=%q", recorder.Code, recorder.Header(), body)
	}
}

// A phone on a flaky network resumes a download: Range continues it while If-Range names the file it started on, and
// a file that changed meanwhile is sent whole again.
func TestInboxHandlerResumesADownload(t *testing.T) {
	handler, root := inboxFixture(t, goodInboxClaims)
	id := inboxtest.FileID("report final.pdf")
	get := func(headers map[string]string) (*httptest.ResponseRecorder, string) {
		request := inboxRequest(http.MethodGet, id)
		for k, v := range headers {
			request.Header.Set(k, v)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		body, _ := io.ReadAll(recorder.Result().Body)
		return recorder, string(body)
	}
	whole, _ := get(nil)
	etag := whole.Header().Get("ETag")
	if etag == "" || whole.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("a download names its version and offers ranges: %v", whole.Header())
	}
	part, body := get(map[string]string{"Range": "bytes=6-", "If-Range": etag})
	if part.Code != http.StatusPartialContent || body != "inbox" || part.Header().Get("Content-Range") != "bytes 6-10/11" || part.Header().Get("Content-Length") != "5" {
		t.Fatalf("resume: status=%d headers=%v body=%q", part.Code, part.Header(), body)
	}
	if err := os.WriteFile(filepath.Join(root, "report final.pdf"), []byte("HELLO INBOX!"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, body := get(map[string]string{"Range": "bytes=6-", "If-Range": etag})
	if changed.Code != http.StatusOK || body != "HELLO INBOX!" {
		t.Fatalf("a changed file is sent whole: status=%d body=%q", changed.Code, body)
	}
	if past, _ := get(map[string]string{"Range": "bytes=99-"}); past.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("a range past the end: status=%d", past.Code)
	}
}

// The download is announced under a name every OS's browser keeps as it is (the Inbox keeps the original).
func TestInboxHandlerAnnouncesAPortableDownloadName(t *testing.T) {
	for name, want := range map[string]string{"trail.": "trail_", "CON.txt": "_CON.txt", "a:b.txt": "a_b.txt"} {
		t.Run(name, func(t *testing.T) {
			handler, _ := inboxFixtureWithFile(t, name, goodInboxClaims)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, inboxRequest(http.MethodGet, inboxtest.FileID(name)))
			if got := recorder.Header().Get("Content-Disposition"); recorder.Code != http.StatusOK || got != "attachment; filename*=UTF-8''"+want {
				t.Fatalf("%q: status=%d disposition=%q, want %q", name, recorder.Code, got, want)
			}
		})
	}
}

// storedAs reports whether root holds a file named exactly name.
func storedAs(root, name string) bool {
	entries, _ := os.ReadDir(root)
	for _, entry := range entries {
		if entry.Name() == name {
			return true
		}
	}
	return false
}

func TestInboxHandlerDeletesOneFile(t *testing.T) {
	handler, root := inboxFixture(t, goodInboxClaims)
	id := inboxtest.FileID("report final.pdf")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, inboxRequest(http.MethodDelete, id))
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if _, err := os.Stat(filepath.Join(root, "report final.pdf")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file still present: %v", err)
	}
	again := httptest.NewRecorder()
	handler.ServeHTTP(again, inboxRequest(http.MethodDelete, id))
	if again.Code != http.StatusNotFound || !strings.Contains(again.Body.String(), "inbox_file_not_found") {
		t.Fatalf("second delete: %d %s", again.Code, again.Body.String())
	}
}

// Sending an Inbox file to a phone: the machine keeps a copy that only that app may collect, for the retention period,
// however many wait already, and the file stays in the Inbox.
func TestInboxHandlerHoldsAFileForAnApp(t *testing.T) {
	root := inboxtest.Key(t, t.TempDir())
	durable, err := store.Open(t.Context(), store.Config{Root: filepath.Join(root, "state")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = durable.Close() })
	now := time.Now()
	service, err := filetransfer.New(filetransfer.Config{Root: filepath.Join(root, "files"), LocalMachineID: "machine_1", Store: durable, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	delivery := ""
	handler, inboxRoot := inboxFixtureHolding(t, "report final.pdf", service, func(id, class string) auth.Claims {
		claims := goodInboxClaims(id, class)
		claims.SessionID = delivery
		return claims
	})
	id := inboxtest.FileID("report final.pdf")
	for _, delivery = range []string{"delivery_1", "delivery_2", "delivery_3"} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, inboxRequest(http.MethodPost, id))
		if recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != `{"size":11}` {
			t.Fatalf("%s: status=%d body=%s", delivery, recorder.Code, recorder.Body)
		}
	}
	now = now.Add(24 * time.Hour) // a phone opened the next day still collects
	if err := service.CleanupExpired(t.Context()); err != nil {
		t.Fatal(err)
	}
	held, err := service.Pending(t.Context(), "app_1", "delivery_2", 10)
	if err != nil || len(held) != 1 || held[0].Basename != "report final.pdf" || held[0].Size != 11 {
		t.Fatalf("held = %+v, %v", held, err)
	}
	content, _, err := service.OpenContent(t.Context(), held[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	defer content.Close()
	if data, _ := io.ReadAll(content); string(data) != "hello inbox" {
		t.Fatalf("held content = %q", data)
	}
	if other, err := service.Pending(t.Context(), "app_2", "delivery_2", 10); err != nil || len(other) != 0 {
		t.Fatalf("another app sees %+v, %v", other, err)
	}
	if !storedAs(inboxRoot, "report final.pdf") {
		t.Fatal("the file left the Inbox")
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, inboxRequest(http.MethodPost, inboxtest.FileID("missing.txt")))
	if recorder.Code == http.StatusOK {
		t.Fatal("a file the credential does not name was held")
	}
}

// A copy that outlasts the request goes on, and asking again under the same delivery finds it.
func TestInboxHandlerHoldsAFileLongerThanARequest(t *testing.T) {
	answer := inboxHoldAnswer
	t.Cleanup(func() { inboxHoldAnswer = answer })
	root := inboxtest.Key(t, t.TempDir())
	durable, err := store.Open(t.Context(), store.Config{Root: filepath.Join(root, "state")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = durable.Close() })
	copying := make(chan struct{})
	service, err := filetransfer.New(filetransfer.Config{Root: filepath.Join(root, "files"), LocalMachineID: "machine_1", Store: durable, FreeSpace: func(string) (uint64, error) {
		<-copying
		return 1 << 40, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	handler, _ := inboxFixtureHolding(t, "large.bin", service, func(id, class string) auth.Claims {
		claims := goodInboxClaims(id, class)
		claims.SessionID = "delivery_1"
		return claims
	})
	for _, want := range []int{http.StatusAccepted, http.StatusAccepted, http.StatusOK, http.StatusOK} {
		inboxHoldAnswer = 10 * time.Millisecond
		if want == http.StatusOK {
			inboxHoldAnswer = time.Minute
			select {
			case <-copying:
			default:
				close(copying)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, inboxRequest(http.MethodPost, inboxtest.FileID("large.bin")).WithContext(ctx))
		cancel() // each request ends, the copy does not
		if recorder.Code != want {
			t.Fatalf("status=%d body=%s, want %d", recorder.Code, recorder.Body, want)
		}
	}
	if held, err := service.Pending(t.Context(), "app_1", "delivery_1", 10); err != nil || len(held) != 1 {
		t.Fatalf("held = %+v, %v, want one copy", held, err)
	}
}

// A file over the server's limit for this send is refused before the machine copies any of it.
func TestInboxHandlerHoldsNothingOverTheSignedLimit(t *testing.T) {
	root := inboxtest.Key(t, t.TempDir())
	durable, err := store.Open(t.Context(), store.Config{Root: filepath.Join(root, "state")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = durable.Close() })
	service, err := filetransfer.New(filetransfer.Config{Root: filepath.Join(root, "files"), LocalMachineID: "machine_1", Store: durable})
	if err != nil {
		t.Fatal(err)
	}
	for limit, want := range map[int64]int{10: http.StatusRequestEntityTooLarge, 0: http.StatusForbidden} {
		handler, _ := inboxFixtureHolding(t, "report final.pdf", service, func(id, class string) auth.Claims {
			claims := goodInboxClaims(id, class)
			claims.MaxBytes = limit
			return claims
		})
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, inboxRequest(http.MethodPost, inboxtest.FileID("report final.pdf")))
		if recorder.Code != want {
			t.Errorf("limit %d: status=%d body=%s, want %d", limit, recorder.Code, recorder.Body, want)
		}
	}
	if left, err := os.ReadDir(filepath.Join(root, "files")); err != nil || len(left) != 0 {
		t.Fatalf("the spool holds %v, %v", left, err)
	}
}

func TestInboxHandlerRefusesAnythingTheCredentialDoesNotBind(t *testing.T) {
	id := inboxtest.FileID("report final.pdf")
	for name, claims := range map[string]func(string, string) auth.Claims{
		"other file": func(_, class string) auth.Claims { c := goodInboxClaims(inboxtest.FileID("other"), class); return c },
		"other operation": func(id, class string) auth.Claims {
			c := goodInboxClaims(id, class)
			c.OperationID = "operation_other_9"
			return c
		},
		"other machine": func(id, class string) auth.Claims {
			c := goodInboxClaims(id, class)
			c.MachineID = "machine_2"
			return c
		},
		"wrong class": func(id, _ string) auth.Claims { return goodInboxClaims(id, "tunnel_create") },
		"wrong resource": func(id, class string) auth.Claims {
			c := goodInboxClaims(id, class)
			c.ResourceKind = "tunnel"
			return c
		},
		"no actor": func(id, class string) auth.Claims { c := goodInboxClaims(id, class); c.ActorID = ""; return c },
	} {
		handler, root := inboxFixture(t, claims)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, inboxRequest(http.MethodDelete, id))
		if recorder.Code != http.StatusForbidden {
			t.Errorf("%s: status=%d", name, recorder.Code)
		}
		if _, err := os.Stat(filepath.Join(root, "report final.pdf")); err != nil {
			t.Errorf("%s: file removed: %v", name, err)
		}
	}
}

func TestInboxHandlerRejectsMalformedRequests(t *testing.T) {
	handler, _ := inboxFixture(t, goodInboxClaims)
	id := inboxtest.FileID("report final.pdf")
	missingToken := inboxRequest(http.MethodGet, id)
	missingToken.Header.Del("Authorization")
	badOperation := inboxRequest(http.MethodGet, id)
	badOperation.Header.Set(inboxOperationHeader, "short")
	wrongToken := inboxRequest(http.MethodGet, id)
	wrongToken.Header.Set("Authorization", "Bearer something-else")
	for name, tc := range map[string]struct {
		request *http.Request
		status  int
	}{
		"bad id":          {inboxRequest(http.MethodGet, "../etc/passwd"), http.StatusNotFound},
		"post":            {inboxRequest(http.MethodPost, id), http.StatusMethodNotAllowed},
		"no bearer":       {missingToken, http.StatusUnauthorized},
		"unknown token":   {wrongToken, http.StatusUnauthorized},
		"bad operation":   {badOperation, http.StatusBadRequest},
		"unknown file id": {inboxRequest(http.MethodGet, inboxtest.FileID("missing")), http.StatusForbidden},
	} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, tc.request)
		if recorder.Code != tc.status {
			t.Errorf("%s: status=%d want %d", name, recorder.Code, tc.status)
		}
	}
}

func TestInboxHandlerHonoursTheCapabilityGate(t *testing.T) {
	root := inboxtest.Key(t, t.TempDir())
	handler, err := NewInboxHandler(InboxHandlerConfig{
		MachineID: "machine_1", InboxPath: func() (string, error) { return root, nil }, Capabilities: capabilitiesOff{}, Native: true,
		Authorizer: func(string) (Authorizer, error) {
			return authorizerFunc(func(_ context.Context, frame protocol.Frame) (Authorization, error) {
				return Authorization{MachineID: "machine_1", Value: goodInboxClaims(inboxtest.FileID("a"), "inbox_read")}, nil
			}), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, inboxRequest(http.MethodGet, inboxtest.FileID("a")))
	if recorder.Code != http.StatusConflict {
		t.Fatalf("status=%d", recorder.Code)
	}
}

func TestInboxHandlerListsTheInboxLive(t *testing.T) {
	handler, root := inboxFixture(t, goodInboxClaims)
	if err := os.WriteFile(filepath.Join(root, "second.txt"), []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".env", ".paperboat-receipts.json", ".paperboat-links.json"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, inboxRequest(http.MethodGet, ""))
	var answer struct {
		Total int `json:"total"`
		Items []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Size int64  `json:"size"`
		} `json:"items"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || recorder.Code != http.StatusOK || answer.Total != 3 || len(answer.Items) != 3 || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status=%d body=%s err=%v", recorder.Code, recorder.Body.String(), err)
	}
	names := map[string]int64{}
	for _, item := range answer.Items {
		names[item.Name] = item.Size
		if item.ID != inboxtest.FileID(item.Name) {
			t.Errorf("id of %s = %s", item.Name, item.ID)
		}
	}
	if names["report final.pdf"] != 11 || names["second.txt"] != 1 || names[".env"] != 2 {
		t.Fatalf("items = %v", names)
	}
}

func TestInboxHandlerListNeedsItsOwnCredential(t *testing.T) {
	for name, claims := range map[string]func(string, string) auth.Claims{
		"read credential": func(id, _ string) auth.Claims { return goodInboxClaims(id, "inbox_read") },
		"other machine": func(id, class string) auth.Claims {
			c := goodInboxClaims(id, class)
			c.ResourceID = "machine_2"
			return c
		},
		"file resource": func(id, class string) auth.Claims {
			c := goodInboxClaims(id, class)
			c.ResourceKind = "inbox_file"
			return c
		},
		"another operation id": func(id, class string) auth.Claims {
			c := goodInboxClaims(id, class)
			c.OperationID = "operation_other_9"
			return c
		},
	} {
		handler, _ := inboxFixture(t, claims)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, inboxRequest(http.MethodGet, ""))
		if recorder.Code != http.StatusForbidden {
			t.Errorf("%s: status=%d", name, recorder.Code)
		}
	}
	handler, _ := inboxFixture(t, goodInboxClaims)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, inboxRequest(http.MethodDelete, ""))
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Errorf("delete of the collection: status=%d", recorder.Code)
	}
}

func TestInboxDispositionNameEncodesForAnExtendedFilename(t *testing.T) {
	for name, want := range map[string]string{
		"report final.pdf": "report%20final.pdf",
		"résumé (1).txt":   "r%C3%A9sum%C3%A9%20%281%29.txt",
		"a;b=c'd.txt":      "a%3Bb%3Dc%27d.txt",
	} {
		if got := inboxDispositionName(name); got != want {
			t.Errorf("%q -> %q, want %q", name, got, want)
		}
	}
}

// The app reaches its machine only directly or relayed: the native file_transfer stream serves the Inbox with the same
// single-use credentials the edge route takes, and everything else still goes to file transfers.
func TestNativeFilesHandlerServesTheInboxOnTheTransferStream(t *testing.T) {
	inboxHandler, _ := inboxFixture(t, goodInboxClaims)
	refusing, _ := inboxFixture(t, func(id, _ string) auth.Claims {
		claims := goodInboxClaims(id, "inbox_list")
		claims.CredentialClass = "file_transfer" // a send or collection credential
		return claims
	})
	transfers := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("X-Served-By", "transfers")
		writer.WriteHeader(http.StatusNoContent)
	})
	roundTrip := func(handler http.Handler, method, id, path string) (*http.Response, string) {
		t.Helper()
		serverConn, clientConn := net.Pipe()
		defer clientConn.Close()
		go func() {
			_ = ServeHTTPConnection(context.Background(), serverConn, NativeFilesHandler(transfers, handler))
		}()
		request := inboxRequest(method, id)
		if path != "" {
			request = httptest.NewRequest(method, path, nil)
		}
		request.RequestURI = ""
		if err := request.Write(clientConn); err != nil {
			t.Fatal(err)
		}
		response, err := http.ReadResponse(bufio.NewReader(clientConn), request)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		return response, string(body)
	}
	if response, body := roundTrip(inboxHandler, http.MethodGet, "", ""); response.StatusCode != http.StatusOK || !strings.Contains(body, `"name":"report final.pdf"`) {
		t.Fatalf("list: status=%d body=%s", response.StatusCode, body)
	}
	if response, body := roundTrip(inboxHandler, http.MethodGet, inboxtest.FileID("report final.pdf"), ""); response.StatusCode != http.StatusOK || body != "hello inbox" {
		t.Fatalf("read: status=%d body=%q", response.StatusCode, body)
	}
	if response, _ := roundTrip(inboxHandler, http.MethodGet, "", "/v1/file-transfers/pending"); response.Header.Get("X-Served-By") != "transfers" {
		t.Fatalf("transfer route went elsewhere: %v", response.Header)
	}
	if response, body := roundTrip(refusing, http.MethodGet, "", ""); response.StatusCode != http.StatusForbidden {
		t.Fatalf("a file-transfer credential listed the Inbox: status=%d body=%s", response.StatusCode, body)
	}
}

// Through the edge the control plane learns one file's size: no name in any header, no byte, no listing, no delete,
// whatever credential it holds.
func TestInboxHandlerGivesTheControlPlaneOnlyASize(t *testing.T) {
	handler, root := inboxFixtureHolding(t, "report final.pdf", nil, goodInboxClaims)
	id := inboxtest.FileID("report final.pdf")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, inboxRequest(http.MethodHead, id))
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Length") != "11" || recorder.Body.Len() != 0 {
		t.Fatalf("size: status=%d headers=%v body=%q", recorder.Code, recorder.Header(), recorder.Body)
	}
	for name, values := range recorder.Header() {
		if strings.Contains(strings.Join(values, " "), "report") {
			t.Fatalf("header %s names the file: %v", name, values)
		}
	}
	for name, request := range map[string]*http.Request{"list": inboxRequest(http.MethodGet, ""), "read": inboxRequest(http.MethodGet, id), "delete": inboxRequest(http.MethodDelete, id)} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusMethodNotAllowed || strings.Contains(recorder.Body.String(), "report") {
			t.Errorf("%s: status=%d body=%s", name, recorder.Code, recorder.Body)
		}
	}
	if !storedAs(root, "report final.pdf") {
		t.Fatal("the file left the Inbox")
	}
}

func TestInboxHandlerListsAndReadsInsideAFolder(t *testing.T) {
	asked := inboxtest.FileID("project") // the id each credential is bound to
	handler, root := newInboxFixture(t, "report final.pdf", InboxHandlerConfig{Native: true, Archive: (&Dispatcher{}).InboxArchive},
		func(_, class string) auth.Claims { return goodInboxClaims(asked, class) })
	if err := os.MkdirAll(filepath.Join(root, "project", "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"src/a b.txt": "inside", ".env": "secret"} {
		if err := os.WriteFile(filepath.Join(root, "project", filepath.FromSlash(name)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	linked := os.Symlink(".env", filepath.Join(root, "project", "link.txt")) == nil // Windows may refuse links
	ask := func(method, id, query string, headers ...string) *httptest.ResponseRecorder {
		asked = id
		request := inboxRequest(method, id)
		request.URL.RawQuery = query
		for i := 0; i+1 < len(headers); i += 2 {
			request.Header.Set(headers[i], headers[i+1])
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}
	list := func(id string) inboxListing {
		t.Helper()
		got := ask(http.MethodGet, id, "folder")
		var listing inboxListing
		if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &listing) != nil {
			t.Fatalf("list: %d %s", got.Code, got.Body)
		}
		return listing
	}
	project := inboxtest.FileID("project")
	top := list(project)
	if top.Total != 2 || top.Items[0].Name != "src" || !top.Items[0].Folder || top.Items[1].Name != ".env" || top.LeftOut != linked {
		t.Fatalf("top: %+v", top)
	}
	src := list(top.Items[0].ID)
	if src.Total != 1 || src.Items[0].Name != "a b.txt" || src.LeftOut {
		t.Fatalf("src: %+v", src)
	}
	file := src.Items[0].ID
	if got := ask(http.MethodGet, file, ""); got.Code != http.StatusOK || got.Body.String() != "inside" {
		t.Fatalf("file: %d %s", got.Code, got.Body)
	}
	if got := ask(http.MethodGet, file, "folder"); got.Code != http.StatusNotFound {
		t.Errorf("a file listed: %d %s", got.Code, got.Body)
	}

	if got := ask(http.MethodGet, top.Items[1].ID, ""); got.Code != http.StatusOK || got.Body.String() != "secret" {
		t.Fatalf(".env: %d %s", got.Code, got.Body)
	}

	// The folder itself is its zip, continued as a file is.
	whole := ask(http.MethodGet, project, "")
	body := whole.Body.Bytes()
	etag := whole.Header().Get("ETag")
	if whole.Code != http.StatusOK || etag == "" || whole.Header().Get("Content-Disposition") != "attachment; filename*=UTF-8''project.zip" || whole.Header().Get("Content-Length") != strconv.Itoa(len(body)) {
		t.Fatalf("zip: %d %v", whole.Code, whole.Header())
	}
	archive, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil || len(archive.File) != 4 || archive.File[1].Name != "project/.env" || archive.File[3].Name != "project/src/a b.txt" {
		t.Fatalf("zip: %v", err)
	}
	if part := ask(http.MethodGet, project, "", "Range", "bytes=20-", "If-Range", etag); part.Code != http.StatusPartialContent || !bytes.Equal(part.Body.Bytes(), body[20:]) {
		t.Fatalf("resumed zip: %d %v", part.Code, part.Header())
	}
	if other := ask(http.MethodGet, project, "", "Range", "bytes=20-", "If-Range", `"other"`); other.Code != http.StatusOK || !bytes.Equal(other.Body.Bytes(), body) {
		t.Fatalf("another version is sent whole: %d", other.Code)
	}
	if got := ask(http.MethodDelete, project, ""); got.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", got.Code, got.Body)
	}
	if _, err := os.Stat(filepath.Join(root, "project")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("still there: %v", err)
	}
}

// The receipt journal and the share links' paths are Paperboat's own: no credential reaches them, whatever id it names.
func TestInboxHandlerNeverGivesPaperboatsOwnFiles(t *testing.T) {
	asked := ""
	handler, root := newInboxFixture(t, "report final.pdf", InboxHandlerConfig{Native: true, Archive: (&Dispatcher{}).InboxArchive},
		func(_, class string) auth.Claims { return goodInboxClaims(asked, class) })
	for _, name := range []string{".paperboat-receipts.json", ".paperboat-links.json"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		asked = inboxtest.FileID(name)
		for _, tc := range []struct{ method, query string }{{http.MethodGet, ""}, {http.MethodGet, "folder"}, {http.MethodDelete, ""}} {
			request := inboxRequest(tc.method, asked)
			request.URL.RawQuery = tc.query
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusNotFound || !storedAs(root, name) {
				t.Errorf("%s %s?%s: %d %s", tc.method, name, tc.query, recorder.Code, recorder.Body)
			}
		}
	}
}

func TestInboxHandlerSendsOnForThePersonTheCredentialNames(t *testing.T) {
	file := "report final.pdf"
	var got []machinechannel.Request
	refusal := ""
	send := func(user, _ string, request machinechannel.Request) (machinechannel.InboxSend, string) {
		if user != "actor_1" {
			t.Errorf("user = %q", user)
		}
		got = append(got, request)
		return machinechannel.InboxSend{State: machinechannel.InboxSendSending, Sent: 1, Size: 11}, refusal
	}
	ask := func(handler http.Handler, body string) *httptest.ResponseRecorder {
		request := inboxRequest(http.MethodPost, inboxtest.FileID(file))
		request.Body = io.NopCloser(strings.NewReader(body))
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}
	body := `{"send_id":"send-0123456789abcdef","machine_id":"machine_2","holder_id":"machine_3","remove":true,"poll":true}`
	native, _ := newInboxFixture(t, file, InboxHandlerConfig{Native: true, Send: send}, goodInboxClaims)
	if answer := ask(native, body); answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), `"state":"sending"`) {
		t.Fatalf("send: %d %s", answer.Code, answer.Body)
	}
	if want := (machinechannel.Request{FileID: inboxtest.FileID(file), SendID: "send-0123456789abcdef", MachineID: "machine_2", HolderID: "machine_3", Remove: true, Poll: true}); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("asked %+v", got)
	}
	if answer := ask(native, "not json"); answer.Code != http.StatusBadRequest || len(got) != 1 {
		t.Errorf("no body: %d", answer.Code)
	}
	refusal = "not_found_or_forbidden"
	if answer := ask(native, body); answer.Code != http.StatusNotFound || !strings.Contains(answer.Body.String(), refusal) {
		t.Errorf("a forgotten send: %d %s", answer.Code, answer.Body)
	}
	// A credential to read sends nothing, and the control plane's route through an edge has no send.
	reads, _ := newInboxFixture(t, file, InboxHandlerConfig{Native: true, Send: send}, func(id, _ string) auth.Claims { return goodInboxClaims(id, "inbox_read") })
	edge, _ := newInboxFixture(t, file, InboxHandlerConfig{Send: send}, goodInboxClaims)
	got = nil
	if answer := ask(reads, body); answer.Code != http.StatusForbidden {
		t.Errorf("a read credential: %d", answer.Code)
	}
	if answer := ask(edge, body); answer.Code != http.StatusMethodNotAllowed || len(got) != 0 {
		t.Errorf("through an edge: %d, %d sends", answer.Code, len(got))
	}
}
