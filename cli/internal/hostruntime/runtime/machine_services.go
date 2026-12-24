package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineservices"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

func (s *runtimeObservationSender) machineServicesObservation(ctx context.Context) *api.MachineServicesSnapshot {
	return s.machineServicesObservationWithin(ctx, 0)
}

// machineServicesObservationWithin reuses the listener scan of the last maxAge instead of scanning again: the
// periodic observation follows the port watch by seconds, and on macOS every scan is two lsof spawns (PR-03).
func (s *runtimeObservationSender) machineServicesObservationWithin(ctx context.Context, maxAge time.Duration) *api.MachineServicesSnapshot {
	if s.installationGeneration == 0 || s.lazyBootID == "" || s.lazyStartedAt.IsZero() {
		return nil
	}
	var discoveryErr, probeErr error
	probeAttempted := false
	s.machineServicesMu.Lock()
	defer func() {
		s.machineServicesMu.Unlock()
		s.observeMachineServiceFailure(ctx, 0, discoveryErr)
		if probeAttempted || ctx.Err() == nil {
			s.observeMachineServiceFailure(ctx, 1, probeErr)
		}
	}()
	policy := s.machineServicesPolicy
	ports := make([]api.MachineServicePort, 0)
	spare := map[int]bool{} // other users' ports, dropped first when the announcement is full
	discover := s.machineServicesDiscover
	if discover == nil {
		discover = machineservices.Snapshot
	}
	var observed []machineservices.Service
	if maxAge > 0 && !s.machineServicesScanAt.IsZero() && time.Since(s.machineServicesScanAt) < maxAge {
		observed, discoveryErr = s.machineServicesScan, s.machineServicesScanErr
	} else {
		observed, discoveryErr = discover(ctx)
		if ctx.Err() == nil {
			if discoveryErr == nil {
				observed = s.machineServicesAbsent.steady(s.machineServicesScan, observed, time.Now())
			}
			s.machineServicesScan, s.machineServicesScanErr, s.machineServicesScanAt = observed, discoveryErr, time.Now()
		}
	}
	// Discovery failure withdraws automatic availability rather than retaining stale ports.
	if discoveryErr == nil {
		seen := map[int]bool{}
		// The daemon user's own listeners come first, so they win a port another user also listens on.
		ordered := append([]machineservices.Service(nil), observed...)
		sort.SliceStable(ordered, func(i, j int) bool { return !ordered[i].OtherUser && ordered[j].OtherUser })
		for _, service := range ordered {
			if service.UDP {
				continue
			}
			family := "ipv4"
			if service.Loopback == "::1" {
				family = "ipv6"
			}
			port := api.MachineServicePort{Port: int(service.Port), AddressFamily: family}
			allowed := policy.AutomaticDiscoveryEnabled && wire.AutomaticPort(port.Port)
			explicitly := false
			for _, explicit := range policy.ExplicitPorts {
				if explicit.Port == port.Port && explicit.AddressFamily == family {
					allowed, explicitly = true, true
				}
			}
			if !allowed || seen[port.Port] {
				continue
			}
			seen[port.Port] = true
			ports = append(ports, port)
			if service.OtherUser && !explicitly && port.Port != 80 && port.Port != 443 {
				spare[port.Port] = true
			}
		}
	}

	// Explicit publications authorize their exact loopback target independently of
	// process UID. Probe only missing declared services, never arbitrary ports.
	observedSet := make(map[machineservices.Service]bool, len(observed))
	if discoveryErr == nil {
		for _, service := range observed {
			service.OtherUser = false
			observedSet[service] = true
		}
	}
	missing := make([]machineservices.Service, 0, len(policy.ExplicitPorts))
	for _, port := range policy.ExplicitPorts {
		loopback := "127.0.0.1"
		if port.AddressFamily == "ipv6" {
			loopback = "::1"
		}
		service := machineservices.Service{Port: uint16(port.Port), Loopback: loopback}
		if !observedSet[service] {
			missing = append(missing, service)
		}
	}
	var explicit []machineservices.Service
	if len(missing) > 0 {
		probeAttempted = true
		explicit, probeErr = machineservices.ProbeExplicit(ctx, missing)
	}
	if probeErr == nil {
		seen := make(map[int]bool, len(ports))
		for _, port := range ports {
			seen[port.Port] = true
		}
		for _, service := range explicit {
			if seen[int(service.Port)] {
				continue
			}
			family := "ipv4"
			if service.Loopback == "::1" {
				family = "ipv6"
			}
			ports = append(ports, api.MachineServicePort{Port: int(service.Port), AddressFamily: family})
			seen[int(service.Port)] = true
		}
	}
	if ctx.Err() != nil {
		ports = ports[:0]
	}
	// The authoritative protocol bounds a snapshot to 64 ports. Deterministic
	// truncation keeps the daemon user's own ports, 80, 443 and explicit ones before
	// other users' ports; explicit probes have their own bound.
	sort.Slice(ports, func(i, j int) bool {
		if spare[ports[i].Port] != spare[ports[j].Port] {
			return spare[ports[j].Port]
		}
		return ports[i].Port < ports[j].Port
	})
	if len(ports) > wire.MaxServices {
		ports = ports[:wire.MaxServices]
	}
	sort.Slice(ports, func(i, j int) bool { return ports[i].Port < ports[j].Port })
	udp := announcedUDP(observed, policy, discoveryErr != nil || ctx.Err() != nil)
	if s.machineServicesGeneration == 0 || !reflect.DeepEqual(ports, s.machineServicesPorts) || !reflect.DeepEqual(udp, s.machineServicesUDPPorts) {
		s.machineServicesGeneration++
		s.machineServicesPorts, s.machineServicesUDPPorts = ports, udp
	}
	return &api.MachineServicesSnapshot{Schema: "paperboat.machine-services/v1", InstallationGeneration: s.installationGeneration, BootID: s.machineServicesBootID(), StartedAt: s.machineServicesStartedAt(), Generation: s.machineServicesGeneration, Services: append([]api.MachineServicePort{}, ports...), UDPServices: append([]api.MachineServicePort{}, udp...)}
}

