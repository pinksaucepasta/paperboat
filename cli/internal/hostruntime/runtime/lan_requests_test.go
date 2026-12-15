//go:build darwin || linux || windows

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	clientconfig "github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
)

type lanTestMachineAuth struct{}

func (lanTestMachineAuth) Token(context.Context) (string, error) { return "machine-token", nil }
func (lanTestMachineAuth) Proof(context.Context, string, string, string, []byte) ([]byte, error) {
	return []byte("proof"), nil
}

// One pull runs every queued kind of LAN work with machine proof and reports each result on its path.
func TestLANRequestsRunWakeProbeAndDiscovery(t *testing.T) {
	requestedAt := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	posted := map[string][]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer machine-token" || r.Header.Get("X-Paperboat-Machine-Proof") == "" {
			t.Errorf("%s %s without machine proof", r.Method, r.URL.Path)
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/runtime-lan-requests" {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"discovery": map[string]any{"requested_at": requestedAt, "warm": true},
				"wakes":     []map[string]any{{"id": "wake_1", "mac": "aa:bb:cc:dd:ee:01", "target": "192.168.1.20"}, {"id": "wake_2", "mac": "nope", "target": "192.168.1.21"}},
				"probes":    []map[string]any{{"id": "probe_1", "target": "192.168.1.30"}},
			}})
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		mu.Lock()
		posted[r.URL.Path] = append(posted[r.URL.Path], body)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	client := api.New(srv.URL, clientconfig.Credential{}, srv.Client())
	client.SetMachineAuth(lanTestMachineAuth{})
	operations := 0
	var woke []string
	service := &lanRequestService{client: client, operationID: func() (string, error) { operations++; return fmt.Sprintf("operation_%d", operations), nil },
		scan: func(_ context.Context, warm bool) ([]lanscan.Neighbor, error) {
			if !warm {
				t.Error("warm request not passed on")
			}
			return []lanscan.Neighbor{{IP: "192.168.1.20", MAC: "aa:bb:cc:dd:ee:01", Names: []string{"nas"}, Sources: []string{"arp", "mdns"}, MDNSServices: []lanscan.MDNSService{{Type: "_ssh._tcp", Port: 22}}}}, nil
		},
		probe: func(_ context.Context, host string) ([]int, error) {
			if host != "192.168.1.30" {
				t.Errorf("probed %s", host)
			}
			return []int{22, 80}, nil
		},
		wake: func(mac net.HardwareAddr, target netip.Addr) error {
			woke = append(woke, mac.String()+"@"+target.String())
			return nil
		},
	}
	if err := service.pull(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(woke, []string{"aa:bb:cc:dd:ee:01@192.168.1.20"}) {
		t.Fatalf("woke %v", woke)
	}
	if acks := posted["/v1/runtime-wakes/wake_1/ack"]; len(acks) != 1 || acks[0]["error"] != nil {
		t.Fatalf("wake_1 ack = %v", acks)
	}
	if acks := posted["/v1/runtime-wakes/wake_2/ack"]; len(acks) != 1 || acks[0]["error"] == nil {
		t.Fatalf("wake_2 ack = %v, want an error for the bad MAC", acks)
	}
	reports := posted["/v1/runtime-discoveries"]
	if len(reports) != 2 || reports[0]["probe_id"] != "probe_1" || fmt.Sprint(reports[0]["open_ports"]) != "[22 80]" {
		t.Fatalf("reports = %v", reports)
	}
	items, _ := reports[1]["items"].([]any)
	if reports[1]["requested_at"] != requestedAt.Format(time.RFC3339) || len(items) != 1 || reports[1]["error"] != nil {
		t.Fatalf("discovery report = %v", reports[1])
	}
	item := items[0].(map[string]any)
	if item["ip"] != "192.168.1.20" || fmt.Sprint(item["names"]) != "[nas]" || fmt.Sprint(item["mdns_services"]) != "[map[port:22 type:_ssh._tcp]]" {
		t.Fatalf("item = %v", item)
	}
}

// A failed scan still answers the request, with empty items and the reason.
func TestLANRequestsReportScanFailure(t *testing.T) {
	var report map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"discovery": map[string]any{"requested_at": time.Now().UTC()}, "wakes": []any{}, "probes": []any{}}})
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&report)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	client := api.New(srv.URL, clientconfig.Credential{}, srv.Client())
	client.SetMachineAuth(lanTestMachineAuth{})
	service := &lanRequestService{client: client, operationID: func() (string, error) { return "operation", nil },
		scan: func(context.Context, bool) ([]lanscan.Neighbor, error) {
			return nil, errors.New("no interface could send an mDNS query")
		}}
	if err := service.pull(context.Background()); err != nil {
		t.Fatal(err)
	}
	if items, ok := report["items"].([]any); !ok || len(items) != 0 || report["error"] != "no interface could send an mDNS query" {
		t.Fatalf("report = %v", report)
	}
}
