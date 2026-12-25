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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	clientconfig "github.com/pinksaucepasta/paperboat/cli/internal/config"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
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
				"wakes":     []map[string]any{{"service_id": "svc_1", "mac": "aa:bb:cc:dd:ee:01", "target": "192.168.1.20", "requested_at": requestedAt, "ports": []int{8081}}, {"service_id": "svc_2", "mac": "nope", "target": "192.168.1.21", "requested_at": requestedAt}},
				"probes":    []map[string]any{{"service_id": "svc_3", "target": "192.168.1.30", "requested_at": requestedAt}},
				"macs":      []map[string]any{{"service_id": "svc_4", "target": "192.168.1.40"}, {"service_id": "svc_5", "target": "192.168.1.41"}},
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
	var operations atomic.Int32
	var woke []string
	service := &lanRequestService{client: client, operationID: func() (string, error) { return fmt.Sprintf("operation_%d", operations.Add(1)), nil },
		scan: func(_ context.Context, warm bool) ([]wire.Neighbor, error) {
			if !warm {
				t.Error("warm request not passed on")
			}
			return []wire.Neighbor{{IP: "192.168.1.20", MAC: "aa:bb:cc:dd:ee:01", Names: []string{"nas"}, Sources: []string{"arp", "mdns"}, MDNSServices: []wire.MDNSService{{Type: "_ssh._tcp", Port: 22}}}}, nil
		},
		probe: func(_ context.Context, host string) ([]int, []int, error) {
			if host != "192.168.1.30" {
				t.Errorf("probed %s", host)
			}
			return []int{22, 80}, []int{53}, nil
		},
		wake: func(mac net.HardwareAddr, target netip.Addr) error {
			woke = append(woke, mac.String()+"@"+target.String())
			return nil
		},
		up: func(_ context.Context, host string, ports []int) (bool, error) {
			return host == "192.168.1.20" && slices.Equal(ports, []int{8081}), nil
		},
		neighbor: func(_ context.Context, target netip.Addr) (string, error) {
			if target.String() == "192.168.1.41" { // still off
				return "", nil
			}
			return "aa:bb:cc:dd:ee:30", nil
		},
	}
	if _, err := service.pull(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(woke, []string{"aa:bb:cc:dd:ee:01@192.168.1.20"}) {
		t.Fatalf("woke %v", woke)
	}
	service.watching.Wait()
	// The packet that could not be sent is reported at once with why; the device that answers, as on.
	var woken, reports []map[string]any
	for _, report := range posted["/v1/runtime-discoveries"] {
		if result, ok := report["woke"].(map[string]any); ok {
			woken = append(woken, result)
		} else {
			reports = append(reports, report)
		}
	}
	slices.SortFunc(woken, func(a, b map[string]any) int {
		return strings.Compare(fmt.Sprint(a["service_id"]), fmt.Sprint(b["service_id"]))
	})
	if len(woken) != 2 || woken[0]["answered"] != true || woken[0]["error"] != nil || woken[1]["answered"] != false || woken[1]["error"] == nil {
		t.Fatalf("wake reports = %v", woken)
	}
	if len(posted) != 1 || len(reports) != 2 {
		t.Fatalf("posted = %v", posted)
	}
	probe, _ := reports[0]["probe"].(map[string]any)
	if probe["mac"] != "aa:bb:cc:dd:ee:30" || probe["service_id"] != "svc_3" || probe["requested_at"] != requestedAt.Format(time.RFC3339) || fmt.Sprint(probe["open_ports"]) != "[22 80]" || fmt.Sprint(probe["open_udp_ports"]) != "[53]" {
		t.Fatalf("probe report = %v", reports[0])
	}
	items, _ := reports[1]["items"].([]any)
	if reports[1]["requested_at"] != requestedAt.Format(time.RFC3339) || len(items) != 1 || reports[1]["error"] != nil {
		t.Fatalf("discovery report = %v", reports[1])
	}
	item := items[0].(map[string]any)
	if item["ip"] != "192.168.1.20" || fmt.Sprint(item["names"]) != "[nas]" || fmt.Sprint(item["mdns_services"]) != "[map[port:22 type:_ssh._tcp]]" {
		t.Fatalf("item = %v", item)
	}
	// The host that answers is reported once; the one still off stays on the list.
	before := len(posted["/v1/runtime-discoveries"])
	service.learnPass(context.Background())
	service.learnPass(context.Background())
	learned := posted["/v1/runtime-discoveries"][before:]
	if len(learned) != 1 || fmt.Sprint(learned[0]["learned"]) != "map[mac:aa:bb:cc:dd:ee:30 service_id:svc_4 target:192.168.1.40]" {
		t.Fatalf("learned reports = %v", learned)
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
		scan: func(context.Context, bool) ([]wire.Neighbor, error) {
			return nil, errors.New("no interface could send an mDNS query")
		}}
	if _, err := service.pull(context.Background()); err != nil {
		t.Fatal(err)
	}
	if items, ok := report["items"].([]any); !ok || len(items) != 0 || report["error"] != "no interface could send an mDNS query" {
		t.Fatalf("report = %v", report)
	}
}