// announcedUDP picks the UDP ports to announce by the TCP ports' rule. An explicit allow names a port, so it covers its
// UDP service; nothing is probed, as a made-up packet could upset one. Truncation drops other users' ports first.
func announcedUDP(observed []machineservices.Service, policy api.MachineServicesPolicy, none bool) []api.MachineServicePort {
	ports := []api.MachineServicePort{}
	if none {
		return ports
	}
	seen := map[int]bool{}
	for _, others := range []bool{false, true} {
		for _, service := range observed {
			port := api.MachineServicePort{Port: int(service.Port), AddressFamily: "ipv4"}
			if service.Loopback == "::1" {
				port.AddressFamily = "ipv6"
			}
			explicit := slices.ContainsFunc(policy.ExplicitPorts, func(p api.MachineServicePort) bool { return p.Port == port.Port })
			allowed := explicit || policy.AutomaticDiscoveryEnabled && wire.AutomaticPort(port.Port)
			if service.UDP && service.OtherUser == others && allowed && !seen[port.Port] && len(ports) < wire.MaxServices {
				seen[port.Port] = true
				ports = append(ports, port)
			}
		}
	}
	sort.Slice(ports, func(i, j int) bool { return ports[i].Port < ports[j].Port })
	return ports
}

// machineServicesChanged re-reads the local listening ports and reports whether the announced set
// differs from the one last sent, so the loop can announce it without waiting for the next periodic
// observation.
func (s *runtimeObservationSender) machineServicesChanged(ctx context.Context) bool {
	s.machineServicesMu.Lock()
	before := s.machineServicesGeneration
	s.machineServicesMu.Unlock()
	if s.machineServicesObservation(ctx) == nil {
		return false
	}
	s.machineServicesMu.Lock()
	defer s.machineServicesMu.Unlock()
	return s.machineServicesGeneration != before
}

func (s *runtimeObservationSender) applyMachineServicesPolicy(body []byte) {
	var response struct {
		Data struct {
			Policy     api.MachineServicesPolicy `json:"machine_services_policy"`
			Rejections []struct {
				Observation string `json:"observation"`
				Code        string `json:"code"`
				Message     string `json:"message"`
			} `json:"auxiliary_rejections"`
		} `json:"data"`
	}
	decodeErr := json.Unmarshal(body, &response)
	limitMessage := ""
	for _, rejection := range response.Data.Rejections {
		if rejection.Observation == "machine_services" && rejection.Code == "machine_service_limit_reached" {
			limitMessage = "Services from this machine aren't shared: the workspace reached its machine service limit (machine_service_limit_reached)."
			if m := strings.TrimSpace(rejection.Message); m != "" && len(m) <= 200 && utf8.ValidString(m) && !strings.ContainsAny(m, "\r\n") {
				limitMessage = "Services from this machine aren't shared: " + strings.ToLower(m[:1]) + m[1:]
			}
		}
	}
	if body != nil { // a failed exchange (nil body) neither starts nor ends an episode
		s.noteMachineServicesLimit(limitMessage)
	}
	policy := response.Data.Policy
	if decodeErr != nil || !validMachineServicesPolicy(policy) {
		policy = api.MachineServicesPolicy{}
	}
	s.machineServicesMu.Lock()
	s.machineServicesPolicy = policy
	s.machineServicesMu.Unlock()
}

func validMachineServicesPolicy(policy api.MachineServicesPolicy) bool {
	return policy.Generation >= 1 && len(policy.ExplicitPorts) <= machineservices.MaximumExplicitServices && !slices.ContainsFunc(policy.ExplicitPorts, func(port api.MachineServicePort) bool {
		return port.Port < 1 || port.Port > 65535 || (port.AddressFamily != "ipv4" && port.AddressFamily != "ipv6")
	})
}

// MachineServicesNoticeFile (under the runtime state root) holds the server's last service-limit refusal
// as one line for pb status and pb doctor; it is removed once a response comes back without it.
const MachineServicesNoticeFile = "machine-services-notice.txt"

