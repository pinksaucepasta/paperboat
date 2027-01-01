//go:build darwin || linux || windows

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	clientconfig "github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

const homeRouter, atHome = "3c:5a:b4:00:00:f0", "lan:3c:5a:b4:00:00:f0"

const watchedNAS, watchedCamera = "3c:5a:b4:00:00:01", "3c:5a:b4:00:00:02"

// watchTest is a machine that publishes a subnet and a device, with a network the test sets.
type watchTest struct {
	*lanRequestService
	mu      sync.Mutex
	network map[string]string // ip to mac
	answers map[string]bool   // addresses that answer a connection
	scans   []bool            // warm, per scan
	sent    []wire.Sighting
	told    []wire.ServiceNetwork
	router  string // its card, at 10.0.0.1
	again   bool
	moved   []wire.Moved
}

func newWatchTest(t *testing.T) *watchTest {
	x := &watchTest{router: homeRouter, network: map[string]string{"10.0.0.5": watchedNAS, "10.0.0.20": watchedCamera, "172.16.0.9": "3c:5a:b4:00:00:09"}, answers: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report wire.DiscoveryReport
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil || report.Seen == nil && report.Networks == nil {
			t.Error("neither a sighting nor networks", err)
			return
		}
		x.mu.Lock()
		defer x.mu.Unlock()
		if report.Networks != nil {
			x.told = append(x.told, report.Networks...)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		x.sent = append(x.sent, *report.Seen)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": wire.SightingAnswer{Moved: x.moved, Again: x.again}})
	}))
	t.Cleanup(srv.Close)
	client := api.New(srv.URL, clientconfig.Credential{}, srv.Client())
	client.SetMachineAuth(lanTestMachineAuth{})
	x.lanRequestService = &lanRequestService{client: client, operationID: func() (string, error) { return "operation", nil },
		scan: func(_ context.Context, warm bool) ([]wire.Neighbor, error) {
			x.mu.Lock()
			defer x.mu.Unlock()
			x.scans = append(x.scans, warm)
			var out []wire.Neighbor
			for ip, mac := range x.network {
				out = append(out, wire.Neighbor{IP: ip, MAC: mac, Names: []string{}, Sources: []string{"arp"}, LastSeen: time.Now()})
			}
			return out, nil
		},
		up: func(_ context.Context, host string, _ []int) (bool, error) {
			x.mu.Lock()
			defer x.mu.Unlock()
			return x.answers[host], nil
		},
		neighbor: func(_ context.Context, ip netip.Addr) (string, error) {
			x.mu.Lock()
			defer x.mu.Unlock()
			if ip.String() == "10.0.0.1" {
				return x.router, nil
			}
			return x.network[ip.String()], nil
		},
		where: func(netip.Prefix) (lanscan.Where, error) {
			return lanscan.Where{OnLink: true, Links: 1, Gateways: []netip.Addr{netip.MustParseAddr("10.0.0.1")}}, nil
		},
		run: t.Context(),
	}
	x.watch = wire.LANWatch{Services: []wire.WatchedService{{ID: "lab", Target: "10.0.0.0/24", Network: atHome, Here: true}, {ID: "nas", Target: "10.0.0.5", Network: atHome, Here: true}},
		Devices: []wire.WatchedDevice{{ServiceID: "nas", IP: "10.0.0.5", MAC: watchedNAS}}}
	return x
}

func (x *watchTest) pass(t *testing.T, sweep bool) {
	t.Helper()
	if _, err := x.watchPass(t.Context(), sweep); err != nil {
		t.Fatal(err)
	}
}

func (x *watchTest) last() (ips []string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, n := range x.sent[len(x.sent)-1].Items {
		ips = append(ips, n.IP)
	}
	return ips
}

func (x *watchTest) set(ip, mac string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if mac == "" {
		delete(x.network, ip)
	} else {
		x.network[ip] = mac
	}
}

func TestLANWatchReportsChangesOnly(t *testing.T) {
	x := newWatchTest(t)
	x.pass(t, false) // the first pass sweeps
	if !slices.Equal(x.scans, []bool{true}) || !slices.Equal(x.last(), []string{"10.0.0.20", "10.0.0.5"}) || x.sent[0].Complete || !x.sent[0].Follow {
		t.Fatalf("first: scans %v, sent %+v (what is not published stays at home)", x.scans, x.sent)
	}
	x.pass(t, false)
	x.pass(t, true) // the second sweep can say who is gone
	x.pass(t, false)
	x.pass(t, true)
	if len(x.sent) != 2 || !x.sent[1].Complete {
		t.Fatalf("an unchanged network was sent again: %+v", x.sent)
	}
	x.set("10.0.0.30", "3c:5a:b4:00:00:03")
	x.pass(t, false)
	if len(x.sent) != 3 || x.sent[2].Follow || x.sent[2].Complete {
		t.Fatalf("a new device: %+v", x.sent)
	}
	x.set("10.0.0.20", "")
	x.pass(t, false) // a quiet pass says nothing about who left
	x.pass(t, true)  // one lost answer is not a departure
	if len(x.sent) != 3 {
		t.Fatalf("gone too early: %+v", x.sent)
	}
	x.pass(t, true)
	if len(x.sent) != 4 || !x.sent[3].Complete || slices.Contains(x.last(), "10.0.0.20") {
		t.Fatalf("a device that left: %+v", x.sent)
	}
}

