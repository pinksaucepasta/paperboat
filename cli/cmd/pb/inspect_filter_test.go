package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

type sharedInspectorCases struct {
	Now     time.Time          `json:"now"`
	Records []inspectorCapture `json:"records"`
	Filters []struct {
		Filter string   `json:"filter"`
		IDs    []string `json:"ids"`
	} `json:"filters"`
	HAR any `json:"har"`
}

func readSharedInspectorCases(t *testing.T) sharedInspectorCases {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("testdata", "inspector_shared.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases sharedInspectorCases
	if err := json.Unmarshal(content, &cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

func TestCaptureFilterReadsWhatTheConsoleReads(t *testing.T) {
	cases := readSharedInspectorCases(t)
	for _, each := range cases.Filters {
		matches, _ := captureFilter(each.Filter, cases.Now)
		got := []string{}
		for _, record := range cases.Records {
			if matches(record) {
				got = append(got, record.ID)
			}
		}
		if !slices.Equal(got, each.IDs) {
			t.Errorf("filter %q = %v, want %v", each.Filter, got, each.IDs)
		}
	}
	if _, wrong := captureFilter("status:abc hello", cases.Now); !slices.Equal(wrong, []string{"status:abc"}) {
		t.Errorf("wrong = %v", wrong)
	}
}

func TestCaptureHARIsWhatTheConsoleWrites(t *testing.T) {
	cases := readSharedInspectorCases(t)
	content, err := json.Marshal(captureHAR(cases.Records, "test", false))
	if err != nil {
		t.Fatal(err)
	}
	var got any
	if err := json.Unmarshal(content, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, cases.HAR) {
		want, _ := json.MarshalIndent(cases.HAR, "", " ")
		have, _ := json.MarshalIndent(got, "", " ")
		t.Fatalf("HAR = %s\nwant %s", have, want)
	}
	kept, err := json.Marshal(captureHAR(cases.Records, "test", true))
	if err != nil || !strings.Contains(string(kept), "sk_live_1") {
		t.Fatalf("--har-secrets removed a header: %v", err)
	}
}

func TestTunnelInspectFiltersAcrossPagesAndExports(t *testing.T) {
	client, _ := newInspectorTestServer(t, http.StatusOK, inspectorTestRouteJSON)
	record := func(id int, status int) string {
		return fmt.Sprintf(`{"id":"cap_%d","method":"GET","url":"https://app.example.test/%d","request_headers":{"Authorization":["Bearer secret"]},"response_status":%d,"started_at":"2026-09-08T00:00:00Z","finished_at":"2026-09-08T00:00:01Z"}`, id, id, status)
	}
	pages := map[string]string{
		"":      `{"records":[` + record(1, 200) + `,` + record(2, 500) + `],"next_cursor":"cap_2"}`,
		"cap_2": `{"records":[` + record(3, 200) + `,` + record(4, 503) + `,` + record(5, 500) + `],"next_cursor":""}`,
	}
	daemon := inspectorTestDaemon(t, func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(writer, pages[request.URL.Query().Get("cursor")])
	})
	ctx := wireInspectorTestClients(daemon, client)
	output, err := runInspectorCommand(t, ctx, tunnelCobraCommandV1, "inspect", "tun_01", "--filter", "status:5xx", "--limit", "2")
	if err != nil || strings.Contains(output, "cap_1\t") || !strings.Contains(output, "cap_2\t") || !strings.Contains(output, "cap_4\t") || !strings.Contains(output, "Next cursor: cap_4") {
		t.Fatalf("filtered list: err=%v output=%q", err, output)
	}
	path := filepath.Join(t.TempDir(), "requests.har")
	output, err = runInspectorCommand(t, ctx, tunnelCobraCommandV1, "inspect", "tun_01", "--har", path)
	if err != nil || !strings.Contains(output, "Wrote 5 captures") {
		t.Fatalf("export: err=%v output=%q", err, output)
	}
	content, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(content), "Bearer secret") || strings.Count(string(content), "startedDateTime") != 5 {
		t.Fatalf("exported file: err=%v %s", err, content)
	}
	for _, args := range [][]string{{"--filter", "status:abc"}, {"--har-secrets"}, {"--har", path, "--purge"}} {
		if _, err := runInspectorCommand(t, ctx, tunnelCobraCommandV1, append([]string{"inspect", "tun_01"}, args...)...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}

func TestCaptureHARIsForItsOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Perm always says 0666 there")
	}
	path := filepath.Join(t.TempDir(), "requests.har")
	if err := os.WriteFile(path, []byte("before"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeCaptureHAR(path, nil, false); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("HAR file %v %v, want 0600", info, err)
	}
}
