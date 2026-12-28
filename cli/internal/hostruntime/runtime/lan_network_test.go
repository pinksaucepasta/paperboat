//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

const otherRouter = "3c:5a:b4:00:00:f1"

// arrive puts the machine behind router with devices around it, as after waking up there.
func (x *watchTest) arrive(router string, devices map[string]string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.router, x.network = router, devices
	x.networks.at, x.networks.known = nil, nil // more than lanKnownEvery later
}

func (x *watchTest) count() (scans, sent, told int) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return len(x.scans), len(x.sent), len(x.told)
}

// A laptop that publishes its home network wakes in a café with the same addresses: no scan, no report, no look for a
// moved device, no port check and no connection, each with the reason, and all of it again at home.
func TestLANInACafeWithTheSameAddresses(t *testing.T) {
	x := newWatchTest(t)
	x.watch.Devices = append(x.watch.Devices, wire.WatchedDevice{ServiceID: "lab", IP: "10.0.0.20", MAC: watchedCamera})
	home := x.network
	x.pass(t, true)
	x.pass(t, true)
	var dialed []string
	d := lanTestDialer(&lanAuthorityAnswer{id: "lab", network: atHome, kind: "subnet", target: "10.0.0.0/24"}, nil, &dialed)
	d.follows, d.movedFrom, d.away = x.follows, x.movedFrom, x.away
	binding := lanDialBinding(nativeprivate.KindLANService, "10.0.0.20:22")
	if err := admitAndDial(d, binding); err != nil || len(dialed) != 1 {
		t.Fatalf("at home: %v, dialed %v", err, dialed)
	}
	ctx, cancel := context.WithCancel(t.Context())
	x.checking = &lanCheck{request: wire.ProbeRequest{ServiceID: "lab", Target: "10.0.0.20"}, cancel: cancel}
	scans, sent, _ := x.count()

	x.arrive(otherRouter, map[string]string{"10.0.0.5": "3c:5a:b4:00:00:c1", "10.0.0.20": "3c:5a:b4:00:00:c2", "10.0.0.21": "3c:5a:b4:00:00:c3"})
	if err := admitAndDial(d, binding); !errors.Is(err, server.ErrPrivateTargetElsewhere) || len(dialed) != 1 {
		t.Fatalf("in the café: %v, dialed %v", err, dialed)
	}
	x.pass(t, true)
	if x.movedFrom(t.Context(), netip.MustParseAddr("10.0.0.5")) || x.follows(netip.MustParseAddr("10.0.0.5")) {
		t.Fatal("a device of home was looked for in the café")
	}
	if s, r, _ := x.count(); s != scans || r != sent {
		t.Fatalf("%d scans and %d reports in the café", s-scans, r-sent)
	}
	if want := []wire.ServiceNetwork{{ServiceID: "lab"}, {ServiceID: "nas"}}; !slices.Equal(x.told, want) {
		t.Fatalf("told %+v, want %+v", x.told, want)
	}
	if ctx.Err() == nil {
		t.Fatal("the check of a device of home goes on in the café")
	}
	if err := x.runWake(t.Context(), wire.WakeRequest{ServiceID: "nas", MAC: watchedNAS, Target: "10.0.0.5"}); !errors.Is(err, server.ErrPrivateTargetElsewhere) {
		t.Fatalf("wake: %v", err)
	}

	x.checking = nil
	x.arrive(homeRouter, home)
	x.pass(t, false)
	if s, r, _ := x.count(); s != scans+1 || r != sent+1 || !x.scans[s-1] || x.sent[r-1].Complete {
		t.Fatalf("home again: %d scans, %d reports, the last %+v: it starts over", s-scans, r-sent, x.sent[r-1])
	}
	if last := x.told[len(x.told)-1]; !last.Here || last.Network != atHome {
		t.Fatalf("told %+v", last)
	}
	if err := admitAndDial(d, binding); err != nil || len(dialed) != 2 {
		t.Fatalf("home again: %v, dialed %v", err, dialed)
	}
}

