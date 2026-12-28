//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// A laptop that publishes 192.168.1.0/24 at home finds the same addresses in a café, on other devices. So each service
// has the network it was published from: how its range is reached (lanNetworkHere: this machine is in it, lanNetworkVia: a
// way leads there) and the card of the router. Away from it nothing is scanned, reported, followed or dialed for the
// service. Behind another router it is still the same network while enough of the devices known there answer.
const (
	lanNetworkHere, lanNetworkVia = "lan:", "via:"
	// lanNetworkFresh is how long one look at the router counts, by the wall clock: a machine may sleep in between.
	lanNetworkFresh = 5 * time.Second
	// lanKnownEvery bounds how often the known devices of a network are asked, lanKnownAsked how many.
	lanKnownEvery = 5 * time.Minute
	lanKnownAsked = 32
	lanKnownWait  = 3 * time.Second
)

// errLANNetworkUnknown is a network that cannot be told now: no way there, or a router whose card is not known yet.
var errLANNetworkUnknown = errors.New("this network cannot be told apart now")

type lanNetworks struct {
	mu    sync.Mutex
	at    map[netip.Prefix]lanNetworkRead
	known map[string]lanKnownRead // by a service's network and the one this machine is in
}

type lanNetworkRead struct {
	network string
	at      time.Time
}

type lanKnownRead struct {
	same bool
	at   time.Time
}

// networkAt names the network target is in as seen from here, "" for an address on the internet.
func (s *lanRequestService) networkAt(ctx context.Context, target netip.Prefix) (string, error) {
	s.networks.mu.Lock()
	defer s.networks.mu.Unlock()
	if read, ok := s.networks.at[target]; ok && fresh(read.at, lanNetworkFresh) {
		return read.network, nil
	}
	where, err := s.where(target)
	if err != nil {
		return "", fmt.Errorf("%w: %w", errLANNetworkUnknown, err)
	}
	if !where.OnLink && !target.Addr().IsPrivate() {
		return "", nil
	}
	var routers []string
	for _, gateway := range where.Gateways {
		mac, err := s.neighbor(ctx, gateway)
		if err != nil {
			return "", fmt.Errorf("%w: %w", errLANNetworkUnknown, err)
		}
		if mac != "" {
			routers = append(routers, strings.ToLower(mac))
		}
	}
	slices.Sort(routers)
	routers = slices.Compact(routers)
	switch {
	case len(where.Gateways) > 0 && len(routers) == 0:
		return "", fmt.Errorf("%w: the router does not answer", errLANNetworkUnknown)
	case where.Links > 1 && len(routers) > 1:
		return "", server.ErrPrivateTargetTwoNetworks
	}
	network := lanNetworkVia
	if where.OnLink {
		network = lanNetworkHere
	}
	network += strings.Join(routers, ",")
	if s.networks.at == nil || len(s.networks.at) >= wire.MaxSubnetHosts {
		s.networks.at = map[netip.Prefix]lanNetworkRead{}
	}
	s.networks.at[target] = lanNetworkRead{network, wallNow()}
	return network, nil
}

// wallNow has no monotonic part, which stands still while a machine sleeps.
func wallNow() time.Time { return time.Now().Round(0) }

func fresh(at time.Time, within time.Duration) bool {
	age := wallNow().Sub(at)
	return age >= 0 && age < within
}

// networkOf is the network of a service as this machine sees it now, or why the machine is not in the one it has.
func (s *lanRequestService) networkOf(ctx context.Context, service wire.WatchedService) (string, error) {
	target, err := netip.ParsePrefix(service.Target)
	if err != nil {
		addr, err := s.targetAddr(ctx, service.Target)
		if err != nil {
			return "", fmt.Errorf("%w: %w", errLANNetworkUnknown, err)
		}
		target = netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen())
	}
	now, err := s.networkAt(ctx, target)
	switch {
	case err != nil:
		return "", err
	case service.Network == "", now == service.Network && now != lanNetworkHere:
		return now, nil
	case !strings.HasPrefix(now, lanNetworkHere) || !strings.HasPrefix(service.Network, lanNetworkHere) || !s.recognised(ctx, service.Network, now):
		return "", server.ErrPrivateTargetElsewhere
	}
	return now, nil
}

// away is why nothing of the service can be reached from here now, nil in its network.
func (s *lanRequestService) away(ctx context.Context, service wire.WatchedService) error {
	_, err := s.networkOf(ctx, service)
	if err != nil && !errors.Is(err, server.ErrPrivateTargetElsewhere) {
		err = fmt.Errorf("%w: %w", server.ErrPrivateTargetElsewhere, err)
	}
	return err
}

// awayFrom is away for a service of the last fetch.
func (s *lanRequestService) awayFrom(ctx context.Context, id string) error {
	for _, service := range s.watched().Services {
		if service.ID == id {
			return s.away(ctx, service)
		}
	}
	return nil
}

