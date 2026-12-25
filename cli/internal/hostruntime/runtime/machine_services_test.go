//go:build darwin || linux || windows

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/shared/admission"
	"syscall"
)

func TestMachineServiceAnnouncementPolicyAndWithdrawal(t *testing.T) {
	var faults []errorreport.Fault
	restoreFaults := errorreport.InstallFaultObserver(func(_ context.Context, fault errorreport.Fault) {
		faults = append(faults, fault)
	})
	defer restoreFaults()

	fail := false
	s := &runtimeObservationSender{installationGeneration: 7, lazyBootID: "boot_a", lazyStartedAt: time.Now(), machineServicesDiscover: func(context.Context) ([]machineservices.Service, error) {
		if fail {
			return nil, errors.New("socket table unavailable")
		}
		out := []machineservices.Service{{Port: 22, Loopback: "127.0.0.1"}, {Port: 80, Loopback: "127.0.0.1"}, {Port: 443, Loopback: "127.0.0.1"}}
		for p := 1100; p >= 1024; p-- {
			out = append(out, machineservices.Service{Port: uint16(p), Loopback: "127.0.0.1"})
		}
		return out, nil
	}}
	first := s.machineServicesObservation(context.Background())
	if first.Generation != 1 || len(first.Services) != 0 {
		t.Fatalf("unconfigured discovery exposed ports: %+v", first)
	}
	s.applyMachineServicesPolicy([]byte(`{"data":{"machine_services_policy":{"generation":1,"automatic_discovery_enabled":true}}}`))
	active := s.machineServicesObservation(context.Background())
	if active.Generation != 2 || len(active.Services) != 64 || active.Services[0].Port != 80 || active.Services[1].Port != 443 || active.Services[2].Port != 1024 || active.Services[63].Port != 1085 {
		t.Fatalf("wrong bounded snapshot: %+v", active)
	}
	active.Services[0].Port = 9
	if got := s.machineServicesObservation(context.Background()); got.Generation != 2 || got.Services[0].Port != 80 {
		t.Fatal("snapshot alias or unstable generation", got)
	}
	fail = true
	withdrawn := s.machineServicesObservation(context.Background())
	if withdrawn.Generation != 3 || len(withdrawn.Services) != 0 {
		t.Fatal("failed discovery retained ports", withdrawn)
	}
	_ = s.machineServicesObservation(context.Background())
	if len(faults) != 1 || faults[0].Stage != "reconciliation" || faults[0].Code != "service_failed" {
		t.Fatalf("repeated discovery failure was not classified and deduplicated: %+v", faults)
	}
	fail = false
	for range 4 {
		_ = s.machineServicesObservation(context.Background())
	}
	if len(faults) != 1 {
		t.Fatalf("successful recovery emitted a failure: %+v", faults)
	}
	fail = true
	_ = s.machineServicesObservation(context.Background())
	if len(faults) != 2 {
		t.Fatalf("successful recovery did not start a new failure episode: %+v", faults)
	}
	fail = false
	s.applyMachineServicesPolicy([]byte(`{"data":{"machine_services_policy":{"generation":2,"explicit_ports":[{"port":22,"address_family":"ipv4"}]}}}`))
	if got := s.machineServicesObservation(context.Background()); !reflect.DeepEqual(got.Services, []api.MachineServicePort{{Port: 22, AddressFamily: "ipv4"}}) {
		t.Fatal("explicit policy", got)
	}
	s.applyMachineServicesPolicy([]byte(`{"data":{"machine_services_policy":{"generation":3,"automatic_discovery_enabled":true,"explicit_ports":[{"port":0,"address_family":"ipv4"}]}}}`))
	if got := s.machineServicesObservation(context.Background()); len(got.Services) != 0 {
		t.Fatal("invalid policy did not withdraw", got)
	}

	mixedCtx, cancelMixed := context.WithCancelCause(t.Context())
	cancelMixed(syscall.EIO)
	s.machineServicesDiscover = func(ctx context.Context) ([]machineservices.Service, error) {
		return nil, errors.Join(ctx.Err(), syscall.ENOSPC)
	}
	_ = s.machineServicesObservation(mixedCtx)
	if got := faults[len(faults)-1]; got.Outcome != "failed" || got.Errno == 0 || got.Stage != "reconciliation" || got.Code != "service_failed" {
		t.Fatalf("mixed cancellation hid the operational discovery cause: %+v", got)
	}
}

