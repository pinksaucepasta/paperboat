//go:build linux

package appcore

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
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
			{ID: "svc_nas", Name: "nas", Names: []string{"nas.homelab"}, Kind: "host", Target: "192.168.1.20", Ports: "22", Address: "127.100.128.5"},
			{ID: "svc_tv", Name: "tv", Names: []string{"tv", "tv.homelab"}, Kind: "host", Target: "192.168.1.30", Ports: "8096", Address: "127.100.128.7"},
			{ID: "svc_mask", Name: "homelab", Names: []string{"homelab"}, Kind: "host", Target: "192.168.1.31", Ports: "22", Address: "127.100.128.8"}, // the machine keeps its name
			{ID: "svc_web", Name: "web", Names: []string{"web", "web.tv", "web.tv.homelab"}, Kind: "host_port", Target: "192.168.1.30", Port: 8000},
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
	for last, want := range map[byte]string{5: "svc_nas", 6: "svc_net/127.100.128.6"} {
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
	// http to a device that lists nothing on 80 is its page, never a dial to it.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, err := gonet.DialContextTCP(ctx, x.app, tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4([4]byte{100, 127, 128, 5}), Port: 80}, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatalf("http to the device: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: 100.127.128.5\r\nConnection: close\r\n\r\n")
	if page, _ := io.ReadAll(conn); !strings.Contains(string(page), "<h1>nas.homelab</h1>") || !strings.Contains(string(page), "Published services") {
		t.Errorf("http://100.127.128.5/ answered %q", page)
	}
	if len(dialed) != before {
		t.Errorf("the device was dialed for its page: %v", dialed)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(dialed) != before || len(x.dials()) != 0 {
		t.Errorf("an unknown address was dialed, or a service was dialed as a machine port: %v", dialed)
	}
	for name, want := range map[string]string{"nas.homelab": "100.127.128.5", "192.168.1.50.homelab": "100.127.128.6", "127.100.128.6.homelab": "100.127.128.6", "127.100.128.5.homelab": "100.127.128.5", "8080.nas.homelab": "100.127.0.1", "homelab": "100.127.1.7",
		"tv": "100.127.128.7", "tv.homelab": "100.127.128.7", "8000.tv": "100.127.0.1", "web": "100.127.0.1", "web.tv": "100.127.0.1", "web.tv.homelab": "100.127.0.1"} {
		if got, ok := x.v.dns.lookup(t.Context(), name); !ok || got != netip.MustParseAddr(want) {
			t.Errorf("%s is %v, want %s", name, got, want)
		}
	}
	if _, route, _ := x.c.inventory.routeSnapshot(); route["nas.homelab.example.test"].ServiceID != "svc_nas" || route["tv.example.test"].ServiceID != "svc_tv" || route["tv.homelab.example.test"].ServiceID != "svc_tv" || route["homelab.example.test"].ServiceID != "" {
		t.Errorf("the gateway has no route for the service's name: %v", route)
	} else if web := route["web.tv.example.test"]; web != route["web.example.test"] || web != route["web.tv.homelab.example.test"] || web.ServiceID != "svc_web" || web.Port != 8000 || !web.OnePort {
		t.Errorf("an app on another device is %+v", web)
	}
}

// A machine only a service is allowed on is not in the list: its service answers by address and name, the machine does not.
func TestAServiceOfAMachineNotListedAnswers(t *testing.T) {
	x := newVPNTest(t, nil)
	x.c.inventory.set(0, []api.UserMachine{}, []api.MachineServicesMachine{{MachineID: "mch_team", Alias: "Lab", InstallationGeneration: 1, ExpiresAt: time.Now().Add(time.Hour),
		Services:    []api.MachineServicePort{{Port: 8080}},
		LANServices: []api.LANService{{ID: "svc_nas", Name: "nas", Names: []string{"nas.lab"}, Kind: "host", Target: "192.168.1.20", Ports: "80", Address: "127.100.128.5"}}}}, "example.test")
	if host, ok := x.c.inventory.lanAt(netip.MustParseAddr("100.127.128.5")); !ok || !host.online || host.name != "nas.lab.example.test" {
		t.Errorf("the service is %+v, %v", host, ok)
	}
	_, routes, _ := x.c.inventory.routeSnapshot()
	if len(routes) != 1 || routes["nas.lab.example.test"].ServiceID != "svc_nas" {
		t.Errorf("routes = %+v, want the service alone", routes)
	}
	if _, ok := x.v.dns.lookup(t.Context(), "lab"); ok {
		t.Error("the machine itself has a name")
	}
}

// The Services list is the server's, as the console's: its names under the shown domain, a machine's port at the
// machine's addresses, a subnet's devices from the listing, and the machine last when it is an exit node. A Wake refusal
// the app words itself keeps its code.
func TestServicesListAndWakeRefusals(t *testing.T) {
	refusal := "machine_offline"
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			refuse(w, http.StatusConflict, refusal)
			return
		}
		if r.URL.Path != "/v1/services" || r.URL.Query().Get("machine_id") != "mch_nas" {
			t.Errorf("listed %s", r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"items":[`+
			`{"id":"svc_app","name":"apple","kind":"port","scope":"machine","port":5000,"fqdn":"apple.nas.example.test","reachable_by_you":true},`+
			`{"id":"svc_a","name":"printer","kind":"host","scope":"machine","fqdn":"printer.nas.example.test","target":"192.168.1.20","ports":[80],"address":"127.100.128.5","mac":"3c:5a:b4:12:9f:01","wake":{"state":"not_sent","error":"no route"}},`+
			`{"id":"svc_net","name":"office","kind":"subnet","scope":"machine","fqdn":"office.nas.example.test","target":"192.168.1.0/24","host_count":1,"reachable_by_you":true}]}}`)
	})
	c.inventory.set(0, []api.UserMachine{{ID: "mch_nas", Alias: "nas", AssignedIP: "127.100.1.7", ExitNodeOffered: true}}, []api.MachineServicesMachine{{MachineID: "mch_nas", Alias: "nas",
		LANServices: []api.LANService{{ID: "svc_net", Kind: "subnet", Hosts: []api.SubnetHost{{IP: "192.168.1.50", Address: "127.100.128.6", Ports: "22"}}}}}}, "example.test")
	items := call(t, c, "services.list", `{"machineId":"mch_nas"}`)["items"].([]any)
	if len(items) != 4 {
		t.Fatalf("items = %v, want three services and the exit node", items)
	}
	row := func(i int) map[string]any { return items[i].(map[string]any) }
	if got := row(0); got["host"] != "apple.nas.example.test" || got["ports"] != "5000" || got["address"] != "100.127.1.7:5000" || got["localAddress"] != "127.100.1.7:5000" || got["noAccess"] != false {
		t.Errorf("port = %v", got)
	}
	if got := row(1); got["address"] != "100.127.128.5" || got["mac"] != "3c:5a:b4:12:9f:01" || got["wakeState"] != "not_sent" || got["wakeError"] != "no route" || got["noAccess"] != true {
		t.Errorf("host = %v", got)
	}
	device := row(2)["devices"].([]any)[0].(map[string]any)
	if device["target"] != "192.168.1.50" || device["address"] != "100.127.128.6" || device["host"] != "192.168.1.50.nas.example.test" {
		t.Errorf("device = %v", device)
	}
	if got := row(3); got["kind"] != "exit" || got["command"] != "pb exit use nas" {
		t.Errorf("exit = %v", got)
	}
	for _, refusal = range []string{"machine_offline", "no_mac"} {
		if got := callCode(c, "service.wake", `{"serviceId":"svc_a"}`); got != refusal {
			t.Errorf("wake refused with %q, the app got %q", refusal, got)
		}
	}
}
