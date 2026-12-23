package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/spf13/cobra"
)

func daemonListHandler(t *testing.T, hits *atomic.Int32, grant *string, status int, body string) http.HandlerFunc {
	t.Helper()
	return func(writer http.ResponseWriter, request *http.Request) {
		hits.Add(1)
		*grant = request.Header.Get("X-Paperboat-Inspector-Grant")
		if request.Header.Get("Authorization") != "" {
			t.Errorf("daemon request carried an Authorization bearer")
		}
		query := request.URL.Query()
		if query.Get("kind") != "tunnel" || query.Get("resource") != "tun_01" || query.Get("route") != "rte_01" {
			t.Errorf("daemon scope = %v", query)
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(status)
		_, _ = fmt.Fprint(writer, body)
	}
}

const inspectorTestPage = `{"schema":"paperboat.inspector/v1","kind":"capture_page","resource_id":"tun_01","records":[{"id":"cap_01","resource_id":"rte_01","method":"POST","url":"https://app.example.test/api/items","request_headers":{"Authorization":["Bearer secret"]},"response_headers":{},"request_body_state":"complete","response_body_state":"complete","response_status":200,"error_code":"none","state":"complete","started_at":"2026-09-08T00:00:00Z","finished_at":"2026-09-08T00:00:01Z"}],"next_cursor":""}`

func TestTunnelInspectIssuesAsUserAndLists(t *testing.T) {
	client, fixture := newInspectorTestServer(t, http.StatusOK, inspectorTestRouteJSON)
	var hits atomic.Int32
	var grant string
	daemon := inspectorTestDaemon(t, daemonListHandler(t, &hits, &grant, http.StatusOK, inspectorTestPage))
	ctx := wireInspectorTestClients(daemon, client)
	output, err := runInspectorCommand(t, ctx, tunnelCobraCommandV1, "inspect", "tun_01")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, "cap_01") || !strings.Contains(output, "POST") {
		t.Fatalf("output = %q", output)
	}
	if len(fixture.issued) != 1 {
		t.Fatalf("issuances = %d, want 1", len(fixture.issued))
	}
	issued := fixture.issued[0]
	if issued["resource_kind"] != "tunnel" || issued["resource_id"] != "tun_01" || issued["route_id"] != "rte_01" || issued["action"] != "inspect" {
		t.Fatalf("issuance scope = %v", issued)
	}
	if hits.Load() != 1 || grant != "grant-for-inspect" {
		t.Fatalf("daemon hits=%d grant=%q", hits.Load(), grant)
	}
}

func TestTunnelInspectMarksAReplayAndJSONCarriesIt(t *testing.T) {
	page := strings.Replace(inspectorTestPage, `"state":"complete",`, `"state":"complete","replay_of":"cap_00",`, 1)
	client, _ := newInspectorTestServer(t, http.StatusOK, inspectorTestRouteJSON)
	var hits atomic.Int32
	var grant string
	daemon := inspectorTestDaemon(t, daemonListHandler(t, &hits, &grant, http.StatusOK, page))
	ctx := wireInspectorTestClients(daemon, client)
	output, err := runInspectorCommand(t, ctx, tunnelCobraCommandV1, "inspect", "tun_01")
	if err != nil || !strings.Contains(output, "replay of cap_00") {
		t.Fatalf("a replay is not marked: err=%v output=%q", err, output)
	}
	output, err = runInspectorCommand(t, ctx, tunnelCobraCommandV1, "inspect", "tun_01", "--json")
	if err != nil || !strings.Contains(output, `"replay_of":"cap_00"`) {
		t.Fatalf("json drops replay_of: err=%v output=%q", err, output)
	}
}

func TestTunnelInspectListsStartTimesInTheViewersTimeZone(t *testing.T) {
	previous := time.Local
	time.Local = time.FixedZone("viewer", 5*3600+1800)
	t.Cleanup(func() { time.Local = previous })
	client, _ := newInspectorTestServer(t, http.StatusOK, inspectorTestRouteJSON)
	var hits atomic.Int32
	var grant string
	daemon := inspectorTestDaemon(t, daemonListHandler(t, &hits, &grant, http.StatusOK, inspectorTestPage))
	ctx := wireInspectorTestClients(daemon, client)
	output, err := runInspectorCommand(t, ctx, tunnelCobraCommandV1, "inspect", "tun_01")
	if err != nil || !strings.Contains(output, "2026-09-08T05:30:00+05:30") {
		t.Fatalf("start time is not in the viewer's zone: err=%v output=%q", err, output)
	}
}

