//go:build linux

package appcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	hostauth "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	hostserver "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox/inboxtest"
)

// apiPlatform keeps secrets, so the core holds a real saved sign-in.
type apiPlatform struct {
	eventPlatform
	mu      sync.Mutex
	secrets map[string]string
}

func (p *apiPlatform) SecretGet(ref string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.secrets[ref], nil
}

func (p *apiPlatform) SecretSet(ref, value string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.secrets[ref] = value
	return nil
}

func (p *apiPlatform) SecretDelete(ref string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.secrets, ref)
	return nil
}

// toServer sends every request for api.example.test to the test server.
type toServer struct{ addr string }

func (s toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Host, r.URL.Scheme, r.URL.Host = r.URL.Host, "http", s.addr
	return http.DefaultTransport.RoundTrip(r)
}

// apiCore is a signed-in core (account acct_me) whose server is handler.
func apiCore(t *testing.T, handler http.HandlerFunc) (*Core, *apiPlatform) {
	t.Helper()
	p := &apiPlatform{eventPlatform: eventPlatform{events: make(chan map[string]any, 1024)}, secrets: map[string]string{}}
	c, err := New(t.TempDir(), "https://api.example.test", "Test device", p)
	if err != nil {
		t.Fatal(err)
	}
	// Runs after Close and before the directory goes: the renewal a 401 starts (confirmSignedOut) may still write there.
	var signedIn *session
	t.Cleanup(func() {
		for signedIn != nil && signedIn.confirming.Load() {
			time.Sleep(time.Millisecond)
		}
	})
	t.Cleanup(c.Close)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	c.http = &http.Client{Transport: toServer{server.Listener.Addr().String()}, Timeout: 10 * time.Second}
	profile := config.Profile{Version: config.ProfileVersion, Issuer: c.issuer, CLIClientSessionID: "cli_1", MachineID: "machine_1", Account: config.Account{ID: "acct_me"},
		AccessExpiresAt: time.Now().Add(time.Hour)} // Save keeps the profile's expiry, not the credential's
	if err := c.store.Save(profile, config.Credential{AccessToken: "a", RefreshToken: "r", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	c.session = &session{profile: profile, source: (&auth.Source{Store: c.store, Issuer: c.issuer}).WithContext(c.lifetime), issuer: c.issuer}
	signedIn = c.session
	return c, p
}

func refuse(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `{"error":{"code":"`+code+`","message":"refused"}}`)
}

func call(t *testing.T, c *Core, method, args string) map[string]any {
	t.Helper()
	out, err := c.Call(method, args)
	if err != nil {
		t.Fatalf("%s %s: %v", method, args, err)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func callCode(c *Core, method, args string) string {
	_, err := c.Call(method, args)
	if err == nil {
		return ""
	}
	var shown struct{ Code string }
	_ = json.Unmarshal([]byte(err.Error()), &shown)
	return shown.Code
}

func TestInboxNameNeverLeavesTheInbox(t *testing.T) {
	for in, want := range map[string]string{
		"report.pdf":            "report.pdf",
		"../../etc/passwd":      "passwd",
		"/etc/passwd":           "passwd",
		`C:\Users\me\notes.txt`: "notes.txt",
		"a\x00b":                "a_b",
		".env":                  ".env",
		"dir/.env":              ".env",
		".":                     "file",
		"..":                    "file",
		"...":                   ".._",
		"":                      "file",
		"dir/":                  "file",
		"bad\xffname":           "bad_name",
	} {
		if got := inboxName(in); got != want {
			t.Errorf("inboxName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := inboxName(strings.Repeat("é", 300)); len(got) > 255 || got == "" {
		t.Errorf("a 600 byte name became %d bytes", len(got))
	}
}

// nativeMachine is a machine the app reaches the way it does on a phone: the server signs only the native grant (any
// other route, an edge one included, fails the test) and the stream it grants reaches the machine over a pipe, as the
// direct or relayed path does.
type nativeMachine struct {
	grants  atomic.Int32 // the server's grant calls
	streams atomic.Int32 // native streams opened
	ended   atomic.Int32 // stream leases released
	refusal atomic.Value // "status code": the server refuses the grant
	dialErr atomic.Value // error: the native stream cannot be opened
	server  atomic.Value // http.HandlerFunc: answers the other routes a test expects
}

// machineCore is apiCore with machine behind the native stream. Each request to it must carry the credential the
// server signed for exactly that operation (token "operation:file id").
func machineCore(t *testing.T, machine http.HandlerFunc) (*Core, *apiPlatform, *nativeMachine) {
	t.Helper()
	m := &nativeMachine{}
	m.refusal.Store("")
	c, p := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		if server, _ := m.server.Load().(http.HandlerFunc); server != nil && r.URL.Path != "/v1/machines/mch_1/inbox/native" {
			server(w, r)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/machines/mch_1/inbox/native" || r.Header.Get("Authorization") != "Bearer a" {
			t.Errorf("the app called %s %s: the Inbox goes to the machine, never through the server or an edge", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		m.grants.Add(1)
		if refusal := m.refusal.Load().(string); refusal != "" {
			status, code, _ := strings.Cut(refusal, " ")
			n, _ := strconv.Atoi(status)
			refuse(w, n, code)
			return
		}
		var body struct {
			Operation string   `json:"operation"`
			FileIDs   []string `json:"file_ids"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Operation == "list" {
			body.FileIDs = []string{""}
		}
		credentials := []api.MachineInboxCredential{}
		for _, id := range body.FileIDs {
			credentials = append(credentials, api.MachineInboxCredential{FileID: id, OperationID: "inbox-" + body.Operation + "-" + id, Token: body.Operation + ":" + id, ExpiresAt: time.Now().Add(time.Minute)})
		}
		stream := json.RawMessage(`{"delivery_id":"inbox_1","environment_id":"env_1","machine_generation":3,"descriptor":{"source_machine_id":"mch_1","destination_machine_id":"machine_1","auth":{"method":"bearer","token":"stream-token","expires_at":"2099-01-01T00:00:00Z","scopes":["file:transfer"],"access_session_id":"session_1"}}}`)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"stream": stream, "credentials": credentials}})
	})
	checked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strings.CutPrefix(r.URL.Path, "/v1/inbox-files")
		id = strings.TrimPrefix(id, "/")
		operation := map[string]string{http.MethodGet: "read", http.MethodDelete: "delete", http.MethodPost: "send"}[r.Method]
		if id == "" {
			operation = "list"
		}
		if r.Header.Get("Authorization") != "Bearer "+operation+":"+id || r.Header.Get("X-Paperboat-Operation-Id") != "inbox-"+operation+"-"+id {
			t.Errorf("%s %s carried %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		machine(w, r)
	})
	saved := openInboxStream
	openInboxStream = func(_ context.Context, _ *session, machineID string, grant api.AppDeliveryGrant) (func(context.Context) (net.Conn, error), func() error, error) {
		if machineID != "mch_1" || grant.Descriptor.Auth.Token != "stream-token" || grant.Descriptor.Auth.AccessSessionID != "session_1" || grant.MachineGeneration != 3 {
			t.Errorf("stream to %s with %+v", machineID, grant)
		}
		if err, _ := m.dialErr.Load().(error); err != nil {
			return nil, nil, err
		}
		return func(context.Context) (net.Conn, error) {
				m.streams.Add(1)
				serverConn, clientConn := net.Pipe()
				go func() { _ = hostserver.ServeHTTPConnection(context.Background(), serverConn, checked) }()
				return clientConn, nil
			}, func() error {
				m.ended.Add(1)
				return nil
			}, nil
	}
	t.Cleanup(func() { openInboxStream = saved })
	return c, p, m
}

func inboxList(w http.ResponseWriter, total int, items ...string) {
	_, _ = io.WriteString(w, `{"total":`+strconv.Itoa(total)+`,"items":[`+strings.Join(items, ",")+`]}`)
}

func TestMachineInboxFiltersByNameAndSaysWhenTruncated(t *testing.T) {
	c, _, m := machineCore(t, func(w http.ResponseWriter, r *http.Request) {
		inboxList(w, 250, `{"id":"0123456789abcdef","name":"Report.pdf","size":5,"received_at":"2026-12-01T10:00:00Z","sender_name":"Ana","sender_machine":"laptop"}`,
			`{"id":"fedcba9876543210","name":"photo.jpg","size":9,"received_at":"2026-12-01T09:00:00Z"}`)
	})
	out := call(t, c, "machines.inbox", `{"machineId":"mch_1","q":"REP"}`)
	items := out["items"].([]any)
	if len(items) != 1 || out["total"] != float64(250) || out["truncated"] != true {
		t.Fatalf("machines.inbox = %v", out)
	}
	row := items[0].(map[string]any)
	if row["id"] != "0123456789abcdef" || row["name"] != "Report.pdf" || row["size"] != float64(5) || row["receivedAt"] != "2026-12-01T10:00:00Z" || row["from"] != "Ana on laptop" {
		t.Fatalf("row = %v", row)
	}
	if m.grants.Load() != 1 || m.streams.Load() != 1 || m.ended.Load() != 1 {
		t.Fatalf("grants=%d streams=%d ended=%d, want one each", m.grants.Load(), m.streams.Load(), m.ended.Load())
	}
	for _, args := range []string{`{}`, `{"machineId":"mch_1","q":"` + strings.Repeat("a", 161) + `"}`, `{"machineId":"mch_1","q":"a\u0000b"}`} {
		if code := callCode(c, "machines.inbox", args); code != "invalid_request" {
			t.Errorf("machines.inbox %s = %q, want invalid_request", args, code)
		}
	}
}

// The real host Inbox handler behind the native file stream lists, serves and deletes with no edge anywhere: the
// server's only part is the grant.
func TestMachineInboxNeedsNoEdge(t *testing.T) {
	root := inboxtest.Key(t, t.TempDir())
	if err := os.WriteFile(filepath.Join(root, "report.pdf"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	id := inboxtest.FileID("report.pdf")
	host, err := hostserver.NewInboxHandler(hostserver.InboxHandlerConfig{Native: true, MachineID: "mch_1", InboxPath: func() (string, error) { return root, nil },
		Authorizer: func(token string) (hostserver.Authorizer, error) {
			operation, fileID, _ := strings.Cut(token, ":")
			claims := hostauth.Claims{CredentialClass: "inbox_" + operation, Subject: "acct_me", ActorID: "acct_me", AccountID: "acct_me", MachineID: "mch_1",
				ResourceKind: "inbox_file", ResourceID: fileID, OperationID: "inbox-" + operation + "-" + fileID, ExpiresAt: time.Now().Add(time.Minute).Unix()}
			if operation == "list" {
				claims.ResourceKind, claims.ResourceID = "inbox", "mch_1"
			}
			return hostAuthorizer{claims}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	c, p, _ := machineCore(t, hostserver.NativeFilesHandler(http.NotFoundHandler(), host).ServeHTTP)
	if items := call(t, c, "machines.inbox", `{"machineId":"mch_1"}`)["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != id {
		t.Fatalf("items = %v", items)
	}
	call(t, c, "machines.inboxDownload", `{"machineId":"mch_1","fileId":"`+id+`","name":"report.pdf"}`)
	waitTransfer(t, &p.eventPlatform, "done")
	if data, err := os.ReadFile(filepath.Join(c.inboxDir(), "report.pdf")); err != nil || string(data) != "hello" {
		t.Fatalf("downloaded %q, %v", data, err)
	}
	if out := call(t, c, "machines.inboxDelete", `{"machineId":"mch_1","fileIds":["`+id+`"]}`); len(out["deleted"].([]any)) != 1 {
		t.Fatalf("delete = %v", out)
	}
	if _, err := os.Stat(filepath.Join(root, "report.pdf")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the file is still on the machine: %v", err)
	}
}

type hostAuthorizer struct{ claims hostauth.Claims }

func (a hostAuthorizer) Authorize(context.Context, protocol.Frame) (hostserver.Authorization, error) {
	return hostserver.Authorization{MachineID: a.claims.MachineID, Value: a.claims}, nil
}

// The server's code decides the app's code before its status does; the machine's own refusal maps by its code, and a
// stream that cannot be opened names the path, never "offline".
func TestFilesErrorsMapByTheServersCodeFirst(t *testing.T) {
	var machine atomic.Value
	machine.Store("")
	c, _, m := machineCore(t, func(w http.ResponseWriter, r *http.Request) {
		status, code, _ := strings.Cut(machine.Load().(string), " ")
		n, _ := strconv.Atoi(status)
		refuse(w, n, code)
	})
	for _, tc := range []struct {
		server, machine, want string
	}{
		{"409 machine_offline", "", "machine_offline"},
		{"503 machine_unreachable", "", "machine_unavailable"},
		{"409 machine_update_required", "", "machine_update_required"},
		{"404 user_machine_not_found", "", "not_found"},
		{"403 insufficient_scope", "", "forbidden"},
		{"500 internal_error", "", "server"},
		{"", "409 capability_disabled", "machine_unavailable"},
		{"", "503 inbox_unavailable", "machine_unavailable"},
		// Last: a 401 makes the core renew the sign-in to confirm a revocation (confirmSignedOut), and the renewal,
		// which cannot reach this test's server, holds every later call back until its retry.
		{"401 unauthenticated", "", "signed_out"},
	} {
		m.refusal.Store(tc.server)
		machine.Store(tc.machine)
		if got := callCode(c, "machines.inbox", `{"machineId":"mch_1"}`); got != tc.want {
			t.Errorf("server %q machine %q = %q, want %q", tc.server, tc.machine, got, tc.want)
		}
	}
	m.refusal.Store("")
	m.dialErr.Store(errors.New("no path"))
	if got := callCode(c, "machines.inbox", `{"machineId":"mch_1"}`); got != "network" {
		t.Errorf("a stream that cannot open = %q, want network", got)
	}
}

func TestInboxDownloadSavesUnderACleanNameAndLeavesNoTemp(t *testing.T) {
	c, p, m := machineCore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/inbox-files/0123456789abcdef" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, "hello")
	})
	args := `{"machineId":"mch_1","fileId":"0123456789abcdef","name":"../../etc/passwd"}`
	for _, want := range []string{"passwd", "passwd (2)"} {
		id := call(t, c, "machines.inboxDownload", args)["transferId"]
		done := waitTransfer(t, &p.eventPlatform, "done")
		if done["transferId"] != id || done["incoming"] != true || done["size"] != float64(5) || done["name"] != "passwd" {
			t.Fatalf("done = %v", done)
		}
		// The app opens a tapped file once it is saved, and must open the name it got, not the name it asked for.
		if done["inboxId"] != want {
			t.Fatalf("saved as %v, want %q", done["inboxId"], want)
		}
		if data, err := os.ReadFile(filepath.Join(c.inboxDir(), want)); err != nil || string(data) != "hello" {
			t.Fatalf("%s = %q, %v", want, data, err)
		}
	}
	if m.ended.Load() != m.grants.Load() {
		t.Errorf("%d stream leases released of %d", m.ended.Load(), m.grants.Load())
	}
	assertNoTemps(t, c)
	for _, bad := range []string{`{"machineId":"mch_1","fileId":"../x"}`, `{"fileId":"0123456789abcdef"}`} {
		if code := callCode(c, "machines.inboxDownload", bad); code != "invalid_request" {
			t.Errorf("machines.inboxDownload %s = %q", bad, code)
		}
	}
}

func assertNoTemps(t *testing.T, c *Core) {
	t.Helper()
	if temps, _ := filepath.Glob(filepath.Join(c.inboxDir(), ".paperboat-delivery-*")); len(temps) > 0 {
		t.Fatalf("temp files left: %v", temps)
	}
}

func inboxFiles(t *testing.T, c *Core) []string {
	t.Helper()
	entries, _ := os.ReadDir(c.inboxDir())
	var names []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	return names
}

// A hidden file is a normal file: it is saved under its own name.
func TestInboxDownloadKeepsAHiddenFilesName(t *testing.T) {
	c, p, _ := machineCore(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") })
	call(t, c, "machines.inboxDownload", `{"machineId":"mch_1","fileId":"0123456789abcdef","name":".env"}`)
	if done := waitTransfer(t, &p.eventPlatform, "done"); done["name"] != ".env" || done["inboxId"] != ".env" {
		t.Fatalf("done = %v", done)
	}
	if data, err := os.ReadFile(filepath.Join(c.inboxDir(), ".env")); err != nil || string(data) != "hello" {
		t.Fatalf(".env = %q, %v", data, err)
	}
}

func TestInboxDownloadRefusesOversizeAndFullDisk(t *testing.T) {
	c, p, _ := machineCore(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "3221225472")
		w.WriteHeader(http.StatusOK)
	})
	args := `{"machineId":"mch_1","fileId":"0123456789abcdef","name":"big.iso"}`
	call(t, c, "machines.inboxDownload", args)
	if failed := waitTransfer(t, &p.eventPlatform, "failed"); !strings.Contains(failed["message"].(string), "2 GiB") {
		t.Errorf("a 3 GiB file: failed = %v", failed)
	}
	cancelAll(t, c)
	c2, p2, _ := machineCore(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "hello") })
	saved := availableSpace
	availableSpace = func(string) (uint64, error) { return freeReserve + 2, nil }
	t.Cleanup(func() { availableSpace = saved })
	call(t, c2, "machines.inboxDownload", args)
	if failed := waitTransfer(t, &p2.eventPlatform, "failed"); !strings.Contains(failed["message"].(string), "no room") {
		t.Errorf("full disk: failed = %v", failed)
	}
	cancelAll(t, c2)
	for _, core := range []*Core{c, c2} {
		if names := inboxFiles(t, core); len(names) != 0 {
			t.Fatalf("Inbox = %v", names)
		}
		assertNoTemps(t, core)
	}
}

// cancelAll waits for every runner to stop and drops the kept failed transfers.
func cancelAll(t *testing.T, c *Core) {
	t.Helper()
	c.mu.Lock()
	ids := []string{}
	for id := range c.transfers {
		ids = append(ids, id)
	}
	c.mu.Unlock()
	for _, id := range ids {
		idle(t, c, id)
		call(t, c, "files.cancel", `{"transferId":"`+id+`"}`)
	}
}

func TestInboxDownloadCancelRemovesTheTempAndRetryStartsOver(t *testing.T) {
	var calls atomic.Int32
	c, p, m := machineCore(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			_, _ = io.WriteString(w, "hello")
			return
		}
		w.Header().Set("Content-Length", "1000")
		_, _ = io.WriteString(w, "partial")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	m.refusal.Store("409 machine_offline")
	args := `{"machineId":"mch_1","fileId":"0123456789abcdef","name":"notes.txt"}`
	id := call(t, c, "machines.inboxDownload", args)["transferId"].(string)
	if failed := waitTransfer(t, &p.eventPlatform, "failed"); !strings.Contains(failed["message"].(string), "offline") {
		t.Fatalf("failed = %v", failed)
	}
	idle(t, c, id)
	if code := callCode(c, "machines.inboxDownload", args); code != "busy" {
		t.Errorf("a second download of a file waiting for Retry = %q, want busy", code)
	}
	m.refusal.Store("")
	call(t, c, "files.retry", `{"transferId":"`+id+`"}`)
	waitTransfer(t, &p.eventPlatform, "done")

	id = call(t, c, "machines.inboxDownload", args)["transferId"].(string)
	for {
		if e := waitTransfer(t, &p.eventPlatform, "sending"); e["transferId"] == id {
			break
		}
	}
	time.Sleep(50 * time.Millisecond) // the first bytes reach the temp file
	call(t, c, "files.cancel", `{"transferId":"`+id+`"}`)
	waitTransfer(t, &p.eventPlatform, "cancelled")
	assertNoTemps(t, c)
	if names := inboxFiles(t, c); len(names) != 1 || names[0] != "notes.txt" {
		t.Fatalf("Inbox = %v", names)
	}
	c.mu.Lock()
	left := len(c.transfers)
	c.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d transfers left", left)
	}
}

// resumingMachine serves content as the machine's Inbox does (Range with If-Range against etag). The first answer
// stops after cut bytes, as a flaky network does; ranges records what each request asked for.
func resumingMachine(content, etag string, cut int, ranges *[]string) http.HandlerFunc {
	var mu sync.Mutex
	var calls int
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		first := calls == 1
		*ranges = append(*ranges, r.Header.Get("Range")+" "+r.Header.Get("If-Range"))
		mu.Unlock()
		w.Header().Set("ETag", etag)
		if first {
			w.Header().Set("Content-Length", strconv.Itoa(len(content)))
			_, _ = io.WriteString(w, content[:cut])
			return // the connection ends short of the announced length
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(content))
	}
}

// Large files over a flaky network: Retry continues the download from the bytes already on the device.
func TestInboxDownloadRetryResumesFromTheKeptBytes(t *testing.T) {
	var ranges []string
	c, p, _ := machineCore(t, resumingMachine("0123456789", `"v1"`, 4, &ranges))
	args := `{"machineId":"mch_1","fileId":"0123456789abcdef","name":"big.bin"}`
	id := call(t, c, "machines.inboxDownload", args)["transferId"].(string)
	waitTransfer(t, &p.eventPlatform, "failed")
	idle(t, c, id)
	call(t, c, "files.retry", `{"transferId":"`+id+`"}`)
	done := waitTransfer(t, &p.eventPlatform, "done")
	if data, err := os.ReadFile(filepath.Join(c.inboxDir(), "big.bin")); err != nil || string(data) != "0123456789" {
		t.Fatalf("big.bin = %q, %v", data, err)
	}
	if len(ranges) != 2 || ranges[0] != " " || ranges[1] != `bytes=4- "v1"` {
		t.Errorf("requests = %q: the retry must ask for the rest of the file it started", ranges)
	}
	if done["sent"] != float64(10) {
		t.Errorf("done = %v", done)
	}
	assertNoTemps(t, c)
}

// A folder is downloaded as the zip the machine makes of it, saved as one, and resumed like any file.
func TestInboxDownloadSavesAFolderAsAZipAndResumesIt(t *testing.T) {
	var ranges []string
	c, p, _ := machineCore(t, resumingMachine("0123456789", `"v1"`, 4, &ranges))
	args := `{"machineId":"mch_1","fileId":"0123456789abcdef","name":"Photos","folder":true}`
	id := call(t, c, "machines.inboxDownload", args)["transferId"].(string)
	waitTransfer(t, &p.eventPlatform, "failed")
	idle(t, c, id)
	call(t, c, "files.retry", `{"transferId":"`+id+`"}`)
	if done := waitTransfer(t, &p.eventPlatform, "done"); done["name"] != "Photos.zip" || done["inboxId"] != "Photos.zip" {
		t.Fatalf("done = %v", done)
	}
	if data, err := os.ReadFile(filepath.Join(c.inboxDir(), "Photos.zip")); err != nil || string(data) != "0123456789" {
		t.Fatalf("Photos.zip = %q, %v", data, err)
	}
	if len(ranges) != 2 || ranges[1] != `bytes=4- "v1"` {
		t.Errorf("requests = %q", ranges)
	}
	call(t, c, "machines.inboxDownload", `{"machineId":"mch_1","fileId":"0123456789abcdef","folder":true,"name":"`+strings.Repeat("a", 300)+`"}`)
	if name := waitTransfer(t, &p.eventPlatform, "done")["name"].(string); len(name) != 255 || !strings.HasSuffix(name, "a.zip") {
		t.Errorf("a long folder name became %d bytes: %q", len(name), name)
	}
	assertNoTemps(t, c)
}

// A file that changed on the machine between attempts is downloaded whole, never joined to the old bytes.
func TestInboxDownloadRetryStartsOverWhenTheFileChanged(t *testing.T) {
	var calls atomic.Int32
	c, p, _ := machineCore(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("ETag", `"v1"`)
			w.Header().Set("Content-Length", "10")
			_, _ = io.WriteString(w, "01234")
			return
		}
		w.Header().Set("ETag", `"v2"`) // If-Range names v1: the whole file comes back
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader("ABCDEFGHIJ"))
	})
	args := `{"machineId":"mch_1","fileId":"0123456789abcdef","name":"big.bin"}`
	id := call(t, c, "machines.inboxDownload", args)["transferId"].(string)
	waitTransfer(t, &p.eventPlatform, "failed")
	idle(t, c, id)
	call(t, c, "files.retry", `{"transferId":"`+id+`"}`)
	waitTransfer(t, &p.eventPlatform, "done")
	if data, _ := os.ReadFile(filepath.Join(c.inboxDir(), "big.bin")); string(data) != "ABCDEFGHIJ" {
		t.Fatalf("big.bin = %q", data)
	}
	assertNoTemps(t, c)
}

// Cancel frees the bytes a failed download kept for its Retry.
func TestInboxDownloadCancelDropsTheKeptBytes(t *testing.T) {
	var ranges []string
	c, p, _ := machineCore(t, resumingMachine("0123456789", `"v1"`, 4, &ranges))
	args := `{"machineId":"mch_1","fileId":"0123456789abcdef","name":"big.bin"}`
	id := call(t, c, "machines.inboxDownload", args)["transferId"].(string)
	waitTransfer(t, &p.eventPlatform, "failed")
	idle(t, c, id)
	if temps, _ := filepath.Glob(filepath.Join(c.inboxDir(), ".paperboat-delivery-*")); len(temps) != 1 {
		t.Fatalf("a failed download keeps its bytes for Retry: %v", temps)
	}
	call(t, c, "files.cancel", `{"transferId":"`+id+`"}`)
	waitTransfer(t, &p.eventPlatform, "cancelled")
	assertNoTemps(t, c)
}

func TestInboxDeleteReportsEachFileAndStopsAtAMachineFailure(t *testing.T) {
	var broken atomic.Bool
	var calls atomic.Int32
	c, _, m := machineCore(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch {
		case r.Method != http.MethodDelete:
			t.Errorf("delete went as %s", r.Method)
		case broken.Load():
			refuse(w, http.StatusServiceUnavailable, "inbox_unavailable")
		case strings.HasSuffix(r.URL.Path, "/fedcba9876543210"):
			refuse(w, http.StatusNotFound, "inbox_file_not_found")
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	out := call(t, c, "machines.inboxDelete", `{"machineId":"mch_1","fileIds":["0123456789abcdef","fedcba9876543210","0123456789abcdef"]}`)
	deleted, failed := out["deleted"].([]any), out["failed"].([]any)
	if len(deleted) != 1 || deleted[0] != "0123456789abcdef" || len(failed) != 1 || failed[0].(map[string]any)["code"] != "not_found" || calls.Load() != 2 || m.grants.Load() != 1 {
		t.Fatalf("machines.inboxDelete = %v after %d calls and %d grants", out, calls.Load(), m.grants.Load())
	}
	broken.Store(true)
	calls.Store(0)
	if code := callCode(c, "machines.inboxDelete", `{"machineId":"mch_1","fileIds":["0123456789abcdef","fedcba9876543210","aaaaaaaaaaaaaaaa"]}`); code != "machine_unavailable" || calls.Load() != 1 {
		t.Fatalf("a machine that fails = %q after %d calls, want one call and machine_unavailable", code, calls.Load())
	}
	m.refusal.Store("409 machine_offline")
	calls.Store(0)
	if code := callCode(c, "machines.inboxDelete", `{"machineId":"mch_1","fileIds":["0123456789abcdef"]}`); code != "machine_offline" || calls.Load() != 0 {
		t.Fatalf("an offline machine = %q after %d calls", code, calls.Load())
	}
	ids := make([]string, 201)
	for i := range ids {
		ids[i] = `"0123456789abcdef"`
	}
	for _, bad := range []string{`{"machineId":"mch_1","fileIds":[]}`, `{"machineId":"mch_1","fileIds":["../x"]}`, `{"machineId":"mch_1","fileIds":[` + strings.Join(ids, ",") + `]}`} {
		if code := callCode(c, "machines.inboxDelete", bad); code != "invalid_request" {
			t.Errorf("machines.inboxDelete %.60s = %q", bad, code)
		}
	}
}

// A large selection is signed in chunks, just before each is used, so no credential outlives a slow delete; a
// credential the machine does not accept fails only its own file, with a retry code, never the whole selection.
func TestInboxDeleteSignsPerChunkAndARefusedCredentialFailsAlone(t *testing.T) {
	c, _, m := machineCore(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/0000000000000003") {
			refuse(w, http.StatusForbidden, "forbidden") // the host's answer to an expired or used credential
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	ids := make([]string, 45)
	for i := range ids {
		ids[i] = fmt.Sprintf(`"%016x"`, i)
	}
	out := call(t, c, "machines.inboxDelete", `{"machineId":"mch_1","fileIds":[`+strings.Join(ids, ",")+`]}`)
	deleted, failed := out["deleted"].([]any), out["failed"].([]any)
	if len(deleted) != 44 || len(failed) != 1 || failed[0].(map[string]any)["code"] != "expired" || failed[0].(map[string]any)["id"] != "0000000000000003" {
		t.Fatalf("machines.inboxDelete = %d deleted, failed %v", len(deleted), failed)
	}
	if m.grants.Load() != 3 || m.ended.Load() != 3 {
		t.Fatalf("grants=%d ended=%d, want one per chunk of %d", m.grants.Load(), m.ended.Load(), api.MaxMachineInboxBatch)
	}
}

const pendingRow = `{"request_id":"req_1","sender_name":"Ana","source_machine_id":"mch_a","source_machine_name":"laptop","destination_machine_id":"mch_b",` +
	`"destination_machine_name":"","file_count":2,` +
	`"status":"pending","decision_generation":7,"expires_at":"2026-12-20T10:00:00Z","total_bytes":7,"committed_bytes":0`

func TestTeamInboxRequestsAndDecide(t *testing.T) {
	var stored atomic.Bool
	var decided atomic.Value
	decided.Store("")
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		row := pendingRow + `,"stored":` + map[bool]string{true: "true", false: "false"}[stored.Load()] + `}`
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/team-inbox/requests":
			if r.URL.Query().Get("state") != "pending" || r.URL.Query().Get("owner") != "mine" {
				t.Errorf("query = %s", r.URL.RawQuery)
			}
			_, _ = io.WriteString(w, `{"data":{"items":[`+row+`],"pagination":{"limit":200,"offset":0,"total":1,"next_offset":null}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/team-inbox/requests/req_1":
			_, _ = io.WriteString(w, `{"data":`+row+`}`)
		case r.URL.Path == "/v1/team-inbox/requests/req_1/approve" || r.URL.Path == "/v1/team-inbox/requests/req_1/decline":
			body, _ := io.ReadAll(r.Body)
			decided.Store(string(body))
			switch d := decided.Load().(string); {
			case strings.Contains(d, `"expected_generation":1`):
				refuse(w, http.StatusConflict, "team_inbox_conflict")
			case strings.Contains(d, `"expected_generation":2`):
				refuse(w, http.StatusGone, "team_inbox_expired")
			case strings.Contains(d, `"expected_generation":3`):
				refuse(w, http.StatusForbidden, "team_inbox_revoked")
			default:
				_, _ = io.WriteString(w, `{"data":`+strings.Replace(row, `"pending"`, `"approved"`, 1)+`}`)
			}
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	out := call(t, c, "teamInbox.requests", `{}`)
	rows := out["requests"].([]any)
	row := rows[0].(map[string]any)
	if len(rows) != 1 || row["requestId"] != "req_1" || row["senderName"] != "Ana" || row["sourceMachineName"] != "laptop" || row["destinationMachineName"] != "a removed machine" ||
		row["fileCount"] != float64(2) || row["totalBytes"] != float64(7) || row["decisionGeneration"] != float64(7) || row["stored"] != false || len(row["files"].([]any)) != 0 {
		t.Fatalf("teamInbox.requests = %v", out)
	}
	if got := call(t, c, "teamInbox.decide", `{"requestId":"req_1","decision":"approve","expectedGeneration":7}`); got["requestId"] != "req_1" || !strings.Contains(decided.Load().(string), `"expected_generation":7`) {
		t.Fatalf("approve = %v (sent %s)", got, decided.Load())
	}
	for gen, want := range map[int]string{1: "conflict", 2: "expired", 3: "forbidden"} {
		if code := callCode(c, "teamInbox.decide", `{"requestId":"req_1","decision":"decline","expectedGeneration":`+strconv.Itoa(gen)+`}`); code != want {
			t.Errorf("generation %d = %q, want %q", gen, code, want)
		}
	}
	stored.Store(true)
	decided.Store("")
	if got := call(t, c, "teamInbox.decide", `{"requestId":"req_1","decision":"approve","expectedGeneration":7}`); got["stored"] != true || !strings.Contains(decided.Load().(string), `"expected_generation":7`) {
		t.Errorf("approving a stored request = %v (sent %q)", got, decided.Load())
	}
	if code := callCode(c, "teamInbox.decide", `{"requestId":"req_1","decision":"maybe","expectedGeneration":7}`); code != "invalid_request" {
		t.Errorf("an unknown decision = %q", code)
	}
}

func TestTeamInboxTransfersFollowTheConsolesFilter(t *testing.T) {
	future, past := time.Now().Add(time.Hour).UTC().Format(time.RFC3339), time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	row := func(id, sender, recipient, status, state, expires, extra string) string {
		return `{"request_id":"` + id + `","sender_account":"` + sender + `","recipient_account":"` + recipient + `","status":"` + status +
			`","transfer_state":"` + state + `","expires_at":"` + expires + `","source_machine_name":"laptop","destination_machine_name":"server",` +
			`"file_count":2,"total_bytes":7,"committed_bytes":2` + extra + `}`
	}
	rows := []string{
		row("out", "acct_me", "acct_b", "approved", "sending", future, ""),
		row("in", "acct_b", "acct_me", "approved", "paused", future, `,"pause_reason":"metered"`),
		row("failed_live", "acct_me", "acct_b", "approved", "failed", future, ""),
		row("failed_old", "acct_me", "acct_b", "approved", "failed", past, ""),
		row("done", "acct_me", "acct_b", "approved", "done", future, ""),
		row("other", "acct_b", "acct_c", "approved", "sending", future, ""),
		row("held", "acct_me", "acct_me", "approved", "", future, `,"stored":true,"held_machine_id":"mch_n","held_machine_name":"nas","waiting":"destination_offline"`),
	}
	pending := []string{
		row("asked", "acct_me", "acct_b", "pending", "", future, `,"stored":true,"held_machine_id":"mch_n","held_machine_name":"nas","waiting":"approval"`),
		row("to_answer", "acct_b", "acct_me", "pending", "", future, `,"stored":true`),
		row("direct", "acct_me", "acct_b", "pending", "", future, ""),
	}
	consumed := []string{row("in_storage", "acct_me", "acct_b", "consumed", "", future, `,"stored":true`)}
	canceled := make(chan string, 1)
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			canceled <- r.URL.Path
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Path == "/v1/machines" {
			_, _ = fmt.Fprintf(w, `{"data":{"items":[{"id":"machine_2","alias":"Pixel","app":{"waiting":[{"id":"delivery_1","machine_id":"mch_n","machine_name":"nas","file_count":3,"total_bytes":9,"expires_at":%q,"machine_online":true,"overdue":false}]}}],"pagination":{"limit":200,"offset":0,"total":1,"next_offset":null}}}`, future)
			return
		}
		page := slices.Concat(rows, pending, consumed)
		if r.URL.Query().Get("state") != "transfer" {
			t.Errorf("query = %s", r.URL.RawQuery)
		}
		_, _ = fmt.Fprintf(w, `{"data":{"items":[%s],"pagination":{"limit":200,"offset":0,"total":%d,"next_offset":null}}}`, strings.Join(page, ","), len(page))
	})
	out := call(t, c, "teamInbox.transfers", `{}`)
	transfers := out["transfers"].([]any)
	if len(transfers) != 7 {
		t.Fatalf("teamInbox.transfers = %v", out)
	}
	for i, want := range [][3]string{{"held", "waiting_destination_offline", "nas"}, {"asked", "waiting_approval", "nas"}, {"in_storage", "waiting_storage", ""}, {"delivery_1", "waiting_app", "nas"}} {
		if got := transfers[3+i].(map[string]any); got["requestId"] != want[0] || got["state"] != "paused" || got["pauseReason"] != want[1] || got["holderName"] != want[2] {
			t.Errorf("waiting send = %v, want %v", got, want)
		}
	}
	phone := transfers[6].(map[string]any)
	if phone["phoneId"] != "machine_2" || phone["destinationMachineName"] != "Pixel" || phone["fileCount"] != float64(3) || phone["canCancel"] != true || transfers[0].(map[string]any)["canCancel"] != false {
		t.Fatalf("a phone's = %v", phone)
	}
	if _, err := c.Call("teamInbox.cancel", `{"requestId":"delivery_1","phoneId":"machine_2"}`); err != nil {
		t.Fatal(err)
	}
	if got := <-canceled; got != "/v1/apps/machine_2/deliveries/delivery_1" {
		t.Fatalf("canceled %s", got)
	}
	first, second := transfers[0].(map[string]any), transfers[1].(map[string]any)
	if first["requestId"] != "out" || first["outgoing"] != true || first["fileCount"] != float64(2) || first["state"] != "sending" ||
		first["committedBytes"] != float64(2) || first["totalBytes"] != float64(7) || first["sourceMachineName"] != "laptop" || first["destinationMachineName"] != "server" {
		t.Fatalf("first = %v", first)
	}
	if second["requestId"] != "in" || second["outgoing"] != false || second["pauseReason"] != "metered" || transfers[2].(map[string]any)["requestId"] != "failed_live" {
		t.Fatalf("transfers = %v", transfers)
	}
}

func TestTransferModeReadsAndChanges(t *testing.T) {
	var patched atomic.Value
	patched.Store("")
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			body, _ := io.ReadAll(r.Body)
			patched.Store(string(body))
		}
		_, _ = io.WriteString(w, `{"data":{"file_transfer_mode":"automatic","env_names_listable":false}}`)
	})
	if out := call(t, c, "files.transferMode", `{}`); out["mode"] != "automatic" {
		t.Fatalf("files.transferMode = %v", out)
	}
	if out := call(t, c, "files.setTransferMode", `{"mode":"unlimited"}`); out["mode"] != "unlimited" || patched.Load() != `{"file_transfer_mode":"unlimited"}` {
		t.Fatalf("files.setTransferMode = %v, sent %s", out, patched.Load())
	}
	if code := callCode(c, "files.setTransferMode", `{"mode":"fast"}`); code != "invalid_request" {
		t.Fatalf("an unknown mode = %q", code)
	}
}

func TestTerminalThemeReadsAndChangesTheAccountDefault(t *testing.T) {
	var patched atomic.Value
	patched.Store("")
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			body, _ := io.ReadAll(r.Body)
			patched.Store(string(body))
		}
		_, _ = io.WriteString(w, `{"data":{"file_transfer_mode":"automatic","env_names_listable":true,"terminal_theme":"nord"}}`)
	})
	if out := call(t, c, "terminal.theme", `{}`); out["id"] != "nord" {
		t.Fatalf("terminal.theme = %v", out)
	}
	if out := call(t, c, "terminal.setTheme", `{"id":"dracula"}`); out["id"] != "dracula" || patched.Load() != `{"terminal_theme":"dracula"}` {
		t.Fatalf("terminal.setTheme = %v, sent %s", out, patched.Load())
	}
}

func TestHideEmailIsReadAndChangedOnTheAccount(t *testing.T) {
	var patched atomic.Value
	patched.Store("")
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			body, _ := io.ReadAll(r.Body)
			patched.Store(r.URL.Path + " " + string(body))
			_, _ = io.WriteString(w, `{"data":{}}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"id":"usr_1","email":"ada@example.test","hide_email":true}}`)
	})
	if out := call(t, c, "account.hideEmail", `{}`); out["on"] != true {
		t.Fatalf("account.hideEmail = %v", out)
	}
	if out := call(t, c, "account.setHideEmail", `{"on":false}`); out["on"] != false || patched.Load() != `/v1/me/preferences {"hide_email":false}` {
		t.Fatalf("account.setHideEmail = %v, sent %s", out, patched.Load())
	}
	if code := callCode(c, "account.setHideEmail", `{}`); code != "invalid_request" {
		t.Fatalf("without a value = %q", code)
	}
}