func TestLANWatchScansNothingUnlessSomethingIsPublished(t *testing.T) {
	x := newWatchTest(t)
	x.watch = wire.LANWatch{}
	x.pass(t, true)
	x.watch = wire.LANWatch{Services: []wire.WatchedService{{ID: "lab", Target: "10.0.0.0/24"}}}
	x.online = func() bool { return false }
	x.pass(t, true)
	if len(x.scans)+len(x.sent) != 0 {
		t.Fatalf("scanned %v, sent %v", x.scans, x.sent)
	}
}

// A followed device at a new address is confirmed by a sweep; the address it left, still in the neighbour table but no
// longer answering, is left out. While both answer, both are reported and the server moves nothing.
func TestLANWatchConfirmsAMove(t *testing.T) {
	x := newWatchTest(t)
	x.pass(t, false)
	x.lan.swept = time.Now().Add(-2 * time.Minute)
	x.set("10.0.0.31", watchedNAS)
	x.answers["10.0.0.31"] = true
	x.pass(t, false)
	if !slices.Equal(x.scans, []bool{true, false, true}) || !slices.Equal(x.last(), []string{"10.0.0.20", "10.0.0.31"}) || !x.sent[len(x.sent)-1].Follow {
		t.Fatalf("scans %v, sent %v", x.scans, x.last())
	}
	x.answers["10.0.0.5"] = true
	x.pass(t, true)
	if !slices.Equal(x.last(), []string{"10.0.0.20", "10.0.0.31", "10.0.0.5"}) {
		t.Fatalf("both answer: %v", x.last())
	}
}

// A full check reports every open port of a private device, keeps the first of too many, and gives up when the device
// stops answering. A name that leads to the internet is never swept.
func TestLANFullCheck(t *testing.T) {
	x := newWatchTest(t)
	x.interfaces = func() ([]netip.Prefix, error) { return []netip.Prefix{netip.MustParsePrefix("10.0.0.2/24")}, nil }
	x.neighbor = func(context.Context, netip.Addr) (string, error) { return "", nil }
	x.lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	open := 2
	x.sweep = func(_ context.Context, _ netip.Addr, ports []int, _ *lanscan.Tempo) (out []int, _ error) {
		return ports[:min(open, len(ports))], nil
	}
	x.answers["10.0.0.5"] = true
	request := wire.ProbeRequest{ServiceID: "svc", Target: "10.0.0.5", Full: true, Urgent: true}
	x.used = make(chan wire.UsedPort, lanUsedAtOnce)
	got, err := x.checkPorts(t.Context(), request)
	known, others := lanscan.PortOrder()
	if err != nil || len(got) != 2*(1+(len(others)+lanOpenedChunk-1)/lanOpenedChunk) || got[0] != known[0] || !slices.IsSorted(got[2:]) {
		t.Fatalf("%d open, %v", len(got), err)
	}
	if len(x.used) != 2 {
		t.Fatalf("%d ports listed before the check ended", len(x.used))
	}
	x.answers["10.0.0.5"] = false
	if _, err = x.checkPorts(t.Context(), request); err == nil {
		t.Fatal("a device that went away was checked to the end")
	}
	request.Target = "nas.example.test"
	if _, err = x.checkPorts(t.Context(), request); !errors.Is(err, lanscan.ErrRefusedTarget) {
		t.Fatalf("a public address: %v", err)
	}
}

// A dial that finds nothing looks for the device once and, when the server moved it, says so.
func TestLANDialLooksForAMovedDevice(t *testing.T) {
	x := newWatchTest(t)
	x.moved = []wire.Moved{{From: "10.0.0.5", To: "10.0.0.31"}}
	if !x.follows(netip.MustParseAddr("10.0.0.5")) || x.follows(netip.MustParseAddr("10.0.0.20")) {
		t.Fatal("only a followed device is looked for")
	}
	var dialed []string
	d := lanTestDialer(&lanAuthorityAnswer{kind: "host", target: "10.0.0.5"}, nil, &dialed)
	d.follows, d.movedFrom = x.follows, x.movedFrom
	failure := syscall.EHOSTUNREACH
	d.dial = func(context.Context, string, string) (net.Conn, error) { return nil, failure }
	for range 2 { // the second failure shares the look
		err := admitAndDial(d, lanDialBinding(nativeprivate.KindLANService, "10.0.0.5:22"))
		if !errors.Is(err, server.ErrPrivateTargetMoved) || !errors.Is(err, failure) {
			t.Fatal(err)
		}
	}
	if !slices.Equal(x.scans, []bool{true}) {
		t.Fatalf("scans %v", x.scans)
	}
}

// Another device at the address does not get the name of the one before.
func TestLANWatchKeepsANameWithItsDevice(t *testing.T) {
	w := &lanWatch{}
	w.merge([]wire.Neighbor{{IP: "10.0.0.5", MAC: watchedNAS, Names: []string{"nas"}}}, false)
	w.merge([]wire.Neighbor{{IP: "10.0.0.5", MAC: watchedNAS}}, false)
	if names := w.known["10.0.0.5"].Names; !slices.Equal(names, []string{"nas"}) {
		t.Fatalf("names %q", names)
	}
	if w.merge([]wire.Neighbor{{IP: "10.0.0.5", MAC: watchedCamera}}, false); len(w.known["10.0.0.5"].Names) != 0 {
		t.Fatal("the camera is called nas")
	}
}
