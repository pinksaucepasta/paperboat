//go:build darwin || linux || windows

package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// A machine that publishes a subnet or a device looks around by itself (LANRequests.Watch). Nothing published, nothing
// scanned; the control plane unreachable, nothing scanned; asleep, no timer runs.
const (
	// lanWatchEvery reads the neighbour table and asks mDNS: what the system already knows and one question.
	lanWatchEvery = time.Minute
	// lanSweepEvery greets every address nearby: at most 1024 one-byte datagrams over 2 s, about 3 a second on average.
	// A new device that says nothing is listed within this, and a silent move is followed.
	lanSweepEvery = 5 * time.Minute
	// lanMissedSweeps sweeps in a row without a device make it gone: one lost answer, or a phone napping, does not.
	lanMissedSweeps = 2
	// lanLookupEvery bounds the look-ups a failing dial to one address starts.
	lanLookupEvery = 30 * time.Second
)

type lanWatch struct {
	mu      sync.Mutex // one pass at a time
	known   map[string]*lanSighted
	sweeps  int
	swept   time.Time
	sent    string // what the last report that arrived held
	blocked bool   // the last scan failed, already logged

	// under lanRequestService.mu:
	lookups  map[netip.Addr]*lanMoveLookup
	networks string // the services in reach and their networks at the last look
	entered  int    // how often that changed

	since int // entered, when known was started
}

type lanSighted struct {
	wire.Neighbor
	missed int
}

type lanMoveLookup struct {
	at    time.Time
	done  chan struct{}
	moved bool // written before done is closed
}

func (s *lanRequestService) watchLoop(ctx context.Context) {
	ticker := time.NewTicker(lanWatchEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.watchTick(ctx, false)
		}
	}
}

func (s *lanRequestService) watchTick(ctx context.Context, sweep bool) []wire.Moved {
	ctx, cancel := context.WithTimeout(ctx, lanWatchEvery)
	defer cancel()
	moved, err := s.watchPass(ctx, sweep)
	s.lan.mu.Lock()
	defer s.lan.mu.Unlock()
	if err != nil && ctx.Err() == nil && !s.lan.blocked {
		diagnosticlog.TryWarn("this network could not be looked at for published devices; retrying", "error", err)
	}
	s.lan.blocked = err != nil
	return moved
}

// watchPass scans once and reports what it sees when that changed. It returns what the server moved.
func (s *lanRequestService) watchPass(ctx context.Context, sweep bool) ([]wire.Moved, error) {
	s.lan.mu.Lock()
	defer s.lan.mu.Unlock()
	if s.online != nil && !s.online() {
		return nil, nil
	}
	watch, err := s.here(ctx)
	if err != nil {
		return nil, err
	}
	if entered := s.entered(); entered != s.lan.since || len(watch.Services) == 0 {
		s.lan.known, s.lan.sweeps, s.lan.swept, s.lan.sent, s.lan.since = nil, 0, time.Time{}, "", entered
	}
	if len(watch.Services) == 0 {
		return nil, nil
	}
	sweep = sweep || time.Since(s.lan.swept) >= lanSweepEvery
	items, err := s.scanOnce(ctx, sweep)
	if err != nil {
		return nil, err
	}
	items = watchedNeighbors(items, watch)
	// A followed device showing up at a new address is confirmed by a sweep, at most one a minute: reported before
	// that, it would be listed as a second device.
	if !sweep && strayed(items, watch, s.lan.known) {
		if time.Since(s.lan.swept) < lanWatchEvery {
			return nil, nil
		}
		if items, err = s.scanOnce(ctx, true); err != nil {
			return nil, err
		}
		items, sweep = watchedNeighbors(items, watch), true
	}
	s.lan.merge(items, sweep)
	s.dropDead(ctx, watch)
	report, all := s.lan.report()
	digest := lanDigest(watch, report, s.lan.sweeps >= lanMissedSweeps)
	if digest == s.lan.sent {
		return nil, nil
	}
	// The machine may have slept through the scan and woken somewhere else.
	if _, err = s.here(ctx); err != nil || s.entered() != s.lan.since {
		return nil, err
	}
	operation, err := s.operationID()
	if err != nil {
		return nil, err
	}
	answer, err := s.client.ReportLANSighting(ctx, operation, wire.DiscoveryReport{Seen: &wire.Sighting{
		Items: report, Follow: sweep, Complete: sweep && all && s.lan.sweeps >= lanMissedSweeps}})
	if err != nil {
		return nil, fmt.Errorf("report what this network holds: %w", err)
	}
	if !answer.Again {
		s.lan.sent = digest
	}
	return answer.Moved, nil
}

