package api

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// inboxTestClient talks to handler as api.example.test.
func inboxTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	transport := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}}
	return New("http://api.example.test", config.Credential{AccessToken: "token"}, &http.Client{Transport: transport, Timeout: 5 * time.Second})
}

// machineStream is h for the machine's own routes: https to the machine, carried in the clear like the native stream
// (which already encrypts) to handler.
func machineStream(t *testing.T, handler http.HandlerFunc) *http.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	}
	return &http.Client{Transport: &http.Transport{DialContext: dial, DialTLSContext: dial}, Timeout: 5 * time.Second}
}

var listCredential = MachineInboxCredential{OperationID: "inbox-operation-1", Token: "list-token"}
var fileCredential = MachineInboxCredential{FileID: "0123456789abcdef", OperationID: "inbox-operation-2", Token: "file-token"}

func TestMachineInboxNativeChecksTheGrantAgainstTheRequest(t *testing.T) {
	answer := ""
	client := inboxTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/machines/mch_1/inbox/native" || string(body) != `{"file_ids":["0123456789abcdef"],"operation":"read"}` {
			t.Errorf("request = %s %s %s", r.Method, r.URL.Path, body)
		}
		_, _ = io.WriteString(w, answer)
	})
	stream := `"stream":{"delivery_id":"inbox_1","environment_id":"env_1","machine_generation":1,"descriptor":{"source_machine_id":"mch_1","auth":{"method":"bearer","token":"stream-token"}}}`
	credential := func(fileID string) string {
		return `{"file_id":"` + fileID + `","operation_id":"inbox-operation-2","token":"file-token","expires_at":"2026-12-16T10:00:00Z"}`
	}
	answer = `{"data":{` + stream + `,"credentials":[` + credential("0123456789abcdef") + `]}}`
	access, err := client.MachineInboxNative(context.Background(), "mch_1", "read", []string{"0123456789abcdef"})
	if err != nil || access.Stream.Descriptor.Auth.Token != "stream-token" || len(access.Credentials) != 1 || access.Credentials[0].Token != "file-token" {
		t.Fatalf("access = %+v, %v", access, err)
	}
	for name, bad := range map[string]string{
		"another file":    `{"data":{` + stream + `,"credentials":[` + credential("fedcba9876543210") + `]}}`,
		"no credentials":  `{"data":{` + stream + `,"credentials":[]}}`,
		"another machine": `{"data":{` + strings.Replace(stream, `"mch_1"`, `"mch_2"`, 1) + `,"credentials":[` + credential("0123456789abcdef") + `]}}`,
		"no stream token": `{"data":{` + strings.Replace(stream, `stream-token`, ``, 1) + `,"credentials":[` + credential("0123456789abcdef") + `]}}`,
	} {
		answer = bad
		if _, err := client.MachineInboxNative(context.Background(), "mch_1", "read", []string{"0123456789abcdef"}); !errors.Is(err, ErrMachineInboxInvalid) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := client.MachineInboxNative(context.Background(), "mch_1", "read", []string{"../etc"}); !errors.Is(err, ErrMachineInboxInvalid) {
		t.Errorf("a bad file id = %v", err)
	}
}