func TestInboxShareWaitsForTheRoutedLink(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	deadline := now.Add(8 * time.Hour)
	lease := api.TunnelLease{
		ID: "prv_01", AccountID: "acct_me", ActorID: "acct_me",
		OwnerMachineID: "mch_1", OwnerSessionID: "console_01", OwnerSessionKind: "foreground", Target: api.TunnelTarget{Scheme: "file", Address: "0123456789abcdef,fedcba9876543210"},
		AccessMode: "private", Endpoint: "https://quiet-river-7.tunnel.example.test", EndpointState: "ready", LeaseDeadline: now.Add(time.Hour), UserDeadline: &deadline,
		State: "connecting", CreatedAt: now, LastRenewedAt: now, Generation: 1, ETag: `"ptv1:tunnel:cHJ2XzAx:1"`,
	}
	var refusal atomic.Value
	refusal.Store("")
	var gets atomic.Int32
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/machines/mch_1/inbox/share":
			if code := refusal.Load().(string); code != "" {
				status := map[string]int{"file_too_large": 413, "machine_offline": 409, "insufficient_scope": 403, "inbox_file_not_found": 404, "not_on_this_server": 404}[code]
				refuse(w, status, code)
				return
			}
			var body struct {
				FileIDs    []string  `json:"file_ids"`
				AccessMode string    `json:"access_mode"`
				ExpiresAt  time.Time `json:"expires_at"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.AccessMode != "private" || !slices.Equal(body.FileIDs, []string{"0123456789abcdef", "fedcba9876543210"}) || r.Header.Get("Idempotency-Key") == "" ||
				body.ExpiresAt.Sub(time.Now().Add(8*time.Hour)).Abs() > time.Minute {
				t.Errorf("share body = %+v key %q (%v)", body, r.Header.Get("Idempotency-Key"), err)
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"data":{"schema":"paperboat.tunnel/v1","kind":"operation","id":"op_01","resource_kind":"tunnel","resource_id":"prv_01","phase":"connecting","state":"running","progress":1,"retrying":false,"correlation_id":"correlation_01","created_at":"2026-08-30T12:00:00Z","updated_at":"2026-08-30T12:00:00Z"}}`)
		case r.URL.Path == "/v1/client-configuration":
			_, _ = io.WriteString(w, `{"data":{"version":"1","machines_url":"https://console.example.test/machines","shared_file_max_bytes":2097152}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/tunnels/prv_01":
			current := lease
			if gets.Add(1) > 1 {
				current.State = "ready"
			}
			data, _ := json.Marshal(current)
			w.Header().Set("ETag", `"ptv1:tunnel:cHJ2XzAx:1"`) // GetTunnelLease needs the lease's strong ETag (prv_01)
			_, _ = io.WriteString(w, `{"data":`+string(data)+`}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	out := call(t, c, "machines.inboxShare", `{"machineId":"mch_1","fileIds":["0123456789abcdef","fedcba9876543210"],"bytes":2097152,"accessMode":"private","lifetimeHours":8}`)
	if out["url"] != "https://quiet-river-7.tunnel.example.test" || out["access"] != "me" || out["id"] != "prv_01" || out["expiresAt"] != deadline.Format(time.RFC3339) || gets.Load() != 2 {
		t.Fatalf("machines.inboxShare = %v after %d reads", out, gets.Load())
	}
	for code, want := range map[string][2]string{
		"file_too_large":       {"file_too_large", "refused"}, // in the server's words: the shared-file cap, not the 2 GiB download cap
		"machine_offline":      {"machine_offline", "offline"},
		"insufficient_scope":   {"forbidden", "sign in again"}, // an app signed in before inbox:share
		"inbox_file_not_found": {"not_found", "removed"},
		"not_on_this_server":   {"not_on_this_server", "does not have this"},
	} {
		refusal.Store(code)
		_, err := c.Call("machines.inboxShare", `{"machineId":"mch_1","fileIds":["0123456789abcdef","fedcba9876543210"],"accessMode":"public","lifetimeHours":1}`)
		var shown struct{ Code, Message string }
		if err != nil {
			_ = json.Unmarshal([]byte(err.Error()), &shown)
		}
		if shown.Code != want[0] || !strings.Contains(shown.Message, want[1]) || strings.Contains(shown.Message, "2 GiB") {
			t.Errorf("%s = %+v, want %s saying %q", code, shown, want[0], want[1])
		}
	}
	refusal.Store("not_on_this_server") // what the server would say if it were asked
	if _, err := c.Call("machines.inboxShare", `{"machineId":"mch_1","fileIds":["0123456789abcdef"],"bytes":2097153,"accessMode":"public","lifetimeHours":1}`); err == nil || !strings.Contains(err.Error(), "Up to 2 MB can be shared as one link. Send more with pb send.") {
		t.Errorf("too large = %v", err)
	}
	for _, bad := range []string{
		`{"machineId":"mch_1","fileIds":["0123456789abcdef","fedcba9876543210"],"accessMode":"public","lifetimeHours":2}`,
		`{"machineId":"mch_1","fileIds":["0123456789abcdef","fedcba9876543210"],"accessMode":"everyone","lifetimeHours":1}`,
		`{"machineId":"mch_1","fileIds":["0123456789abcdef","../x"],"accessMode":"public","lifetimeHours":1}`,
		`{"machineId":"mch_1","fileIds":[],"accessMode":"public","lifetimeHours":1}`,
	} {
		if code := callCode(c, "machines.inboxShare", bad); code != "invalid_request" {
			t.Errorf("machines.inboxShare %s = %q", bad, code)
		}
	}
}

// A machine whose stream opens but never answers ends the listing at its bound with an error that names the step and
// says what to do, instead of leaving the app on its loading rows.
func TestMachineInboxListEndsWhenTheStreamNeverAnswers(t *testing.T) {
	saved := inboxListTimeout
	inboxListTimeout = 300 * time.Millisecond
	t.Cleanup(func() { inboxListTimeout = saved })
	c, _, m := machineCore(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	start := time.Now()
	_, err := c.Call("machines.inbox", `{"machineId":"mch_1"}`)
	if err == nil || time.Since(start) > 10*time.Second {
		t.Fatalf("machines.inbox = %v after %v, want an error within its bound", err, time.Since(start))
	}
	var shown struct{ Code, Message string }
	_ = json.Unmarshal([]byte(err.Error()), &shown)
	if shown.Code != "network" || !strings.Contains(shown.Message, "Paperboat could not read this machine's Inbox") || !strings.Contains(shown.Message, "did not answer") || !strings.Contains(shown.Message, "try again") {
		t.Fatalf("error = %s", err)
	}
	if m.ended.Load() != 1 {
		t.Fatalf("stream leases released = %d, want 1", m.ended.Load())
	}
}

// A server that keeps the connection open with a byte now and then must not hold a download slot: each window has
// to bring downloadMinProgress bytes.
func TestInboxDownloadStallsOnATrickle(t *testing.T) {
	saved := downloadIdle
	downloadIdle = 300 * time.Millisecond
	t.Cleanup(func() { downloadIdle = saved })
	c, p, _ := machineCore(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100000")
		for {
			if _, err := io.WriteString(w, "x"); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	})
	call(t, c, "machines.inboxDownload", `{"machineId":"mch_1","fileId":"0123456789abcdef","name":"slow.bin"}`)
	if failed := waitTransfer(t, &p.eventPlatform, "failed"); !strings.Contains(failed["message"].(string), "stalled") {
		t.Fatalf("failed = %v", failed)
	}
	cancelAll(t, c)
	assertNoTemps(t, c)
}

// Starting the core removes the staging files a killed app left, and nothing a download still writes or the user owns.
func TestCoreStartSweepsOnlyStaleStaging(t *testing.T) {
	dir := t.TempDir()
	const slot = "0123456789abcdef0123456789abcdef"
	if err := os.MkdirAll(slotDir(dir, slot), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := chooseSlot(dir, slot); err != nil {
		t.Fatal(err)
	}
	inbox := filepath.Join(dir, "Inbox", slot)
	if err := os.MkdirAll(inbox, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	for name, stale := range map[string]bool{".paperboat-delivery-0123456789abcdef": true, ".paperboat-delivery-fedcba9876543210": false, "notes.txt": true, ".paperboat-delivery-mine": true} {
		path := filepath.Join(inbox, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if stale {
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	c, err := New(dir, "https://api.example.test", "Test device", &fakePlatform{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	entries, _ := os.ReadDir(inbox)
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if strings.Join(left, ",") != ".paperboat-delivery-fedcba9876543210,.paperboat-delivery-mine,notes.txt" {
		t.Fatalf("Inbox after start = %v", left)
	}
}

// A step whose context already ended must not start: untilDone would return at once while the step went on in the
// background, reading credentials under the shared lock after the caller (and a test's TempDir) was gone
// (TestTransferStartedAcrossASwitchIsCancelledNotRun's lock directory outlived the test).
func TestUntilDoneDoesNotStartAStepWhoseContextEnded(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started := make(chan struct{}, 1)
	_, err := untilDone(ctx, func() (int, error) { started <- struct{}{}; return 1, nil }, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v; want the context's", err)
	}
	select {
	case <-started:
		t.Fatal("the step ran after its context had ended")
	case <-time.After(50 * time.Millisecond):
	}
}

// A kept file that already holds every byte is not resumed from its end (the machine answers that range with 416): the
// next attempt downloads the file again.
func TestResumePointIgnoresACompleteKeptFile(t *testing.T) {
	stage := filepath.Join(t.TempDir(), "stage")
	if err := os.WriteFile(stage, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	tr := &transfer{stage: stage, etag: `"v1"`, size: 10}
	if n, etag := tr.resumePoint(); n != 0 || etag != "" {
		t.Fatalf("a complete file resumes at %d %q", n, etag)
	}
	tr.size = 20
	if n, etag := tr.resumePoint(); n != 10 || etag != `"v1"` {
		t.Fatalf("a partial file resumes at %d %q", n, etag)
	}
}

// The machine sends the files on itself: the app starts them, asks how far they are, and a send the machine lost says so.
func TestInboxSendStartsAndAsksHowFar(t *testing.T) {
	var asked []string
	var mu sync.Mutex
	c, _, m := machineCore(t, func(w http.ResponseWriter, r *http.Request) {
		var ask struct {
			SendID    string `json:"send_id"`
			MachineID string `json:"machine_id"`
			Poll      bool   `json:"poll"`
		}
		if err := json.NewDecoder(r.Body).Decode(&ask); err != nil || ask.MachineID != "mch_2" || len(ask.SendID) < 16 || len(ask.SendID) > 64 {
			t.Errorf("ask %+v, %v", ask, err)
		}
		mu.Lock()
		asked = append(asked, ask.SendID+strconv.FormatBool(ask.Poll))
		mu.Unlock()
		if ask.Poll && strings.HasSuffix(ask.SendID, "fedcba9876543210") {
			refuse(w, http.StatusNotFound, "not_found_or_forbidden")
			return
		}
		_, _ = io.WriteString(w, `{"state":"sending","sent":3,"size":5}`)
	})
	started := call(t, c, "machines.inboxSend", `{"machineId":"mch_1","destinationId":"mch_2","fileIds":["0123456789abcdef","fedcba9876543210"]}`)
	sendID, _ := started["sendId"].(string)
	if rows := started["sends"].([]any); sendID == "" || len(rows) != 2 || rows[0].(map[string]any)["state"] != "sending" || rows[0].(map[string]any)["sent"] != float64(3) {
		t.Fatalf("started %v", started)
	}
	polled := call(t, c, "machines.inboxSend", `{"machineId":"mch_1","destinationId":"mch_2","sendId":"`+sendID+`","fileIds":["fedcba9876543210"]}`)
	if row := polled["sends"].([]any)[0].(map[string]any); polled["sendId"] != sendID || row["state"] != "failed" || row["error"] != "not_found_or_forbidden" {
		t.Fatalf("polled %v", polled)
	}
	if want := []string{sendID + "-0123456789abcdeffalse", sendID + "-fedcba9876543210false", sendID + "-fedcba9876543210true"}; !slices.Equal(asked, want) {
		t.Fatalf("asked %q", asked)
	}
	m.refusal.Store("409 machine_offline")
	if code := callCode(c, "machines.inboxSend", `{"machineId":"mch_1","destinationId":"mch_2","fileIds":["0123456789abcdef"]}`); code != "machine_offline" {
		t.Errorf("offline = %q", code)
	}
	for _, bad := range []string{`{"machineId":"mch_1","destinationId":"mch_1","fileIds":["0123456789abcdef"]}`, `{"machineId":"mch_1","destinationId":"mch_2","fileIds":[]}`, `{"machineId":"mch_1","destinationId":"mch_2","fileIds":["../x"]}`} {
		if code := callCode(c, "machines.inboxSend", bad); code != "invalid_request" {
			t.Errorf("%s = %q", bad, code)
		}
	}
}

// The machine that keeps files for an offline destination is named when the send starts and on every ask after, since
// the sending machine compares it.
func TestInboxSendNamesTheKeeperOnEveryAsk(t *testing.T) {
	var asked []string
	var mu sync.Mutex
	c, _, _ := machineCore(t, func(w http.ResponseWriter, r *http.Request) {
		var ask struct {
			HolderID string `json:"holder_id"`
			Poll     bool   `json:"poll"`
		}
		if err := json.NewDecoder(r.Body).Decode(&ask); err != nil {
			t.Error(err)
		}
		mu.Lock()
		asked = append(asked, ask.HolderID+" "+strconv.FormatBool(ask.Poll))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"state":"sending","sent":3,"size":5}`)
	})
	args := `"machineId":"mch_1","destinationId":"mch_2","holderId":"mch_3","fileIds":["0123456789abcdef"]`
	sendID := call(t, c, "machines.inboxSend", `{`+args+`}`)["sendId"].(string)
	call(t, c, "machines.inboxSend", `{`+args+`,"sendId":"`+sendID+`"}`)
	if want := []string{"mch_3 false", "mch_3 true"}; !slices.Equal(asked, want) {
		t.Fatalf("asked %q", asked)
	}
}

// Every item at any depth has an id of its own: a folder is listed one level at a time by its id, and what it holds is
// opened by the ids that listing carried, each under the credential to read that id.
func TestMachineInboxFolderAndAFileInIt(t *testing.T) {
	c, p, _ := machineCore(t, func(w http.ResponseWriter, r *http.Request) {
		switch listing := r.URL.Query().Has("folder"); {
		case r.URL.Path == "/v1/inbox-files":
			inboxList(w, 1, `{"id":"0123456789abcdef","name":"project","size":0,"received_at":"2026-12-01T10:00:00Z","folder":true,"items":2}`)
		case r.URL.Path == "/v1/inbox-files/0123456789abcdef" && listing:
			inboxList(w, 1, `{"id":"aaaaaaaaaaaaaaaa","name":"src","size":0,"received_at":"2026-12-01T10:00:00Z","folder":true,"items":1}`)
		case r.URL.Path == "/v1/inbox-files/aaaaaaaaaaaaaaaa" && listing:
			_, _ = io.WriteString(w, `{"total":1,"left_out":true,"items":[{"id":"fedcba9876543210","name":"main.go","size":5,"received_at":"2026-12-01T10:00:00Z"}]}`)
		case r.URL.Path == "/v1/inbox-files/fedcba9876543210" && r.URL.RawQuery == "":
			w.Header().Set("Content-Length", "5")
			_, _ = io.WriteString(w, "hello")
		default:
			t.Errorf("asked %s?%s", r.URL.Path, r.URL.RawQuery)
			refuse(w, http.StatusNotFound, "inbox_file_not_found")
		}
	})
	if row := call(t, c, "machines.inbox", `{"machineId":"mch_1"}`)["items"].([]any)[0].(map[string]any); row["folder"] != true || row["items"] != float64(2) {
		t.Fatalf("the folder's row = %v", row)
	}
	top := call(t, c, "machines.inboxFolder", `{"machineId":"mch_1","fileId":"0123456789abcdef"}`)
	if row := top["items"].([]any)[0].(map[string]any); row["id"] != "aaaaaaaaaaaaaaaa" || top["leftOut"] != nil {
		t.Fatalf("the folder = %v", top)
	}
	inner := call(t, c, "machines.inboxFolder", `{"machineId":"mch_1","fileId":"aaaaaaaaaaaaaaaa"}`)
	if row := inner["items"].([]any)[0].(map[string]any); row["id"] != "fedcba9876543210" || inner["leftOut"] != true {
		t.Fatalf("the folder in it = %v", inner)
	}
	call(t, c, "machines.inboxDownload", `{"machineId":"mch_1","fileId":"fedcba9876543210","name":"main.go"}`)
	waitTransfer(t, &p.eventPlatform, "done")
	if data, err := os.ReadFile(filepath.Join(c.inboxDir(), "main.go")); err != nil || string(data) != "hello" {
		t.Fatalf("downloaded %q, %v", data, err)
	}
}

// The app's "Waiting for you" stopped at 1,000: every page is read.
func TestTeamInboxRequestsReadsPastAThousand(t *testing.T) {
	const count = 1201
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		rows := []string{}
		for i := offset; i < min(count, offset+limit); i++ {
			rows = append(rows, strings.Replace(pendingRow, `"req_1"`, fmt.Sprintf(`"req_%d"`, i), 1)+`}`)
		}
		next := "null"
		if offset+len(rows) < count {
			next = strconv.Itoa(offset + len(rows))
		}
		_, _ = fmt.Fprintf(w, `{"data":{"items":[%s],"pagination":{"limit":%d,"offset":%d,"total":%d,"next_offset":%s}}}`, strings.Join(rows, ","), limit, offset, count, next)
	})
	if rows := call(t, c, "teamInbox.requests", `{}`)["requests"].([]any); len(rows) != count {
		t.Fatalf("listed %d of %d requests", len(rows), count)
	}
}