func TestTunnelInspectRetriesOnceWithFreshIssuance(t *testing.T) {
	client, fixture := newInspectorTestServer(t, http.StatusOK, inspectorTestRouteJSON)
	var hits atomic.Int32
	daemon := inspectorTestDaemon(t, func(writer http.ResponseWriter, request *http.Request) {
		if hits.Add(1) == 1 {
			writer.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(writer, `{"schema":"paperboat.inspector/v1","kind":"error","code":"inspector_forbidden"}`)
			return
		}
		if request.Header.Get("X-Paperboat-Inspector-Grant") == "" {
			t.Error("retry carried no grant")
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(writer, inspectorTestPage)
	})
	ctx := wireInspectorTestClients(daemon, client)
	output, err := runInspectorCommand(t, ctx, tunnelCobraCommandV1, "inspect", "tun_01")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, "cap_01") {
		t.Fatalf("output = %q", output)
	}
	if len(fixture.issued) != 2 {
		t.Fatalf("issuances = %d, want exactly one retry", len(fixture.issued))
	}
	if hits.Load() != 2 {
		t.Fatalf("daemon hits=%d, want denied + retried page", hits.Load())
	}
}

func TestTunnelInspectSurfacesDoubleDenial(t *testing.T) {
	client, fixture := newInspectorTestServer(t, http.StatusOK, inspectorTestRouteJSON)
	var hits atomic.Int32
	daemon := inspectorTestDaemon(t, func(writer http.ResponseWriter, request *http.Request) {
		hits.Add(1)
		writer.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(writer, `{"schema":"paperboat.inspector/v1","kind":"error","code":"inspector_forbidden"}`)
	})
	ctx := wireInspectorTestClients(daemon, client)
	_, err := runInspectorCommand(t, ctx, tunnelCobraCommandV1, "inspect", "tun_01")
	if err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("err = %v, want denial", err)
	}
	if len(fixture.issued) != 2 || hits.Load() != 2 {
		t.Fatalf("issuances=%d hits=%d, want single retry then surface", len(fixture.issued), hits.Load())
	}
}

func TestTunnelInspectIssuanceDeniedContactsNoDaemon(t *testing.T) {
	client, _ := newInspectorTestServer(t, http.StatusForbidden, inspectorTestRouteJSON)
	daemon := inspectorTestDaemon(t, func(writer http.ResponseWriter, request *http.Request) {
		t.Error("denied issuance must not contact the daemon")
	})
	ctx := wireInspectorTestClients(daemon, client)
	_, err := runInspectorCommand(t, ctx, tunnelCobraCommandV1, "inspect", "tun_01")
	if err == nil {
		t.Fatal("denied issuance succeeded")
	}
}

func TestTunnelInspectRequiresRouteFlagForSeveralRoutes(t *testing.T) {
	second := strings.Replace(inspectorTestRouteJSON, `"rte_01"`, `"rte_02"`, -1)
	second = strings.Replace(second, `"web"`, `"alt"`, 1)
	client, fixture := newInspectorTestServer(t, http.StatusOK, inspectorTestRouteJSON+","+second)
	var hits atomic.Int32
	daemon := inspectorTestDaemon(t, func(writer http.ResponseWriter, request *http.Request) {
		hits.Add(1)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(writer, `{"schema":"paperboat.inspector/v1","kind":"capture_page","resource_id":"tun_01","records":[],"next_cursor":""}`)
	})
	ctx := wireInspectorTestClients(daemon, client)
	_, err := runInspectorCommand(t, ctx, tunnelCobraCommandV1, "inspect", "tun_01")
	if err == nil || !strings.Contains(err.Error(), "--route") {
		t.Fatalf("err = %v, want --route guidance", err)
	}
	if hits.Load() != 0 || len(fixture.issued) != 0 {
		t.Fatalf("ambiguous target contacted daemon (%d) or issued (%d)", hits.Load(), len(fixture.issued))
	}
	output, err := runInspectorCommand(t, ctx, tunnelCobraCommandV1, "inspect", "tun_01", "--route", "rte_02", "--json")
	if err != nil {
		t.Fatal(err)
	}
	_ = output
	if len(fixture.issued) != 1 || fixture.issued[0]["route_id"] != "rte_02" {
		t.Fatalf("issuance scope = %v", fixture.issued)
	}
	if hits.Load() != 1 {
		t.Fatalf("daemon hits=%d, want 1", hits.Load())
	}
}