func TestMachineServiceCurrentAuthorityExactBinding(t *testing.T) {
	calls := 0
	status := http.StatusOK
	deadline := time.Now().Add(time.Minute)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/runtime-machine-services/authorize" || r.Header.Get("Authorization") != "Bearer runtime-observation-token" || r.Header.Get("X-Paperboat-Machine-Proof") == "" {
			t.Error("missing runtime authentication")
		}
		var body struct {
			UserID   string                `json:"user_id"`
			CLI      string                `json:"cli_client_session_id"`
			Access   string                `json:"access_session_id"`
			Expected nativeprivate.Binding `json:"expected"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.UserID != "user_a" || body.CLI != "cli_a" || body.Access != "access_a" || body.Expected.TargetAddress != "127.0.0.1:3000" || body.Expected.UserID != "" {
			t.Error("wrong exact actor/target body", body)
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"expires_at": deadline}})
	}))
	defer server.Close()
	s := &runtimeObservationSender{endpoint: server.URL + "/v1/runtime-observations", machineID: "machine_a", environmentID: "env_a", installationGeneration: 7, lazyBootID: "boot_a", machineServicesGeneration: 3, machineServicesPorts: []api.MachineServicePort{{Port: 3000, AddressFamily: "ipv4"}}, tokens: livenessObservationTokenSource{}, proofs: livenessObservationProofSource{}, operationID: func() (string, error) { return "operation_a", nil }, client: server.Client()}
	b := nativeprivate.Binding{Schema: nativeprivate.SchemaV1, ResourceKind: "machine_service", ResourceID: "machine_a", OwnerEndpointID: "machine_a", RouteID: "tcp:3000", ResourceGeneration: 1, RouteGeneration: 1, TargetGeneration: 1, Protocol: "tcp", TargetScheme: "tcp", TargetAddress: "127.0.0.1:3000", ExpiresAt: time.Now().Add(time.Minute), InstallationGeneration: 7, BootID: "boot_a", PolicyGeneration: 2, AnnouncementGeneration: 3, UserID: "user_a", CLIClientSessionID: "cli_a", AccessSessionID: "access_a"}
	changed := make(chan struct{}, 1)
	s.machineServiceGrants.changed = changed
	if err := s.validateMachineService(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := s.validateMachineService(context.Background(), b); err != nil || calls != 1 {
			t.Fatal("a fresh grant for the exact binding asked the server again", err, calls)
		}
	}
	changed <- struct{}{} // a machine event drops every remembered grant
	deadline = time.Now().Add(-time.Second)
	if err := s.validateMachineService(context.Background(), b); err != nil {
		t.Fatal("accepted flow treated credential metadata expiry as revocation", err)
	}
	status = http.StatusServiceUnavailable
	if err := s.validateMachineService(context.Background(), b); err == nil || errors.Is(err, admission.ErrRevoked) {
		t.Fatal("authority outage became explicit revocation", err)
	}
	status = http.StatusForbidden
	if err := s.validateMachineService(context.Background(), b); !errors.Is(err, admission.ErrRevoked) {
		t.Fatal("revocation accepted")
	}
	// A binding from a newer announcement is of the worker that is taking over (pb update): the server judges it.
	b.AnnouncementGeneration = 4
	if err := s.validateMachineService(context.Background(), b); !errors.Is(err, admission.ErrRevoked) || calls != 5 {
		t.Fatal("the server's refusal of a newer binding was not asked for or ignored", err, calls)
	}
	status = http.StatusOK
	if err := s.validateMachineService(context.Background(), b); err != nil || calls != 6 {
		t.Fatal("a binding of the worker that is taking over was refused", err, calls)
	}
	// An unrelated service starting or stopping advances the generation (for access to this very
	// machine, `pb access`'s own listener does). A binding issued before that still works while its
	// exact service is announced, and stops working the moment it is not.
	s.machineServicesGeneration = 5
	s.machineServicesPorts = append(s.machineServicesPorts, api.MachineServicePort{Port: 41807, AddressFamily: "ipv4"})
	b.AnnouncementGeneration = 3
	if err := s.validateMachineService(context.Background(), b); err != nil || calls != 7 {
		t.Fatal("an unrelated service change ended access to a service that is still announced", err, calls)
	}
	s.machineServicesPorts = []api.MachineServicePort{{Port: 41807, AddressFamily: "ipv4"}}
	if err := s.validateMachineService(context.Background(), b); !errors.Is(err, admission.ErrRevoked) || calls != 7 {
		t.Fatal("a withdrawn service stayed reachable", err, calls)
	}
}

func TestExplicitMachineServiceProbePolicyAndWithdrawal(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); <-stopped })
	port := listener.Addr().(*net.TCPAddr).Port
	s := &runtimeObservationSender{installationGeneration: 7, lazyBootID: "boot_explicit", lazyStartedAt: time.Now(), machineServicesDiscover: func(context.Context) ([]machineservices.Service, error) {
		return nil, errors.New("socket table unavailable")
	}}
	if got := s.machineServicesObservation(t.Context()); len(got.Services) != 0 {
		t.Fatal("unpublished listener announced")
	}
	policy, _ := json.Marshal(map[string]any{"data": map[string]any{"machine_services_policy": api.MachineServicesPolicy{Generation: 1, ExplicitPorts: []api.MachineServicePort{{Port: port, AddressFamily: "ipv4"}}}}})
	s.applyMachineServicesPolicy(policy)
	active := s.machineServicesObservation(t.Context())
	if !reflect.DeepEqual(active.Services, []api.MachineServicePort{{Port: port, AddressFamily: "ipv4"}}) {
		t.Fatalf("explicit listener without socket ownership: %+v", active)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cancelled := s.machineServicesObservation(ctx)
	if len(cancelled.Services) != 0 || cancelled.Generation <= active.Generation {
		t.Fatal("cancelled probe retained stale availability", cancelled)
	}
	recovered := s.machineServicesObservation(t.Context())
	if len(recovered.Services) != 1 || recovered.Generation <= cancelled.Generation {
		t.Fatal("explicit service failed to recover", recovered)
	}
	s.applyMachineServicesPolicy([]byte(`{"data":{"machine_services_policy":{"generation":2}}}`))
	withdrawn := s.machineServicesObservation(t.Context())
	if len(withdrawn.Services) != 0 || withdrawn.Generation <= recovered.Generation {
		t.Fatal("removed publication retained availability", withdrawn)
	}
	s.applyMachineServicesPolicy(policy)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if got := s.machineServicesObservation(t.Context()); len(got.Services) != 0 {
		t.Fatal("closed explicit service announced", got)
	}
}

// A port reused right after its previous listener stopped is still listed at the server while this host
// has withdrawn it. A flow granted for it is accepted once a fresh scan sees it listening, and refused
// when it is still not there (access-machine read 0 bytes from a just-started origin).
func TestAJustStartedServiceIsAdmittedAfterAFreshScan(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"expires_at": time.Now().Add(time.Minute)}})
	}))
	defer server.Close()
	listening := false
	s := &runtimeObservationSender{endpoint: server.URL + "/v1/runtime-observations", machineID: "machine_a", environmentID: "env_a", installationGeneration: 7, lazyBootID: "boot_a", lazyStartedAt: time.Now(), machineServicesGeneration: 3, machineServicesPolicy: api.MachineServicesPolicy{AutomaticDiscoveryEnabled: true}, tokens: livenessObservationTokenSource{}, proofs: livenessObservationProofSource{}, operationID: func() (string, error) { return "operation_a", nil }, client: server.Client(),
		machineServicesDiscover: func(context.Context) ([]machineservices.Service, error) {
			if !listening {
				return nil, nil
			}
			return []machineservices.Service{{Port: 3000, Loopback: "127.0.0.1"}}, nil
		}}
	b := nativeprivate.Binding{Schema: nativeprivate.SchemaV1, ResourceKind: "machine_service", ResourceID: "machine_a", OwnerEndpointID: "machine_a", RouteID: "tcp:3000", ResourceGeneration: 1, RouteGeneration: 1, TargetGeneration: 1, Protocol: "tcp", TargetScheme: "tcp", TargetAddress: "127.0.0.1:3000", ExpiresAt: time.Now().Add(time.Minute), InstallationGeneration: 7, BootID: "boot_a", PolicyGeneration: 2, AnnouncementGeneration: 2, UserID: "user_a", CLIClientSessionID: "cli_a", AccessSessionID: "access_a"}
	if err := s.validateMachineService(context.Background(), b); !errors.Is(err, admission.ErrRevoked) {
		t.Fatal("a service that is not listening was admitted", err)
	}
	listening = true
	if err := s.validateMachineService(context.Background(), b); err != nil {
		t.Fatal("a just-started service was refused", err)
	}
}

// The periodic observation reuses the port watch's scan of the last interval; a watch or on-demand scan (maxAge 0)
// always looks again.
func TestMachineServicesObservationWithinReusesARecentScan(t *testing.T) {
	scans := 0
	sender := &runtimeObservationSender{
		lazyBootID: "boot", lazyStartedAt: time.Now(), installationGeneration: 1,
		machineServicesDiscover: func(context.Context) ([]machineservices.Service, error) {
			scans++
			return nil, nil
		},
	}
	sender.machineServicesObservationWithin(t.Context(), time.Hour)
	sender.machineServicesObservationWithin(t.Context(), time.Hour)
	if scans != 1 {
		t.Fatalf("%d scans for two observations inside the reuse window, want 1", scans)
	}
	sender.machineServicesObservation(t.Context())
	if scans != 2 {
		t.Fatalf("an on-demand observation did not scan again (%d scans)", scans)
	}
}

// A program restarting in a loop (its port up 4 s, away 4 s) changes what the machine reports three times, not every 4 s;
// a port that goes away once is withdrawn at once, and a looping one is withdrawn when it stays away for a minute.
func TestAFlappingPortIsNotReportedOverAndOver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		web, other := machineservices.Service{Port: 8080, Loopback: "127.0.0.1"}, machineservices.Service{Port: 9000, Loopback: "127.0.0.1"}
		listening := []machineservices.Service{web, other}
		s := &runtimeObservationSender{installationGeneration: 7, lazyBootID: "boot_flap", lazyStartedAt: time.Now(),
			machineServicesPolicy:   api.MachineServicesPolicy{Generation: 1, AutomaticDiscoveryEnabled: true},
			machineServicesDiscover: func(context.Context) ([]machineservices.Service, error) { return listening, nil }}
		ports := func() (out []int) {
			for _, port := range s.machineServicesObservation(t.Context()).Services {
				out = append(out, port.Port)
			}
			return out
		}
		changes := 0
		watch := func(d time.Duration) {
			for range int(d / (2 * time.Second)) {
				time.Sleep(2 * time.Second)
				if s.machineServicesChanged(t.Context()) {
					changes++
				}
			}
		}
		if got := ports(); !slices.Equal(got, []int{8080, 9000}) {
			t.Fatalf("ports = %v", got)
		}
		listening = []machineservices.Service{web}
		if got := ports(); !slices.Equal(got, []int{8080}) {
			t.Fatalf("a port that went away is still announced: %v", got)
		}
		for range 450 { // an hour
			listening = nil
			watch(4 * time.Second)
			listening = []machineservices.Service{web}
			watch(4 * time.Second)
		}
		if changes > 3 {
			t.Fatalf("one looping program was reported %d times in an hour, want 3 (away, back, then held)", changes)
		}
		listening = nil
		watch(flappingPortHold - 2*time.Second)
		if got := ports(); !slices.Equal(got, []int{8080}) {
			t.Fatalf("the looping port was withdrawn early: %v", got)
		}
		watch(4 * time.Second)
		if got := ports(); len(got) != 0 {
			t.Fatalf("a port away for a minute is still announced: %v", got)
		}
	})
}
