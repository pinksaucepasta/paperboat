//go:build linux

package mobile

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
)

// A published LAN host, and a host of a published subnet, answer at their own address and name on any port; the
// connection goes to that service, never to a port of the machine.
func TestPublishedHostsAnswerEveryApp(t *testing.T) {
	x := newVPNTest(t, nil)
	x.c.inventory.set(0, []api.UserMachine{{ID: "mch_1", Alias: "Homelab", State: "online", Online: true, NetworkApproved: true, AssignedIP: "127.100.1.7", InstallationGeneration: 1}},
		[]api.MachineServicesMachine{{MachineID: "mch_1", Alias: "Homelab", InstallationGeneration: 1, ExpiresAt: time.Now().Add(time.Hour), LANServices: []api.LANService{
			{ID: "svc_nas", Name: "nas", Kind: "host", Target: "192.168.1.20", Ports: "22", Address: "127.100.128.5"},
			{ID: "svc_net", Name: "lan", Kind: "subnet", Target: "192.168.1.0/24", Hosts: []api.SubnetHost{{IP: "192.168.1.50", Address: "127.100.128.6"}}},
		}}}, "example.test")
	var mu sync.Mutex
	var dialed []string
	x.v.gateway.dialService = func(_ context.Context, id string, port int) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, id+" "+strconv.Itoa(port))
		mu.Unlock()
		if port != 22 {
			return nil, errors.New("nothing is answering")
		}
		app, host := net.Pipe()
		go func() { _, _ = io.WriteString(host, id); _ = host.Close() }()
		return app, nil
	}
	dial := func(last byte, port uint16) (string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		conn, err := gonet.DialContextTCP(ctx, x.app, tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4([4]byte{100, 127, 128, last}), Port: port}, ipv4.ProtocolNumber)
		if err != nil {
			return "", err
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		got, _ := io.ReadAll(conn)
		return string(got), nil
	}
	for last, want := range map[byte]string{5: "svc_nas", 6: "svc_net/192.168.1.50"} {
		if got, err := dial(last, 22); err != nil || got != want {
			t.Errorf("100.127.128.%d:22 answered %q, %v; want %q", last, got, err, want)
		}
	}
	if _, err := dial(5, 5432); err == nil {
		t.Error("a port nothing answers on connected")
	}
	mu.Lock()
	before := len(dialed)
	mu.Unlock()
	if _, err := dial(9, 22); err == nil {
		t.Error("an address no service has connected")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(dialed) != before || len(x.dials()) != 0 {
		t.Errorf("an unknown address was dialed, or a service was dialed as a machine port: %v", dialed)
	}
	for name, want := range map[string]string{"nas.homelab": "100.127.128.5", "192.168.1.50.homelab": "100.127.128.6", "8080.nas.homelab": "100.127.0.1", "homelab": "100.127.1.7"} {
		if got, ok := x.v.dns.lookup(t.Context(), name); !ok || got != netip.MustParseAddr(want) {
			t.Errorf("%s is %v, want %s", name, got, want)
		}
	}
	if _, route, _ := x.c.inventory.routeSnapshot(); route["nas.homelab.example.test"].ServiceID != "svc_nas" {
		t.Errorf("the gateway has no route for the service's name: %v", route)
	}
}

// A machine only a service is allowed on is not in the list: its service answers by address and name, the machine does not.
func TestAServiceOfAMachineNotListedAnswers(t *testing.T) {
	x := newVPNTest(t, nil)
	x.c.inventory.set(0, []api.UserMachine{}, []api.MachineServicesMachine{{MachineID: "mch_team", Alias: "Lab", InstallationGeneration: 1, ExpiresAt: time.Now().Add(time.Hour),
		Services:    []api.MachineServicePort{{Port: 8080}},
		LANServices: []api.LANService{{ID: "svc_nas", Name: "nas", Kind: "host", Target: "192.168.1.20", Ports: "80", Address: "127.100.128.5"}}}}, "example.test")
	if host, ok := x.c.inventory.lanAt(netip.MustParseAddr("100.127.128.5")); !ok || !host.online || host.name != "nas.lab.example.test" {
		t.Errorf("the service is %+v, %v", host, ok)
	}
	if row := x.c.inventory.lanRows()["mch_team"][0]; row["address"] != "100.127.128.5" || row["localAddress"] != "127.100.128.5" {
		t.Errorf("the service's row = %v, want its phone and computer IPs", row)
	}
	_, routes, _ := x.c.inventory.routeSnapshot()
	if len(routes) != 1 || routes["nas.lab.example.test"].ServiceID != "svc_nas" {
		t.Errorf("routes = %+v, want the service alone", routes)
	}
	if _, ok := x.v.dns.lookup(t.Context(), "lab"); ok {
		t.Error("the machine itself has a name")
	}
}

// Wake's page: the hosts' network cards and last wakes; a refusal the app words itself keeps its code.
func TestWakeStatusAndRefusals(t *testing.T) {
	refusal := "machine_offline"
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			refuse(w, http.StatusConflict, refusal)
			return
		}
		if r.URL.Query().Get("machine_id") != "mch_nas" {
			t.Errorf("listed %q", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"items":[{"id":"svc_a","kind":"host","mac":"3c:5a:b4:12:9f:01","wake":{"state":"not_sent","error":"no route"}},`+
			`{"id":"svc_b","kind":"host"},{"id":"svc_net","kind":"subnet"}]}}`)
	})
	items := call(t, c, "service.wakeStatus", `{"machineId":"mch_nas"}`)["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("items = %v, want the two hosts", items)
	}
	if got := items[0].(map[string]any); got["mac"] != "3c:5a:b4:12:9f:01" || got["state"] != "not_sent" || got["error"] != "no route" {
		t.Errorf("first = %v", got)
	}
	if got := items[1].(map[string]any); got["mac"] != "" || got["state"] != nil {
		t.Errorf("second = %v", got)
	}
	for _, refusal = range []string{"machine_offline", "no_mac"} {
		if got := callCode(c, "service.wake", `{"serviceId":"svc_a"}`); got != refusal {
			t.Errorf("wake refused with %q, the app got %q", refusal, got)
		}
	}
}