func TestMachineInboxChecksTheMachinesList(t *testing.T) {
	answer := ""
	h := machineStream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "mch_1" || r.URL.Path != "/v1/inbox-files" || r.Header.Get("Authorization") != "Bearer list-token" || r.Header.Get("X-Paperboat-Operation-Id") != "inbox-operation-1" {
			t.Errorf("request = %s %s %v", r.Host, r.URL.Path, r.Header)
		}
		_, _ = io.WriteString(w, answer)
	})
	answer = `{"total":3,"items":[{"id":"0123456789abcdef","name":"report.pdf","size":5,"received_at":"2026-12-01T10:00:00Z","extra":1}]}`
	files, total, err := MachineInbox(context.Background(), h, "mch_1", listCredential)
	if err != nil || total != 3 || len(files) != 1 || files[0].Name != "report.pdf" || files[0].Size != 5 {
		t.Fatalf("MachineInbox = %v, %d, %v", files, total, err)
	}
	item := `{"id":"0123456789abcdef","name":"a","size":1,"received_at":"2026-12-01T10:00:00Z"}`
	for name, bad := range map[string]string{
		"no total":        `{"items":[]}`,
		"no items":        `{"total":0}`,
		"total too small": `{"total":0,"items":[` + item + `]}`,
		"bad id":          `{"total":1,"items":[{"id":"../../x","name":"a","size":1,"received_at":"2026-12-01T10:00:00Z"}]}`,
		"repeated id":     `{"total":2,"items":[` + item + `,` + item + `]}`,
		"negative size":   `{"total":1,"items":[{"id":"0123456789abcdef","name":"a","size":-1,"received_at":"2026-12-01T10:00:00Z"}]}`,
		"no name":         `{"total":1,"items":[{"id":"0123456789abcdef","name":"","size":1,"received_at":"2026-12-01T10:00:00Z"}]}`,
		"wrong type":      `{"total":"1","items":[]}`,
		"too many":        `{"total":201,"items":[` + strings.TrimSuffix(strings.Repeat(item+",", 201), ",") + `]}`,
	} {
		answer = bad
		if _, _, err := MachineInbox(context.Background(), h, "mch_1", listCredential); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestMachineInboxContentNeedsADeclaredBoundedLength(t *testing.T) {
	mode := ""
	h := machineStream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/inbox-files/0123456789abcdef" || r.Header.Get("Authorization") != "Bearer file-token" {
			t.Errorf("request = %s %v", r.URL.Path, r.Header)
		}
		switch mode {
		case "ok":
			_, _ = io.WriteString(w, "hello")
		case "chunked":
			_, _ = io.WriteString(w, "hel")
			w.(http.Flusher).Flush()
			_, _ = io.WriteString(w, "lo")
		case "huge":
			w.Header().Set("Content-Length", "3221225472")
			w.WriteHeader(http.StatusOK)
		case "gone":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"code":"inbox_file_not_found"}}`)
		}
	})
	mode = "ok"
	download, err := MachineInboxContent(context.Background(), h, "mch_1", fileCredential, 0, "")
	if err != nil || download.Size != 5 || download.Offset != 0 {
		t.Fatalf("content = %+v, %v", download, err)
	}
	data, _ := io.ReadAll(download.Body)
	download.Body.Close()
	if string(data) != "hello" {
		t.Fatalf("body = %q", data)
	}
	mode = "chunked"
	if _, err := MachineInboxContent(context.Background(), h, "mch_1", fileCredential, 0, ""); !errors.Is(err, ErrMachineInboxInvalid) {
		t.Errorf("a download without a length = %v", err)
	}
	mode = "huge"
	if _, err := MachineInboxContent(context.Background(), h, "mch_1", fileCredential, 0, ""); !errors.Is(err, ErrMachineInboxTooLarge) {
		t.Errorf("a 3 GiB download = %v", err)
	}
	mode = "gone"
	var refused *APIError
	if _, err := MachineInboxContent(context.Background(), h, "mch_1", fileCredential, 0, ""); !errors.As(err, &refused) || refused.Code != "inbox_file_not_found" || refused.Status != http.StatusNotFound {
		t.Errorf("a removed file = %v", err)
	}
	if _, err := MachineInboxContent(context.Background(), h, "mch_1", MachineInboxCredential{FileID: "../etc", Token: "x"}, 0, ""); !errors.Is(err, ErrMachineInboxInvalid) {
		t.Errorf("a bad file id = %v", err)
	}
}

// A resumed download asks for the rest with If-Range and takes the machine's answer: the rest when the file is the one
// it started on, the whole file when it is not, and nothing that names another range.
func TestMachineInboxContentResumes(t *testing.T) {
	mode := ""
	h := machineStream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "bytes=2-" || r.Header.Get("If-Range") != `"v1"` {
			t.Errorf("range headers = %v", r.Header)
		}
		switch mode {
		case "rest":
			w.Header().Set("ETag", `"v1"`)
			w.Header().Set("Content-Range", "bytes 2-4/5")
			w.Header().Set("Content-Length", "3")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "llo")
		case "changed":
			w.Header().Set("ETag", `"v2"`)
			_, _ = io.WriteString(w, "HELLO")
		case "wrong range":
			w.Header().Set("Content-Range", "bytes 0-4/5")
			w.Header().Set("Content-Length", "5")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "hello")
		}
	})
	mode = "rest"
	d, err := MachineInboxContent(context.Background(), h, "mch_1", fileCredential, 2, `"v1"`)
	if err != nil || d.Offset != 2 || d.Size != 5 || d.ETag != `"v1"` {
		t.Fatalf("rest = %+v, %v", d, err)
	}
	if data, _ := io.ReadAll(d.Body); string(data) != "llo" {
		t.Errorf("rest body = %q", data)
	}
	d.Body.Close()
	mode = "changed"
	d, err = MachineInboxContent(context.Background(), h, "mch_1", fileCredential, 2, `"v1"`)
	if err != nil || d.Offset != 0 || d.Size != 5 || d.ETag != `"v2"` {
		t.Fatalf("changed = %+v, %v", d, err)
	}
	d.Body.Close()
	mode = "wrong range"
	if _, err = MachineInboxContent(context.Background(), h, "mch_1", fileCredential, 2, `"v1"`); !errors.Is(err, ErrMachineInboxInvalid) {
		t.Errorf("another range = %v", err)
	}
}

// A credential the machine does not accept is ErrMachineInboxRefused, not a sign-in problem; a machine id never
// becomes anything but a host name.
func TestMachineInboxRefusedCredentialAndMachineID(t *testing.T) {
	h := machineStream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":{"code":"forbidden"}}`)
	})
	if err := DeleteMachineInboxFile(context.Background(), h, "mch_1", fileCredential); !errors.Is(err, ErrMachineInboxRefused) {
		t.Fatalf("a refused credential = %v", err)
	}
	for _, bad := range []string{"", "mch_1/evil", "a.example.test:443", "mch 1"} {
		if _, _, err := MachineInbox(context.Background(), h, bad, listCredential); !errors.Is(err, ErrMachineInboxInvalid) {
			t.Errorf("machine id %q = %v", bad, err)
		}
	}
	client := inboxTestClient(t, func(http.ResponseWriter, *http.Request) { t.Error("a bad machine id reached the server") })
	if _, err := client.MachineInboxNative(context.Background(), "mch_1/evil", "list", nil); !errors.Is(err, ErrMachineInboxInvalid) {
		t.Fatalf("native grant for a bad machine id = %v", err)
	}
}

func TestDeleteMachineInboxFileSendsTheCredential(t *testing.T) {
	h := machineStream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/v1/inbox-files/0123456789abcdef" || r.Header.Get("Authorization") != "Bearer file-token" || r.Header.Get("X-Paperboat-Operation-Id") != "inbox-operation-2" {
			t.Errorf("delete = %s %s %v", r.Method, r.URL.Path, r.Header)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if err := DeleteMachineInboxFile(context.Background(), h, "mch_1", fileCredential); err != nil {
		t.Fatal(err)
	}
}

func TestSetFileTransferModePatchesOnlyTheMode(t *testing.T) {
	client := inboxTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPatch || r.URL.Path != "/v1/me/preferences" || string(body) != `{"file_transfer_mode":"unlimited"}` {
			t.Errorf("request = %s %s %s", r.Method, r.URL.Path, body)
		}
		_, _ = io.WriteString(w, `{"data":{"file_transfer_mode":"unlimited","env_names_listable":false}}`)
	})
	if err := client.SetFileTransferMode(context.Background(), "unlimited"); err != nil {
		t.Fatal(err)
	}
}
