package tailnet

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/peernetwork"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/mesh"
	"github.com/pinksaucepasta/paperboat/relay/derpquic"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=regional-recovery-test
	"tailscale.com/tailcfg"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=regional-recovery-test
	"tailscale.com/types/key"
)

func TestRegionalRecoveryRecreatedAfterAuthorityDrop(t *testing.T) {
	a, configuration, signer, _ := networkTestAuthority(t)
	if err := a.Apply(t.Context(), networkToken(t, signer, configuration)); err != nil {
		t.Fatal(err)
	}

	workerCtx, cancelWorker := context.WithCancel(context.Background())
	old := &regionalRecovery{authority: a, control: newRegionalControl(a.private, time.Now), cancel: cancelWorker, done: make(chan struct{}), ready: make(chan struct{}), inbox: make(chan regionalInbound, 64)}
	a.recoveryWorkers.Add(1)
	go func() {
		defer a.recoveryWorkers.Done()
		defer close(old.done)
		<-workerCtx.Done()
	}()
	a.relay.mu.Lock()
	a.relay.regionalRecoveryConfigured = true
	a.relay.recovery = old
	a.relay.mu.Unlock()

	a.mu.Lock()
	a.dropLocked()
	a.mu.Unlock()
	select {
	case <-old.done:
	case <-time.After(time.Second):
		t.Fatal("detached regional recovery worker did not stop")
	}
	if _, err := a.Descriptor(configuration.Peers[0].Identity.EndpointID); !errors.Is(err, ErrAuthority) {
		t.Fatalf("dropped authority admitted descriptor: %v", err)
	}
	if err := a.PrepareRegional(t.Context(), ""); !errors.Is(err, ErrAuthority) {
		t.Fatalf("dropped authority prepared regional recovery: %v", err)
	}
	a.relay.mu.Lock()
	retained := a.relay.recovery
	a.relay.mu.Unlock()
	if retained != nil {
		t.Fatal("dropped authority retained newly prepared recovery")
	}

	configuration.Generation++
	configuration.IssuedAt = time.Now().Unix()
	configuration.ExpiresAt = configuration.IssuedAt + 300
	configuration.Peers[0].Scopes[0].ExpiresAt = configuration.ExpiresAt
	if err := a.Apply(t.Context(), networkToken(t, signer, configuration)); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.clientEngine = &mesh.Server{}
	a.mu.Unlock()
	if err := a.PrepareRegional(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	a.relay.mu.Lock()
	fresh, configured := a.relay.recovery, a.relay.regionalRecoveryConfigured
	a.relay.mu.Unlock()
	if !configured || fresh == nil || fresh == old {
		t.Fatal("fresh authority reused stopped regional recovery")
	}
	select {
	case <-fresh.done:
		t.Fatal("fresh regional recovery starts stopped")
	default:
	}
	if fresh.control == old.control || !fresh.control.private.Equal(a.private) {
		t.Fatal("fresh regional recovery reused old control authority")
	}
}

func TestRegionalControlHookPreservesApplicationAndBootstrapPackets(t *testing.T) {
	r := &regionalRecovery{inbox: make(chan regionalInbound, 1)}
	a := &Authority{relay: relayAuthority{recovery: r}}
	for _, packet := range [][]byte{{1, 0, 0, 0, 9}, []byte("meow\x02"), []byte("unrecognized")} {
		if a.relayControl(1, key.NewNode().Public(), packet) {
			t.Fatal("unrelated packet consumed by regional metadata hook")
		}
	}
	if len(r.inbox) != 0 {
		t.Fatal("application traffic queued as control")
	}
	p := append(append([]byte(nil), regionalControlMagic...), 1)
	if !a.relayControl(1, key.NewNode().Public(), p) || len(r.inbox) != 1 {
		t.Fatal("regional metadata not routed")
	}
	// A full queue drops metadata instead of blocking the encrypted packet reader.
	if !a.relayControl(1, key.NewNode().Public(), p) || len(r.inbox) != 1 {
		t.Fatal("control queue bound changed")
	}
}

func TestRegionalRetryBoundsAndProcessReset(t *testing.T) {
	n := RegionalNode{NodeGeneration: 1, ProcessEpoch: "first"}
	now := time.Unix(100, 0)
	var r regionalRetry
	for _, delay := range []time.Duration{3, 6, 12, 12, 12} {
		r = r.failed(n, now)
		if got := r.next.Sub(now); got != delay*time.Second {
			t.Fatalf("retry delay %v, want %vs", got, delay)
		}
	}
	n.ProcessEpoch = "replacement"
	r = r.failed(n, now)
	if r.next.Sub(now) != 3*time.Second {
		t.Fatal("replacement process inherited old failure backoff")
	}
}

type failingRegionalEngine struct{ cause error }

func (*failingRegionalEngine) SetRelayRegions([]*tailcfg.DERPRegion) error { return nil }
func (*failingRegionalEngine) SetPeerRelayNodes([]*tailcfg.Node) error     { return nil }
func (*failingRegionalEngine) RelayTransport(tailcfg.DERPRegionID) string  { return "direct" }
func (e *failingRegionalEngine) PrepareRelay(context.Context, tailcfg.DERPRegionID) error {
	return e.cause
}
func (*failingRegionalEngine) OnNetworkChange(func()) func() { return func() {} }
func (*failingRegionalEngine) ReSTUN(string)                 {}
func (*failingRegionalEngine) SetPeerRelayRegion(key.NodePublic, tailcfg.DERPRegionID) error {
	return nil
}
func (*failingRegionalEngine) SendRelayControl(key.NodePublic, tailcfg.DERPRegionID, []byte) error {
	return nil
}

func TestRegionalStatusDoesNotExposePreparationErrorText(t *testing.T) {
	a, configuration, signer, _ := networkTestAuthority(t)
	if err := a.Apply(t.Context(), networkToken(t, signer, configuration)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	node := RegionalNode{
		NodeID: "relay_test", NodeGeneration: 1, ProcessEpoch: "epoch_test", Region: "test", FailureDomain: "domain_test",
		Roles: []string{"relay"}, Transports: []string{"derp_quic"}, EndpointHost: "127.0.0.1", EndpointQUICPort: 443,
		State: "ready", ObservedAt: now, ExpiresAt: now + 60, CapacityUsed: 1, CapacityObservedAt: now,
	}
	a.regional = &RegionalCandidates{IssuedAt: now, ExpiresAt: now + 60, Nodes: []RegionalNode{node}}
	a.relay.mu.Lock()
	a.relay.grants = map[string]peernetwork.RelayGrant{node.NodeID: {NodeID: node.NodeID, NodeGeneration: node.NodeGeneration, ProcessEpoch: node.ProcessEpoch, ExpiresAt: now + 60}}
	r := &regionalRecovery{
		authority: a, control: newRegionalControl(a.private, time.Now), engine: &failingRegionalEngine{cause: errors.New("private relay hostname and token")},
		peerID: "machine_test", done: make(chan struct{}), ready: make(chan struct{}), inbox: make(chan regionalInbound, 64),
	}
	a.relay.recovery = r
	a.relay.mu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	go r.run(ctx)
	defer cancel()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		status := a.RegionalStatus()
		if status.Reason == "no_mutually_reachable_node" {
			if got := status.ProbeFailures[node.NodeID]; got != "prepare_failed" {
				t.Fatalf("preparation status=%q", got)
			}
			if strings.Contains(status.ProbeFailures[node.NodeID], "private relay") || strings.Contains(status.ProbeFailures[node.NodeID], "token") {
				t.Fatalf("status exposed transport text: %+v", status)
			}
			cancel()
			select {
			case <-r.done:
			case <-time.After(time.Second):
				t.Fatal("regional recovery worker did not stop after cancellation")
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("regional status did not report failed preparation: %+v", a.RegionalStatus())
}

// A recovery with no bound pair has no relay path to report: pb status must not warn "No relay is usable"
// for an engine whose dials all went direct.
func TestRegionalStatusWithNoBoundPairReportsNothing(t *testing.T) {
	a := &Authority{}
	r := &regionalRecovery{authority: a, status: RegionalStatus{Redundancy: RedundancyNone, Reason: "no_mutually_reachable_node"}}
	a.relay.recovery = r
	if got := a.RegionalStatus(); got.Reason != "" || got.NodeID != "" {
		t.Fatalf("unbound recovery reported %+v", got)
	}
	r.peerID = "machine_test"
	if got := a.RegionalStatus(); got.Reason != "no_mutually_reachable_node" {
		t.Fatalf("bound recovery lost its status: %+v", got)
	}
}

// Regional recovery follows the pair last dialed successfully: it stayed on the first peer ever prepared and
// pb status warned about that pair while the machines in use reached their relays (Linux test machine 2026-10-27).
func TestRegionalRecoveryFollowsTheLastDialedPair(t *testing.T) {
	a := &Authority{}
	r := &regionalRecovery{authority: a, engine: &failingRegionalEngine{cause: errors.New("unused")}, peerID: "machine_first"}
	a.relay.recovery = r
	a.BindRegionalPeer("machine_in_use")
	if got := r.pair(); got != "machine_in_use" {
		t.Fatalf("recovery pair = %q after a dial to machine_in_use", got)
	}
	idle := &regionalRecovery{authority: a}
	a.relay.recovery = idle
	a.BindRegionalPeer("machine_in_use") // not started yet: PrepareRegional binds it
	if got := idle.pair(); got != "" {
		t.Fatalf("unstarted recovery bound to %q", got)
	}
}

// An unusable relay state shows only once it has lasted regionalWarningDelay (Tailscale's TimeToVisible): a
// probe round between relays is not a warning.
func TestUnusableRelayIsReportedAfterTheWarningDelay(t *testing.T) {
	previous := regionalWarningDelay
	regionalWarningDelay = 200 * time.Millisecond
	t.Cleanup(func() { regionalWarningDelay = previous })
	a := &Authority{}
	r := &regionalRecovery{authority: a, peerID: "machine_test", status: RegionalStatus{Redundancy: RedundancyNone, Reason: "regional_admission_denied"}}
	a.relay.recovery = r
	if got := a.RegionalStatus(); got.Reason != "" {
		t.Fatalf("unusable relay reported at once: %+v", got)
	}
	time.Sleep(250 * time.Millisecond)
	if got := a.RegionalStatus(); got.Reason != "regional_admission_denied" {
		t.Fatalf("unusable relay not reported after the delay: %+v", got)
	}
	r.mu.Lock()
	r.status = RegionalStatus{NodeID: "relay_a", Reason: "healthy_choice_retained"}
	r.mu.Unlock()
	_ = a.RegionalStatus()
	r.mu.Lock()
	r.status = RegionalStatus{Redundancy: RedundancyNone, Reason: "regional_admission_denied"}
	r.mu.Unlock()
	if got := a.RegionalStatus(); got.Reason != "" {
		t.Fatalf("a new unusable period was reported without its own delay: %+v", got)
	}
}

// A direct contact is already authorized by the signed network. Regional
// rendezvous continues independently, including while its relay is unavailable.
func TestDirectPeerDoesNotWaitForRegionalRendezvous(t *testing.T) {
	a, cfg, signer, _ := networkTestAuthority(t)
	cfg.Peers[0].Endpoints = []string{"192.0.2.10:41642"}
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err != nil {
		t.Fatal(err)
	}
	engine := &mesh.Server{}
	a.mu.Lock()
	a.clientEngine = engine
	a.mu.Unlock()
	a.relay.mu.Lock()
	a.relay.regionalRecoveryConfigured = true
	recovery := a.newRegionalRecoveryLocked()
	recovery.engine = engine
	a.relay.recovery = recovery
	a.relay.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if err := a.PrepareRegional(ctx, cfg.Peers[0].Identity.EndpointID); err != nil {
		t.Fatal("authorized direct peer waited for regional rendezvous", err)
	}
}

func TestDeniedFenceBacksOffToTheCapLogsOnceAndClearsOnRecovery(t *testing.T) {
	var f deniedFence
	now := time.Unix(1000, 0)
	if f.holds(5, now) {
		t.Fatal("a fence that never denied holds")
	}
	for n := 1; n <= 12; n++ {
		if began := f.deny(5, now); began != (n == 1) {
			t.Fatalf("denial %d reported began=%v: the refused state must be announced once", n, began)
		}
		wait := f.next.Sub(now)
		if wait >= deniedBackoffCap*3/2 || wait < deniedBackoffBase/2 {
			t.Fatalf("denial %d waits %v: outside the jittered 0.5 s to 5 s cap", n, wait)
		}
		if n > 6 && wait < deniedBackoffCap/2 {
			t.Fatalf("denial %d waits %v: the backoff never reached its cap", n, wait)
		}
	}
	if !f.holds(5, now) || !f.holds(4, now) {
		t.Fatal("the fence does not hold the refused grant right after a denial")
	}
	if f.holds(6, now) {
		t.Fatal("a newer grant must lift the fence at once")
	}
	if f.holds(5, now.Add(deniedBackoffCap*2)) {
		t.Fatal("the fence outlived its backoff cap")
	}
	since, was := f.clear()
	if !was || !since.Equal(now) {
		t.Fatalf("recovery reported was=%v since=%v", was, since)
	}
	if _, again := f.clear(); again {
		t.Fatal("recovery was reported twice")
	}
	if f.holds(5, now) {
		t.Fatal("a cleared fence still holds")
	}
}

func TestDeniedFenceLiftsOnANetworkChangeAndRestartsItsBackoff(t *testing.T) {
	var f deniedFence
	now := time.Unix(1000, 0)
	for i := 0; i < 10; i++ {
		f.deny(5, now)
	}
	f.networkChanged()
	if f.holds(5, now) {
		t.Fatal("a network change did not lift the wait")
	}
	if began := f.deny(5, now); began {
		t.Fatal("a network change ended the refused state; only a relay that prepares may")
	}
	if wait := f.next.Sub(now); wait >= deniedBackoffBase*3/2*2 {
		t.Fatalf("backoff after a network change is %v: it did not restart", wait)
	}
	var idle deniedFence
	idle.networkChanged() // nothing refused: nothing to reset
	if idle.failures != 0 {
		t.Fatal("a network change invented a refusal")
	}
}

type fatalRefusal struct{}

func (fatalRefusal) Error() string { return "relay refused admission" }
func (fatalRefusal) Fatal() bool   { return true }

// scriptedRegionalEngine refuses admission (fatally) until allow is set, counts the attempts and keeps the
// network-change callback the recovery loop registered.
type scriptedRegionalEngine struct {
	failingRegionalEngine
	mu         sync.Mutex
	allow      bool
	attempts   int
	callback   func()
	registered int
	released   int
}

func (e *scriptedRegionalEngine) PrepareRelay(context.Context, tailcfg.DERPRegionID) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.attempts++
	if e.allow {
		return nil
	}
	return fatalRefusal{}
}

func (e *scriptedRegionalEngine) OnNetworkChange(f func()) func() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.callback, e.registered = f, e.registered+1
	return func() { e.mu.Lock(); e.released++; e.mu.Unlock() }
}

func (e *scriptedRegionalEngine) state() (attempts int, registered, released int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.attempts, e.registered, e.released
}

// After every relay refused admission, the loop tries them again on its own (no new grant, no restart): the
// 22-minute wedge of F21-48 on Windows held the relay path until a daemon restart.
// refusingRecovery is a recovery loop (not started) over one relay that refuses admission until engine.allow.
func refusingRecovery(t *testing.T) (*Authority, *regionalRecovery, *scriptedRegionalEngine) {
	a, configuration, signer, _ := networkTestAuthority(t)
	if err := a.Apply(t.Context(), networkToken(t, signer, configuration)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	node := RegionalNode{
		NodeID: "relay_test", NodeGeneration: 1, ProcessEpoch: "epoch_test", Region: "test", FailureDomain: "domain_test",
		Roles: []string{"relay"}, Transports: []string{"derp_quic"}, EndpointHost: "127.0.0.1", EndpointQUICPort: 443,
		State: "ready", ObservedAt: now, ExpiresAt: now + 600, CapacityUsed: 1, CapacityObservedAt: now,
	}
	a.regional = &RegionalCandidates{IssuedAt: now, ExpiresAt: now + 600, Nodes: []RegionalNode{node}}
	a.relay.mu.Lock()
	a.relay.grants = map[string]peernetwork.RelayGrant{node.NodeID: {NodeID: node.NodeID, NodeGeneration: node.NodeGeneration, ProcessEpoch: node.ProcessEpoch, ExpiresAt: now + 600}}
	engine := &scriptedRegionalEngine{}
	r := &regionalRecovery{
		authority: a, control: newRegionalControl(a.private, time.Now), engine: engine, wake: make(chan struct{}, 1),
		peerID: "machine_test", done: make(chan struct{}), ready: make(chan struct{}), inbox: make(chan regionalInbound, 64),
	}
	a.relay.recovery = r
	a.relay.mu.Unlock()
	return a, r, engine
}

func TestRegionalRecoveryTriesRefusedRelaysAgainWithoutANewGrant(t *testing.T) {
	_, r, engine := refusingRecovery(t)
	ctx, cancel := context.WithCancel(t.Context())
	go r.run(ctx)
	defer cancel()
	waitFor := func(what string, limit time.Duration, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if ok() {
				return
			}
		}
		t.Fatalf("%s did not happen within %v", what, limit)
	}
	denied := func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.status.Reason == "regional_admission_denied" }
	waitFor("the refusal", 5*time.Second, denied)
	if _, registered, _ := engine.state(); registered != 1 {
		t.Fatalf("the loop registered %d network-change callbacks, want 1", registered)
	}
	engine.mu.Lock()
	engine.allow = true
	engine.mu.Unlock()
	waitFor("the relay being tried again with the same grant", 15*time.Second, func() bool { return !denied() })
	cancel()
	select {
	case <-r.done:
	case <-time.After(2 * time.Second):
		t.Fatal("recovery did not stop")
	}
	if _, _, released := engine.state(); released != 1 {
		t.Fatalf("the network-change callback was released %d times, want 1", released)
	}
	// the registered callback only signals; it never blocks the network monitor
	engine.callback()
	engine.callback()
}

// G-45: while every relay refuses and renewals fail (the API was cut), the fence keeps asking for a fresh grant on
// its backoff and tells Run a relay answered, so a renewal on its failure backoff retries now; once a relay accepts,
// both typed admission events are on the recorder a PrepareRegional caller lent; the refused status is cleared.
func TestRegionalRefusalKeepsAskingForAGrantAndRecordsAdmissionEvents(t *testing.T) {
	a, r, engine := refusingRecovery(t)
	recorder := diagnostics.NewMemoryRecorder()
	r.authority.admission.recorder.Store(recorder) // as PrepareRegional does for a caller carrying one
	ctx, cancel := context.WithCancel(t.Context())
	go r.run(ctx)
	defer func() { cancel(); <-r.done }()
	answered := func(limit time.Duration) bool {
		select {
		case <-a.relayAnswered:
			return true
		case <-time.After(limit):
			return false
		}
	}
	if !answered(5 * time.Second) {
		t.Fatal("the first refusal did not wake a failing renewal")
	}
	<-a.refreshNow
	if !answered(10 * time.Second) { // refusalRenewBase 2 s jittered to at most 3 s, after a sweep of at most 5 s
		t.Fatal("a second refusal under the same grant never asked again: the machine stays fenced until restart")
	}
	engine.mu.Lock()
	engine.allow = true
	engine.mu.Unlock()
	codes := func() []string {
		var out []string
		for _, e := range recorder.Recent() {
			if e.Category == "peer_transport" {
				out = append(out, e.Code)
			}
		}
		return out
	}
	for deadline := time.Now().Add(30 * time.Second); len(codes()) < 2 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	if got := codes(); len(got) != 2 || got[0] != RelayAdmissionDeniedCode || got[1] != RelayAdmissionRestoredCode {
		t.Fatalf("admission events = %v, want [%s %s]", got, RelayAdmissionDeniedCode, RelayAdmissionRestoredCode)
	}
	r.mu.Lock()
	reason := r.status.Reason
	r.mu.Unlock()
	if reason == "regional_admission_denied" {
		t.Fatal("relays accept this machine again but the status still says admission denied")
	}
}

// pbvm4 12-02: one relay refusing every grant about every 5 s made ~22 renewals a minute. Every refusal (fence sweep,
// carrier dial or read) shares one jittered 2 s to 1 min backoff, reset only by an admission.
func TestRelayRefusalsAskForAGrantOnABoundedBackoff(t *testing.T) {
	var b refusalBackoff
	now := time.Unix(1000, 0)
	asks := 0
	for end := now.Add(5 * time.Minute); now.Before(end); now = now.Add(time.Second) { // a refusal every second
		if b.due("relay_a", now) {
			asks++
		}
	}
	// 2+4+8+16+32 s, then a minute each (jittered 0.5x-1.5x): about 9; the old once-per-refusal path made 300.
	if asks > 14 {
		t.Fatalf("%d grant requests in 5 minutes of refusals, want at most 14", asks)
	}
	if asks < 4 {
		t.Fatalf("%d grant requests in 5 minutes of refusals: the backoff stopped asking", asks)
	}
	b.due("relay_a", now) // relay_a is now inside a wait, whether this asked or not
	if b.due("relay_a", now) || !b.due("relay_b", now) {
		t.Fatal("a second relay's refusal shares the first one's wait")
	}
	b.reset("relay_b") // relay_b admits: relay_a keeps its wait
	if b.due("relay_a", now) {
		t.Fatal("another relay's admission ended this relay's backoff")
	}
	b.due("relay_c", now.Add(5*refusalRenewCap))
	if len(b.sources) != 1 {
		t.Fatalf("%d backoff entries after the others went quiet for 5 minutes, want 1", len(b.sources))
	}
	b.reset("relay_a")
	if !b.due("relay_a", now) {
		t.Fatal("an admission did not end the backoff")
	}
}

func TestCarrierRefusalsShareTheAuthorityBackoff(t *testing.T) {
	a, _, _, _ := networkTestAuthority(t)
	c := &usageObservedCarrier{DERPCarrier: &usageFakeCarrier{err: derpquic.ErrAdmission}, authority: &a.relay, refresh: func() { a.relayRefused("relay_a") }, admitted: func() { a.relayAdmitted("relay_a") }}
	asked := 0
	for i := 0; i < 50; i++ {
		_, _, _ = c.RecvDetail()
		select {
		case <-a.refreshNow:
			asked++
		default:
		}
	}
	if asked != 1 {
		t.Fatalf("50 refusals in a row asked for %d grants, want 1 until the backoff passes", asked)
	}
}

// G-45 (run 20261202T142649Z): every relay refused the machine, then its own identity changed (the forced refusal
// rotates and restores the key; a real machine re-registers on ErrSelfMismatch), and installLocked dropped the
// recovery loop (authority.go installLocked -> dropLocked). The next dial built a new loop with a zero fence, so
// when relays admitted the machine relay_admission_restored was never written. The announced denial belongs to the
// Authority and survives a new loop.
func TestAdmissionRestoredIsRecordedByTheRecoveryLoopThatReplacedTheDenyingOne(t *testing.T) {
	a, r, _ := refusingRecovery(t)
	recorder := diagnostics.NewMemoryRecorder()
	r.authority.admission.recorder.Store(recorder)
	codes := func() []string {
		var out []string
		for _, e := range recorder.Recent() {
			if e.Category == "peer_transport" {
				out = append(out, e.Code)
			}
		}
		return out
	}
	ctx, cancel := context.WithCancel(t.Context())
	go r.run(ctx)
	for deadline := time.Now().Add(10 * time.Second); len(codes()) < 1 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	cancel() // the identity changed: dropLocked stops this loop
	<-r.done
	next := &regionalRecovery{
		authority: a, control: newRegionalControl(a.private, time.Now), engine: &scriptedRegionalEngine{allow: true}, wake: make(chan struct{}, 1),
		peerID: "machine_test", done: make(chan struct{}), ready: make(chan struct{}), inbox: make(chan regionalInbound, 64),
	}
	a.relay.mu.Lock()
	a.relay.recovery = next
	a.relay.mu.Unlock()
	ctx, cancel = context.WithCancel(t.Context())
	go next.run(ctx)
	defer func() { cancel(); <-next.done }()
	for deadline := time.Now().Add(15 * time.Second); len(codes()) < 2 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	if got := codes(); len(got) != 2 || got[0] != RelayAdmissionDeniedCode || got[1] != RelayAdmissionRestoredCode {
		t.Fatalf("admission events = %v, want [%s %s]", got, RelayAdmissionDeniedCode, RelayAdmissionRestoredCode)
	}
}