// recognised asks devices known in network, each at its own address, whether they are here too: a third of them, and at
// least two. Where no router tells networks apart, one is enough when only one is known.
func (s *lanRequestService) recognised(ctx context.Context, network, now string) bool {
	s.networks.mu.Lock()
	defer s.networks.mu.Unlock()
	key := network + " " + now
	if read, ok := s.networks.known[key]; ok && fresh(read.at, lanKnownEvery) {
		return read.same
	}
	watch := s.watched()
	cards := map[string]netip.Addr{}
	for _, device := range watch.Devices {
		ip, err := netip.ParseAddr(device.IP)
		if err == nil && device.MAC != "" && len(cards) < lanKnownAsked && slices.ContainsFunc(watch.Services, func(service wire.WatchedService) bool {
			return service.ID == device.ServiceID && service.Network == network
		}) {
			cards[strings.ToLower(device.MAC)] = ip
		}
	}
	ctx, cancel := context.WithTimeout(ctx, lanKnownWait)
	defer cancel()
	answers := make(chan bool, len(cards))
	for mac, ip := range cards {
		go func() {
			defer safego.Report()
			answered := false
			defer func() { answers <- answered }()
			found, err := s.neighbor(ctx, ip)
			answered = err == nil && strings.EqualFold(found, mac)
		}()
	}
	here := 0
	for range cards {
		if <-answers {
			here++
		}
	}
	need := max(2, (len(cards)+2)/3)
	if now == lanNetworkHere {
		need = min(need, len(cards)) // none known: two networks without a router look the same
		if network != now {
			need = max(need, 1)
		}
	}
	same := here >= need
	if s.networks.known == nil || len(s.networks.known) >= wire.MaxSubnetHosts {
		s.networks.known = map[string]lanKnownRead{}
	}
	s.networks.known[key] = lanKnownRead{same, wallNow()}
	return same
}

// here is the part of the watch in the networks this machine is in now. It tells the server where that changed, and starts
// over (what is known, the sweeps, a running check) when the machine is in others than at the last look.
func (s *lanRequestService) here(ctx context.Context) (wire.LANWatch, error) {
	watch := s.watched()
	var out wire.LANWatch
	var news []wire.ServiceNetwork
	var networks strings.Builder
	in := map[string]bool{}
	for _, service := range watch.Services {
		now, err := s.networkOf(ctx, service)
		if in[service.ID] = err == nil; err == nil {
			out.Services = append(out.Services, service)
			networks.WriteString(service.ID + " " + now + "\n")
		} else if !errors.Is(err, server.ErrPrivateTargetElsewhere) {
			continue // the server is told once it is known
		}
		if in[service.ID] != service.Here || in[service.ID] && now != service.Network {
			news = append(news, wire.ServiceNetwork{ServiceID: service.ID, Network: now, Here: in[service.ID]})
		}
	}
	for _, device := range watch.Devices {
		if in[device.ServiceID] {
			out.Devices = append(out.Devices, device)
		}
	}
	s.enter(networks.String(), in)
	for part := range slices.Chunk(news, wire.MaxNeighbors) {
		if err := s.report(ctx, func(operation string) error {
			return s.client.ReportLANDiscovery(ctx, operation, wire.DiscoveryReport{Networks: part})
		}); err != nil {
			return wire.LANWatch{}, err
		}
	}
	s.keep(news)
	return out, nil
}

// enter starts over when the services in reach, or their networks, are others than before.
func (s *lanRequestService) enter(networks string, in map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if networks == s.lan.networks {
		return
	}
	s.lan.networks = networks
	s.lan.entered++
	if s.checking != nil && !in[s.checking.request.ServiceID] {
		s.checking.cancel()
	}
}

// keep takes what the server was told into the last fetch.
func (s *lanRequestService) keep(news []wire.ServiceNetwork) {
	if len(news) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	services := slices.Clone(s.watch.Services)
	for _, told := range news {
		for i := range services {
			if services[i].ID == told.ServiceID {
				if services[i].Here = told.Here; told.Here {
					services[i].Network = told.Network
				}
			}
		}
	}
	s.watch.Services = services
}

// sweepHere is lanscan's port check of one part, given up when the machine left the device's network.
func (s *lanRequestService) sweepHere(ctx context.Context, addr netip.Addr, ports []int, tempo *lanscan.Tempo) ([]int, error) {
	s.mu.Lock()
	check := s.checking
	s.mu.Unlock()
	if check != nil {
		if err := s.awayFrom(ctx, check.request.ServiceID); err != nil {
			check.cancel() // unreported: it is asked for again back there
			return nil, err
		}
	}
	return sweepLAN(ctx, addr, ports, tempo)
}