// machineServicesRefused reports whether the server's last answer refused this machine's ports at the sharing limit.
func (s *runtimeObservationSender) machineServicesRefused() bool {
	s.machineServicesMu.Lock()
	defer s.machineServicesMu.Unlock()
	return s.machineServicesLimitShown
}

// noteMachineServicesLimit prints the server's service-limit refusal once per episode (not on every
// observation retry) and keeps the notice file in step; an empty message ends the episode.
func (s *runtimeObservationSender) noteMachineServicesLimit(message string) {
	s.machineServicesMu.Lock()
	shown, synced := s.machineServicesLimitShown, s.machineServicesNoticeSynced
	s.machineServicesLimitShown, s.machineServicesNoticeSynced = message != "", true
	s.machineServicesMu.Unlock()
	if !synced || shown != (message != "") {
		s.writeMachineServicesNotice(message)
	}
	if message == "" || shown {
		return
	}
	out := s.machineServicesLimitOut
	if out == nil {
		out = os.Stderr
	}
	fmt.Fprintln(out, message)
}

func (s *runtimeObservationSender) writeMachineServicesNotice(message string) {
	if s.machineServicesNoticePath == "" {
		return
	}
	if message == "" {
		_ = os.Remove(s.machineServicesNoticePath)
		return
	}
	_ = os.MkdirAll(filepath.Dir(s.machineServicesNoticePath), 0o755)
	tmp := s.machineServicesNoticePath + ".tmp"
	if os.WriteFile(tmp, []byte(message+"\n"), 0o644) == nil {
		// Not atomicfile.Write: on Windows its protected ACL admits only the writer (LocalSystem), SYSTEM and
		// Administrators, and pb status reads this note as the signed-in user.
		//paperboat:allow-source-policy atomic-replacement owner=machine-services reason=best-effort-note-keeps-inherited-read-access
		_ = os.Rename(tmp, s.machineServicesNoticePath)
	}
}

// Discovery and explicit probing have independent bounded failure episodes.
// Withdrawal remains fail-closed; a persistent failure is reported once until
// its classification changes or actual successful recovery occurs.
func (s *runtimeObservationSender) observeMachineServiceFailure(ctx context.Context, phase int, err error) {
	stage := "reconciliation"
	if phase == 1 {
		stage = "target_connect"
	}
	if ctx != nil && context.Cause(ctx) == context.Canceled {
		return // a plain cancel is the daemon stopping: whatever discovery returned then says nothing about the machine
	}
	if ctx != nil && ctx.Err() != nil {
		// The operation and cancellation can race. Keep both the native failure
		// and a custom context cause for the final diagnostic owner.
		if err == nil {
			err = ctx.Err()
		}
		err = errors.Join(err, ctx.Err(), context.Cause(ctx))
	}
	fault := errorreport.ProjectFault(ctx, "paperboat-daemon", "runtime_observation", stage, "service_failed", err)
	if fault.Outcome == "canceled" {
		return
	}
	s.machineServicesFaultMu.Lock()
	previous := s.machineServicesFaults[phase]
	s.machineServicesFaults[phase] = fault
	s.machineServicesFaultMu.Unlock()
	if err == nil {
		if previous.Code != "" {
			errorreport.Current().Lifecycle(ctx, "service", "runtime_observation", "recovered", "success")
		}
		return
	}
	if previous.Code == fault.Code && previous.Cause == fault.Cause && previous.ErrorType == fault.ErrorType && previous.Errno == fault.Errno && previous.HTTPStatus == fault.HTTPStatus {
		return
	}
	errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", "runtime_observation", stage, "service_failed", err)
}

// flappingPortHold is how long a port that keeps going away and coming back stays announced while it is away.
const flappingPortHold = time.Minute

type portAbsence struct {
	at   time.Time // when the port went away or, with back set, came back
	back bool
	held bool // it came back before, so this time it stays announced
}

type portAbsences map[machineservices.Service]portAbsence

// steady is the listening ports to announce: observed, and a port of the last list (previous) that is away now but had
// gone and come back within flappingPortHold. A program restarting in a loop flipped one port every few seconds, and each
// flip was a report to the server and woke every machine of the account (2026-12-22: 1,700 wakes an hour per machine). A
// port that goes away once is withdrawn at once.
func (absent *portAbsences) steady(previous, observed []machineservices.Service, now time.Time) []machineservices.Service {
	if *absent == nil {
		*absent = portAbsences{}
	}
	listening := make(map[machineservices.Service]bool, len(observed))
	for _, service := range observed {
		listening[service] = true
	}
	for _, service := range previous {
		if last, known := (*absent)[service]; !listening[service] && (!known || last.back) {
			(*absent)[service] = portAbsence{at: now, held: known}
		}
	}
	announced := observed
	for service, last := range *absent {
		switch {
		case listening[service] && !last.back:
			(*absent)[service] = portAbsence{at: now, back: true}
		case now.Sub(last.at) >= flappingPortHold:
			delete(*absent, service)
		case last.held && !listening[service]:
			announced = append(announced[:len(announced):len(announced)], service)
		}
	}
	return announced
}