func TestTunnelReplayShowsSideEffects(t *testing.T) {
	client, _ := newInspectorTestServer(t, http.StatusOK, inspectorTestRouteJSON)
	daemon := inspectorTestDaemon(t, func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(writer, `{"schema":"paperboat.inspector/v1","kind":"replay","operation_id":"replay_abc","capture_id":"cap_01","resource_id":"rte_01","method":"POST","url":"https://app.example.test/api","request_body_state":"complete","response_status":200,"response_body_state":"complete","replay_record_id":"cap_02","side_effects":"may repeat","started_at":"2026-09-08T00:00:00Z","finished_at":"2026-09-08T00:00:01Z","error_code":"none"}`)
	})
	ctx := wireInspectorTestClients(daemon, client)
	output, err := runInspectorCommand(t, ctx, tunnelCobraCommandV1, "replay", "tun_01", "cap_01", "--idempotency-key", "key_01", "--route", "rte_01")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"replay_abc", "Side effects", "key_01"} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q: %q", want, output)
		}
	}
}

func TestPreviewAliasExposesSameInspectorControls(t *testing.T) {
	client, fixture := newInspectorTestServer(t, http.StatusOK, inspectorTestRouteJSON)
	var hits atomic.Int32
	daemon := inspectorTestDaemon(t, func(writer http.ResponseWriter, request *http.Request) {
		hits.Add(1)
		query := request.URL.Query()
		if query.Get("resource") != "tunnel_01" || query.Get("route") != "rte_tunnel_01_default" {
			t.Errorf("temporary tunnel scope = %v", query)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(writer, `{"schema":"paperboat.inspector/v1","kind":"capture_page","resource_id":"tunnel_01","records":[],"next_cursor":""}`)
	})
	ctx := wireInspectorTestClients(daemon, client)
	temporary := previewCobraCommandV1()
	var output strings.Builder
	temporary.SetOut(&output)
	temporary.SetErr(&output)
	temporary.SetArgs([]string{"inspect", "tunnel_01"})
	if err := temporary.ExecuteContext(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "No captures") {
		t.Fatalf("alias output = %q", output.String())
	}
	if len(fixture.issued) != 1 || fixture.issued[0]["resource_kind"] != "tunnel" || fixture.issued[0]["action"] != "inspect" {
		t.Fatalf("alias issuance scope = %v", fixture.issued)
	}
}

func TestPreviewAndTunnelCommandTrees(t *testing.T) {
	for path, root := range map[string]func() *cobra.Command{"tunnel": tunnelCobraCommandV1, "preview": previewCobraCommandV1} {
		for _, child := range []string{"inspect", "replay"} {
			if command, _, err := root().Find([]string{child}); err != nil || command == nil {
				t.Fatalf("%s %s missing: %v", path, child, err)
			}
		}
	}
}

func TestTunnelReplayTransportFailurePreservesGeneratedRecoveryKey(t *testing.T) {
	client, _ := newInspectorTestServer(t, http.StatusOK, inspectorTestRouteJSON)
	var hits atomic.Int32
	daemon := inspectorTestDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	})
	ctx := wireInspectorTestClients(daemon, client)
	output, err := runInspectorCommand(t, ctx, tunnelCobraCommandV1, "replay", "tun_01", "cap_01", "--route", "rte_01", "--json")
	var result struct {
		IdempotencyKey string `json:"idempotency_key"`
	}
	if jsonErr := json.Unmarshal([]byte(output), &result); jsonErr != nil {
		t.Fatal(jsonErr)
	}
	parsed, parseErr := uuid.Parse(strings.TrimPrefix(result.IdempotencyKey, "operation_"))
	if err == nil || parseErr != nil || parsed.Version() != 4 || parsed.Variant() != uuid.RFC4122 || "operation_"+parsed.String() != result.IdempotencyKey || !strings.Contains(err.Error(), "--idempotency-key "+result.IdempotencyKey) {
		t.Fatalf("missing recovery instruction: %v", err)
	}
	if !strings.Contains(output, `"side_effects":"unknown"`) {
		t.Fatalf("missing machine recovery result: %q", output)
	}
	if hits.Load() != 1 {
		t.Fatalf("ambiguous request retried %d times", hits.Load())
	}
}

// F7-07: a temporary tunnel whose capture was never enabled (or was purged) has no captures; listing says so.
func TestTunnelInspectListWithCaptureNeverEnabledShowsNoCaptures(t *testing.T) {
	client, _ := newInspectorTestServer(t, http.StatusOK, inspectorTestRouteJSON)
	var hits atomic.Int32
	var grant string
	daemon := inspectorTestDaemon(t, daemonListHandler(t, &hits, &grant, http.StatusNotFound, `{"schema":"paperboat.inspector/v1","kind":"error","code":"inspector_not_enabled"}`))
	ctx := wireInspectorTestClients(daemon, client)
	output, err := runInspectorCommand(t, ctx, tunnelCobraCommandV1, "inspect", "tun_01")
	if err != nil || !strings.Contains(output, "No captures retained") || !strings.Contains(output, "Enable capture first") {
		t.Fatalf("output=%q err=%v", output, err)
	}
}