// Two Networks with the same range on one laptop: only the one it is in is reached, scanned and reported.
func TestLANTwoNetworksWithTheSameRange(t *testing.T) {
	x := newWatchTest(t)
	const atWork = "lan:" + otherRouter
	x.watch = wire.LANWatch{Services: []wire.WatchedService{{ID: "home", Target: "10.0.0.0/24", Network: atHome}, {ID: "work", Target: "10.0.0.0/24", Here: true}},
		Devices: []wire.WatchedDevice{{ServiceID: "home", IP: "10.0.0.20", MAC: watchedCamera}}}
	x.arrive(otherRouter, map[string]string{"10.0.0.20": "3c:5a:b4:00:00:c2"})
	x.pass(t, true) // the new one learns where it is
	if want := []wire.ServiceNetwork{{ServiceID: "work", Network: atWork, Here: true}}; !slices.Equal(x.told, want) {
		t.Fatalf("told %+v, want %+v", x.told, want)
	}
	home, work := wire.WatchedService{ID: "home", Target: "10.0.0.0/24", Network: atHome}, wire.WatchedService{ID: "work", Target: "10.0.0.0/24", Network: atWork}
	if err := x.away(t.Context(), work); err != nil {
		t.Fatalf("the one it is in: %v", err)
	}
	if err := x.away(t.Context(), home); !errors.Is(err, server.ErrPrivateTargetElsewhere) {
		t.Fatalf("the other one: %v", err)
	}
	if x.follows(netip.MustParseAddr("10.0.0.20")) {
		t.Fatal("a device of the other network is followed")
	}
	x.arrive(homeRouter, map[string]string{"10.0.0.20": watchedCamera})
	if x.away(t.Context(), home) != nil || x.away(t.Context(), work) == nil {
		t.Fatal("at home it is the other way round")
	}
}

// Behind a new router it is the same network when enough known devices answer; one alone is not enough, unless no router
// tells networks apart.
func TestLANKnownDevicesTellTheNetwork(t *testing.T) {
	known := func(n int) (devices []wire.WatchedDevice, all map[string]string) {
		all = map[string]string{}
		for i := range n {
			ip, mac := netip.AddrFrom4([4]byte{10, 0, 0, byte(20 + i)}).String(), "3c:5a:b4:00:01:"+string("0123456789"[i/10])+string("0123456789"[i%10])
			devices, all[ip] = append(devices, wire.WatchedDevice{ServiceID: "lab", IP: ip, MAC: mac}), mac
		}
		return devices, all
	}
	for name, test := range map[string]struct {
		known, answer int
		network       string
		gateway       bool
		same          bool
	}{
		"a new router, most answer":       {6, 4, atHome, true, true},
		"a third is enough":               {9, 3, atHome, true, true},
		"fewer are not":                   {9, 2, atHome, true, false},
		"one known device is not":         {1, 1, atHome, true, false},
		"no router, the one known":        {1, 1, lanNetworkHere, false, true},
		"no router, the one known absent": {1, 0, lanNetworkHere, false, false},
		"no router, none known":           {0, 0, lanNetworkHere, false, true},
		"the router left, none known":     {0, 0, atHome, false, false},
		"behind a router before":          {6, 6, "via:" + homeRouter, true, false},
	} {
		x := newWatchTest(t)
		devices, network := known(test.known)
		x.watch = wire.LANWatch{Services: []wire.WatchedService{{ID: "lab", Target: "10.0.0.0/24", Network: test.network, Here: true}}, Devices: devices}
		for _, device := range devices[test.answer:] {
			delete(network, device.IP)
		}
		x.arrive(otherRouter, network)
		if !test.gateway {
			x.where = func(netip.Prefix) (lanscan.Where, error) { return lanscan.Where{OnLink: true, Links: 1}, nil }
		}
		if err := x.away(t.Context(), x.watch.Services[0]); (err == nil) != test.same {
			t.Errorf("%s: %v", name, err)
		}
		if test.same && test.gateway {
			if x.pass(t, false); len(x.told) != 1 || x.told[0].Network != "lan:"+otherRouter || !x.told[0].Here {
				t.Errorf("%s: told %+v", name, x.told)
			}
		}
	}
}