// merge takes in one scan. Only a sweep drops: the table a quiet pass reads can hold addresses long dead, so it only
// adds and names.
func (w *lanWatch) merge(items []wire.Neighbor, sweep bool) {
	if w.known == nil {
		w.known = map[string]*lanSighted{}
	}
	listed, macs := map[string]bool{}, map[string]bool{}
	for _, n := range items {
		listed[n.IP], macs[n.MAC] = true, n.MAC != ""
		if old := w.known[n.IP]; old != nil && old.MAC == n.MAC && len(n.Names) == 0 {
			n.Names = old.Names // mDNS answers come and go
		}
		w.known[n.IP] = &lanSighted{Neighbor: n}
	}
	if !sweep {
		return
	}
	w.sweeps, w.swept = w.sweeps+1, time.Now()
	for ip, known := range w.known {
		if listed[ip] {
			continue
		}
		// One whose card answers at another address has moved, not left.
		if known.missed++; known.missed >= lanMissedSweeps || macs[known.MAC] {
			delete(w.known, ip)
		}
	}
}

// dropDead leaves out an address a followed device no longer answers at: a neighbour table keeps one for a while
// after the device moved. Both must be asked; a device that answers on neither stays as it is.
func (s *lanRequestService) dropDead(ctx context.Context, watch wire.LANWatch) {
	at := map[string][]string{}
	for ip, known := range s.lan.known {
		at[known.MAC] = append(at[known.MAC], ip)
	}
	for _, device := range watch.Devices {
		ips := at[device.MAC]
		if device.MAC == "" || len(ips) != 2 { // more is a router or proxy ARP: the server never follows those
			continue
		}
		delete(at, device.MAC) // once
		first, errFirst := s.up(ctx, ips[0], nil)
		second, errSecond := s.up(ctx, ips[1], nil)
		if errFirst == nil && errSecond == nil && first != second {
			if first {
				delete(s.lan.known, ips[1])
			} else {
				delete(s.lan.known, ips[0])
			}
		}
	}
}

// report is what is known, in address order, within the report's bounds; all is false when some had to be left out.
func (w *lanWatch) report() (items []wire.Neighbor, all bool) {
	items = make([]wire.Neighbor, 0, len(w.known))
	for _, known := range w.known {
		items = append(items, known.Neighbor)
	}
	slices.SortFunc(items, func(a, b wire.Neighbor) int { return strings.Compare(a.IP, b.IP) })
	size := 0
	for index, n := range items {
		encoded, _ := json.Marshal(n)
		if size += len(encoded) + 1; index >= wire.MaxNeighbors || size > lanscan.MaxReport {
			return items[:index], false
		}
	}
	return items, true
}

// lanDigest is what makes a report news: the devices with their addresses, cards and names, what is watched and where, and
// whether enough sweeps ran to say who is gone.
func lanDigest(watch wire.LANWatch, items []wire.Neighbor, complete bool) string {
	var b strings.Builder
	b.WriteString(strconv.FormatBool(complete))
	for _, service := range watch.Services {
		b.WriteString("\n" + service.ID + " " + service.Target)
	}
	for _, device := range watch.Devices {
		b.WriteString("\n" + device.ServiceID + " " + device.IP + " " + device.MAC)
	}
	for _, n := range items {
		names := slices.Clone(n.Names)
		slices.Sort(names)
		b.WriteString("\n" + n.IP + " " + n.MAC + " " + strings.Join(names, ",") + " " + wire.ShownName(n))
	}
	return b.String()
}

