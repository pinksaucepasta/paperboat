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

func TestMachineInboxChecksTheServersList(t *testing.T) {
	answer := ""
	client := inboxTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "api.example.test" || r.URL.Path != "/v1/machines/mch_1/inbox" {
			t.Errorf("request = %s %s", r.Host, r.URL.Path)
		}
		_, _ = io.WriteString(w, answer)
	})
	answer = `{"data":{"total":3,"items":[{"id":"0123456789abcdef","name":"report.pdf","size":5,"received_at":"2026-12-01T10:00:00Z","extra":1}]}}`
	files, total, err := client.MachineInbox(context.Background(), "mch_1")
	if err != nil || total != 3 || len(files) != 1 || files[0].Name != "report.pdf" || files[0].Size != 5 {
		t.Fatalf("MachineInbox = %v, %d, %v", files, total, err)
	}
	item := `{"id":"0123456789abcdef","name":"a","size":1,"received_at":"2026-12-01T10:00:00Z"}`
	for name, bad := range map[string]string{
		"no total":        `{"data":{"items":[]}}`,
		"no items":        `{"data":{"total":0}}`,
		"total too small": `{"data":{"total":0,"items":[` + item + `]}}`,
		"bad id":          `{"data":{"total":1,"items":[{"id":"../../x","name":"a","size":1,"received_at":"2026-12-01T10:00:00Z"}]}}`,
		"repeated id":     `{"data":{"total":2,"items":[` + item + `,` + item + `]}}`,
		"negative size":   `{"data":{"total":1,"items":[{"id":"0123456789abcdef","name":"a","size":-1,"received_at":"2026-12-01T10:00:00Z"}]}}`,
		"no name":         `{"data":{"total":1,"items":[{"id":"0123456789abcdef","name":"","size":1,"received_at":"2026-12-01T10:00:00Z"}]}}`,
		"wrong type":      `{"data":{"total":"1","items":[]}}`,
		"too many":        `{"data":{"total":201,"items":[` + strings.TrimSuffix(strings.Repeat(item+",", 201), ",") + `]}}`,
	} {
		answer = bad
		if _, _, err := client.MachineInbox(context.Background(), "mch_1"); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestMachineInboxContentNeedsADeclaredBoundedLength(t *testing.T) {
	mode := ""
	client := inboxTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/machines/mch_1/inbox/0123456789abcdef/content" {
			t.Errorf("path = %s", r.URL.Path)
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
		case "offline":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":{"code":"machine_offline","message":"offline"}}`)
		}
	})
	mode = "ok"
	body, size, err := client.MachineInboxContent(context.Background(), "mch_1", "0123456789abcdef")
	if err != nil || size != 5 {
		t.Fatalf("content = %d, %v", size, err)
	}
	data, _ := io.ReadAll(body)
	body.Close()
	if string(data) != "hello" {
		t.Fatalf("body = %q", data)
	}
	mode = "chunked"
	if _, _, err := client.MachineInboxContent(context.Background(), "mch_1", "0123456789abcdef"); !errors.Is(err, ErrMachineInboxInvalid) {
		t.Errorf("a download without a length = %v", err)
	}
	mode = "huge"
	if _, _, err := client.MachineInboxContent(context.Background(), "mch_1", "0123456789abcdef"); !errors.Is(err, ErrMachineInboxTooLarge) {
		t.Errorf("a 3 GiB download = %v", err)
	}
	mode = "offline"
	var refused *APIError
	if _, _, err := client.MachineInboxContent(context.Background(), "mch_1", "0123456789abcdef"); !errors.As(err, &refused) || refused.Code != "machine_offline" {
		t.Errorf("an offline machine = %v", err)
	}
	if _, _, err := client.MachineInboxContent(context.Background(), "mch_1", "../etc"); !errors.Is(err, ErrMachineInboxInvalid) {
		t.Errorf("a bad file id = %v", err)
	}
}

func TestDeleteMachineInboxFileSendsAnIdempotencyKey(t *testing.T) {
	keys := map[string]bool{}
	client := inboxTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if r.Method != http.MethodDelete || r.URL.Path != "/v1/machines/mch_1/inbox/0123456789abcdef" || key == "" || keys[key] {
			t.Errorf("delete = %s %s key %q", r.Method, r.URL.Path, key)
		}
		keys[key] = true
		w.WriteHeader(http.StatusNoContent)
	})
	for range 2 {
		if err := client.DeleteMachineInboxFile(context.Background(), "mch_1", "0123456789abcdef"); err != nil {
			t.Fatal(err)
		}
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