// Two interfaces in networks with the same addresses are refused with that reason; two in one network are not.
func TestLANTwoInterfacesWithTheSameAddresses(t *testing.T) {
	x := newWatchTest(t)
	cards := map[string]string{"10.0.0.1": homeRouter, "10.0.0.254": otherRouter}
	x.neighbor = func(_ context.Context, ip netip.Addr) (string, error) { return cards[ip.String()], nil }
	x.where = func(netip.Prefix) (lanscan.Where, error) {
		return lanscan.Where{OnLink: true, Links: 2, Gateways: []netip.Addr{netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("10.0.0.254")}}, nil
	}
	if err := x.away(t.Context(), x.watch.Services[0]); !errors.Is(err, server.ErrPrivateTargetTwoNetworks) {
		t.Fatal(err)
	}
	x.pass(t, true)
	if s, r, _ := x.count(); s+r != 0 {
		t.Fatal("scanned two networks as one")
	}
	cards["10.0.0.254"] = homeRouter // a cable and Wi-Fi to the same router
	if err := x.away(t.Context(), x.watch.Services[0]); err != nil {
		t.Fatal(err)
	}
}

// A router that does not answer yet says nothing: the server is not told that the machine left.
func TestLANUnknownNetworkIsNotReported(t *testing.T) {
	x := newWatchTest(t)
	x.arrive("", nil)
	x.pass(t, true)
	if s, r, told := x.count(); s+r+told != 0 {
		t.Fatalf("%d scans, %d reports, told %+v", s, r, x.told)
	}
	if err := x.away(t.Context(), x.watch.Services[0]); !errors.Is(err, server.ErrPrivateTargetElsewhere) || !errors.Is(err, errLANNetworkUnknown) {
		t.Fatal(err)
	}
}

// What a scan saw while the machine slept and woke in another network is thrown away.
func TestLANScanAcrossTwoNetworksIsNotReported(t *testing.T) {
	x := newWatchTest(t)
	scan := x.scan
	x.scan = func(ctx context.Context, warm bool) ([]wire.Neighbor, error) {
		found, err := scan(ctx, warm)
		x.networks.mu.Lock()
		x.arrive(otherRouter, nil)
		x.networks.mu.Unlock()
		return found, err
	}
	x.pass(t, true)
	if _, sent, _ := x.count(); sent != 0 {
		t.Fatalf("reported %+v", x.sent)
	}
}

// A device whose card or address changed at the server makes an unchanged network news, and so does an unfinished answer.
func TestLANDigestHoldsWhatIsWatched(t *testing.T) {
	x := newWatchTest(t)
	x.pass(t, true)
	x.pass(t, true)
	x.pass(t, true)
	if len(x.sent) != 2 {
		t.Fatalf("sent %d", len(x.sent))
	}
	x.watch.Devices = []wire.WatchedDevice{{ServiceID: "nas", IP: "10.0.0.5", MAC: watchedCamera}}
	x.again = true
	x.pass(t, true)
	x.again = false
	x.pass(t, true)
	x.pass(t, true)
	if len(x.sent) != 4 {
		t.Fatalf("sent %d, want one for the other card and one more because the server asked", len(x.sent))
	}
}

// The look for a moved device ends with the service, which waits for it, and old looks are forgotten.
func TestLANMoveLookupEndsWithTheService(t *testing.T) {
	x := newWatchTest(t)
	run, stop := context.WithCancel(t.Context())
	x.run = run
	x.lan.lookups = map[netip.Addr]*lanMoveLookup{netip.MustParseAddr("10.0.0.99"): {at: time.Now().Add(-time.Hour)}}
	started, ended := make(chan struct{}), make(chan struct{})
	x.scan = func(ctx context.Context, _ bool) ([]wire.Neighbor, error) {
		close(started)
		<-ctx.Done()
		close(ended)
		return nil, ctx.Err()
	}
	dial, gaveUp := context.WithCancel(t.Context())
	gaveUp()
	if x.movedFrom(dial, netip.MustParseAddr("10.0.0.5")) {
		t.Fatal("moved")
	}
	<-started
	stop()
	x.stopWatches()
	select {
	case <-ended:
	default:
		t.Fatal("stopped while the look goes on")
	}
	if len(x.lan.lookups) != 1 {
		t.Fatalf("%d looks remembered", len(x.lan.lookups))
	}
	if x.movedFrom(t.Context(), netip.MustParseAddr("10.0.0.6")) || len(x.lan.lookups) != 1 {
		t.Fatal("a look started after the service ended")
	}
}