// watchedNeighbors keeps what concerns something published: a device in a published subnet, at a published address or
// with a followed card. The rest of the network is nobody's business.
func watchedNeighbors(items []wire.Neighbor, watch wire.LANWatch) []wire.Neighbor {
	var subnets []netip.Prefix
	for _, service := range watch.Services {
		if prefix, err := netip.ParsePrefix(service.Target); err == nil {
			subnets = append(subnets, prefix)
		}
	}
	return slices.DeleteFunc(slices.Clone(items), func(n wire.Neighbor) bool {
		ip, err := netip.ParseAddr(n.IP)
		return err != nil || !slices.ContainsFunc(subnets, func(p netip.Prefix) bool { return p.Contains(ip) }) &&
			!slices.ContainsFunc(watch.Devices, func(d wire.WatchedDevice) bool { return d.IP == n.IP || d.MAC != "" && d.MAC == n.MAC })
	})
}

// strayed reports a followed card at an address it was neither published nor seen at.
func strayed(items []wire.Neighbor, watch wire.LANWatch, known map[string]*lanSighted) bool {
	return slices.ContainsFunc(items, func(n wire.Neighbor) bool {
		if old := known[n.IP]; n.MAC == "" || old != nil && old.MAC == n.MAC {
			return false
		}
		followed := false
		for _, d := range watch.Devices {
			if d.MAC == n.MAC && d.IP == n.IP {
				return false
			}
			followed = followed || d.MAC == n.MAC
		}
		return followed
	})
}

func (s *lanRequestService) entered() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lan.entered
}

func (s *lanRequestService) watched() wire.LANWatch {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.watch
}

// scanOnce runs one scan at a time: a Mac's paperboatd refuses a second.
func (s *lanRequestService) scanOnce(ctx context.Context, warm bool) ([]wire.Neighbor, error) {
	s.scanning.Lock()
	defer s.scanning.Unlock()
	return s.scan(ctx, warm)
}

// follows reports whether ip is a published or found device of a network this machine is in, whose card is known, so a
// failed dial may look for it.
func (s *lanRequestService) follows(ip netip.Addr) bool {
	watch := s.watched()
	return slices.ContainsFunc(watch.Devices, func(d wire.WatchedDevice) bool {
		return d.MAC != "" && d.IP == ip.String() && slices.ContainsFunc(watch.Services, func(service wire.WatchedService) bool {
			return service.ID == d.ServiceID && service.Here
		})
	})
}

// movedFrom looks once for the followed device that did not answer at ip and reports whether it was moved elsewhere.
// Dials that fail together share one look, which goes on when the dial gives up and ends with the service.
func (s *lanRequestService) movedFrom(ctx context.Context, ip netip.Addr) bool {
	s.mu.Lock()
	look := s.lan.lookups[ip]
	if look == nil || time.Since(look.at) >= lanLookupEvery {
		if s.run == nil || s.run.Err() != nil {
			s.mu.Unlock()
			return false // not started, or stopping: stopWatches waits for what runs
		}
		maps.DeleteFunc(s.lan.lookups, func(_ netip.Addr, old *lanMoveLookup) bool { return time.Since(old.at) >= lanLookupEvery })
		look = &lanMoveLookup{at: time.Now(), done: make(chan struct{})}
		if s.lan.lookups == nil {
			s.lan.lookups = map[netip.Addr]*lanMoveLookup{}
		}
		s.lan.lookups[ip] = look
		run := s.run
		s.watching.Go(func() {
			defer safego.Report()
			defer close(look.done)
			moved := s.watchTick(run, true)
			look.moved = slices.ContainsFunc(moved, func(m wire.Moved) bool { return m.From == ip.String() })
		})
	}
	s.mu.Unlock()
	select {
	case <-look.done:
		return look.moved
	case <-ctx.Done():
		return false
	}
}
