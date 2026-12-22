package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func detailCapture() inspectorCapture {
	return inspectorCapture{
		ID: "cap_01", Method: "POST", URL: "http://app.example.test/hooks?a=1", State: "complete",
		RequestHeaders:  map[string][]string{"Content-Type": {"application/json"}, "X-Forwarded-Proto": {"https"}, "X-Forwarded-For": {"203.0.113.9"}, "Accept-Encoding": {"gzip"}, "X-Sign": {"it's"}},
		ResponseHeaders: map[string][]string{"Content-Type": {"text/plain"}},
		RequestBody:     `{"event":"it's paid"}`, RequestBytes: 21, RequestBodyState: "complete",
		ResponseBody: "ok\x1b[2J", ResponseBytes: 6, ResponseBodyState: "complete", ResponseStatus: 200,
	}
}

func TestCaptureTextShowsHeadersAndBodiesWithoutTerminalControls(t *testing.T) {
	text := captureText(detailCapture())
	for _, want := range []string{"POST https://app.example.test/hooks?a=1", "Content-Type: application/json", `{"event":"it's paid"}`, "ok[2J"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	if strings.ContainsRune(text, 0x1b) {
		t.Fatal("a visitor's escape sequence reached the terminal")
	}
}

func TestCaptureCurl(t *testing.T) {
	got, err := captureCurl(detailCapture(), "bash")
	want := `curl -g \
  -X 'POST' \
  'https://app.example.test/hooks?a=1' \
  -H 'Content-Type: application/json' \
  -H 'X-Sign: it'\''s' \
  --data-raw '{"event":"it'\''s paid"}'`
	if err != nil || got != want {
		t.Fatalf("curl = %s (%v)", got, err)
	}
	cut := detailCapture()
	cut.RequestBodyState = "truncated"
	if _, err := captureCurl(cut, "bash"); err == nil {
		t.Fatal("a truncated body became a curl command")
	}
	missing := detailCapture()
	missing.RequestBody = ""
	if _, err := captureCurl(missing, "bash"); err == nil {
		t.Fatal("a body that was not kept became an empty one")
	}
}

func TestTunnelReplaySendsTheEdit(t *testing.T) {
	client, _ := newInspectorTestServer(t, http.StatusOK, inspectorTestRouteJSON)
	var sent struct {
		Edit *struct {
			Method  string              `json:"method"`
			Path    string              `json:"path"`
			Headers map[string][]string `json:"headers"`
			Body    *string             `json:"body"`
		} `json:"edit"`
	}
	daemon := inspectorTestDaemon(t, func(writer http.ResponseWriter, request *http.Request) {
		sent.Edit = nil
		if err := json.NewDecoder(request.Body).Decode(&sent); err != nil {
			t.Error(err)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(writer, `{"operation_id":"op","method":"PUT","response_status":200}`)
	})
	ctx := wireInspectorTestClients(daemon, client)
	file := filepath.Join(t.TempDir(), "body.json")
	if err := os.WriteFile(file, []byte(`{"a":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runInspectorCommand(t, ctx, tunnelCobraCommandV1, "replay", "tun_01", "cap_01", "--route", "rte_01", "-X", "PUT", "--path", "/x?y=1", "-H", "X-A: 1", "-H", "Cookie:", "-d", "@"+file); err != nil {
		t.Fatal(err)
	}
	if e := sent.Edit; e == nil || e.Method != "PUT" || e.Path != "/x?y=1" || len(e.Headers["X-A"]) != 1 || e.Headers["Cookie"] == nil || len(e.Headers["Cookie"]) != 0 || e.Body == nil || *e.Body != `{"a":2}` {
		t.Fatalf("edit = %+v", sent.Edit)
	}
	if _, err := runInspectorCommand(t, ctx, tunnelCobraCommandV1, "replay", "tun_01", "cap_01", "--route", "rte_01"); err != nil || sent.Edit != nil {
		t.Fatalf("a plain replay carried an edit: %+v, %v", sent.Edit, err)
	}
}

func TestParseByteSize(t *testing.T) {
	for value, want := range map[string]int64{"0": 0, "500": 500, "500B": 500, "100kb": 100_000, "2 MB": 2_000_000, "1KiB": 1024} {
		if got, err := parseByteSize(value); err != nil || got != want {
			t.Fatalf("%q = %d, %v", value, got, err)
		}
	}
	for _, value := range []string{"", "KB", "-1", "1.5MB", "big", "99999999999999GB"} {
		if got, err := parseByteSize(value); err == nil {
			t.Fatalf("%q was read as %d", value, got)
		}
	}
}
