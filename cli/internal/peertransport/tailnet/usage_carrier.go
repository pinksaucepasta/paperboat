package tailnet

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=peer-path-accounting
	"tailscale.com/derp"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=peer-path-accounting
	"tailscale.com/types/key"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=peer-path-accounting
	"tailscale.com/wgengine/magicsock"

	"github.com/pinksaucepasta/paperboat/relay/derpquic"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

const relayUsageFreshness = time.Second

type relayUsageSample struct {
	node RegionalNode
	at   time.Time
}
type relayUsageObservation struct{ send, receive relayUsageSample }

// updateUsagePeersLocked follows current admission instead of accumulating
// every peer seen across configuration refreshes. relayAuthority.mu is held.
func (r *relayAuthority) updateUsagePeersLocked(peers []NetworkPeer) {
	current := make(map[key.NodePublic]*relayUsageObservation, len(peers))
	for _, peer := range peers {
		public, err := publicKey(peer.Identity.WireGuardPublicKey)
		if err != nil {
			continue // Invalid network bindings cannot be admitted by Apply.
		}
		current[public] = r.usagePeers[public]
		if current[public] == nil {
			current[public] = &relayUsageObservation{}
		}
	}
	for _, observations := range r.generationUsage {
		for peer := range observations {
			if current[peer] == nil {
				delete(observations, peer)
			}
		}
		for peer := range current {
			if observations[peer] == nil {
				observations[peer] = &relayUsageObservation{}
			}
		}
	}
	r.usagePeers = current
}

// usageObservedCarrier observes the carrier chosen after Magicsock's routing,
// including reverse routes that differ from a peer's advertised home region.
// Embedding preserves cancellation, reconnect and bounded carrier I/O behavior.
type usageObservedCarrier struct {
	magicsock.DERPCarrier
	authority *relayAuthority
	node      RegionalNode
	namespace [32]byte
	closed    atomic.Bool
	// refresh asks for fresh relay authority after a refusal (Authority.relayRefused: on the refusal backoff);
	// admitted ends that backoff once the relay delivers a message (a Connect may return a cached carrier).
	refresh, admitted func()
	// dropRetained forgets this relay's grant held back for a withdrawal grace once the relay refused it
	// (Authority.relayGrantRefused).
	dropRetained func()
}

// A lost listening path is real recovery demand even before a session exists.
// Normal idle grant renewals do not wake recovery; a broken carrier does.
func (c *usageObservedCarrier) lostPath() {
	if c.closed.Load() {
		return
	}
	c.authority.mu.Lock()
	r := c.authority.recovery
	c.authority.mu.Unlock()
	if r != nil && r.repair.CompareAndSwap(false, true) {
		r.poke()
	}
}

func (c *usageObservedCarrier) Connect(ctx context.Context) error {
	err := c.DERPCarrier.Connect(ctx)
	if err != nil && ctx.Err() == nil {
		diagnosticlog.TryInfo("native packet lifecycle", "stage", "relay_connect_failed", "kind", relayErrorKind(err))
		c.refreshIfRejected(err)
		c.lostPath()
	}
	return err
}

// A relay can fence a superseded grant before the next scheduled refresh.
// The carrier already remembers refusals for the same grant, and the authority
// owner coalesces and rate-limits requests for a replacement.
func (c *usageObservedCarrier) refreshIfRejected(err error) {
	// A grant this machine does not hold (relayCredential) already asked on its own backoff: not twice.
	if errors.Is(err, ErrRelayGrantExpired) || errors.Is(err, errRelayNotCurrent) {
		return
	}
	if errors.Is(err, derpquic.ErrAdmission) && c.dropRetained != nil {
		c.dropRetained()
	}
	if c.refresh != nil && (errors.Is(err, derpquic.ErrExpired) || errors.Is(err, derpquic.ErrAdmission)) {
		c.refresh()
	}
}

// relayErrorKind names a relay failure without its text: the relay's own rejection code, else the error's type.
func relayErrorKind(err error) string {
	var rejected *derpquic.Error
	if errors.As(err, &rejected) {
		return fmt.Sprintf("relay_code_%d", rejected.Code)
	}
	return fmt.Sprintf("%T", err)
}

func (c *usageObservedCarrier) Close() error {
	c.closed.Store(true) // an intentional idle reap is not a lost path
	return c.DERPCarrier.Close()
}

func (c *usageObservedCarrier) Transport() string {
	if reporter, ok := c.DERPCarrier.(interface{ Transport() string }); ok {
		return reporter.Transport()
	}
	return ""
}

func (c *usageObservedCarrier) Send(peer key.NodePublic, data []byte) error {
	err := c.DERPCarrier.Send(peer, data)
	if err == nil && wireGuardData(data) {
		c.record(peer, false, time.Now())
	}
	return err
}
func (c *usageObservedCarrier) SendControl(peer key.NodePublic, data []byte) error {
	if control, ok := c.DERPCarrier.(magicsock.DERPControlSender); ok {
		return control.SendControl(peer, data)
	}
	return c.DERPCarrier.Send(peer, data)
}

// relayRefusedRead is a relay refusal seen while reading. magicsock stops a region's reader for good on a fatal error
// and then refuses to prepare that region again, so a grant refused once (a revocation floor the next grant is
// above) left the relay dead until a restart. The carrier keeps the refusal for the grant it answered and lets a
// fresh grant through (derpquic refused); magicsock retries with its own backoff meanwhile. No Unwrap: magicsock
// must not see the fatal cause.
type relayRefusedRead struct{ cause error }

func (e relayRefusedRead) Error() string {
	if e.cause == nil {
		return "the relay refused this machine's grant; waiting for a fresh grant"
	}
	return "the relay refused this machine's grant; waiting for a fresh grant: " + e.cause.Error()
}

// DiagnosticHiddenCause shows the refusal to telemetry (reporting.Project) without exposing it to errors.Is/As.
func (e relayRefusedRead) DiagnosticHiddenCause() error { return e.cause }

func (c *usageObservedCarrier) RecvDetail() (derp.ReceivedMessage, int, error) {
	message, generation, err := c.DERPCarrier.RecvDetail()
	if err != nil {
		diagnosticlog.TryInfo("native packet lifecycle", "stage", "relay_read_failed", "kind", relayErrorKind(err))
		c.refreshIfRejected(err)
		c.lostPath()
		var fatal interface{ Fatal() bool }
		if errors.As(err, &fatal) && fatal.Fatal() {
			err = relayRefusedRead{cause: err}
		}
	}
	if err == nil && c.admitted != nil {
		c.admitted()
	}
	if packet, ok := message.(derp.ReceivedPacket); err == nil && ok && wireGuardData(packet.Data) {
		c.record(packet.Source, true, time.Now())
	}
	return message, generation, err
}
func wireGuardData(data []byte) bool {
	return len(data) >= 4 && data[0] == 4 && data[1] == 0 && data[2] == 0 && data[3] == 0
}
func (c *usageObservedCarrier) record(peer key.NodePublic, receive bool, at time.Time) {
	c.authority.mu.Lock()
	defer c.authority.mu.Unlock()
	observations := c.authority.usagePeers
	if c.namespace != ([32]byte{}) {
		observations = c.authority.generationUsage[c.namespace]
	}
	observation := observations[peer]
	if observation == nil {
		return
	}
	sample := relayUsageSample{node: c.node, at: at}
	if receive {
		observation.receive = sample
	} else {
		observation.send = sample
	}
	if signal, ok := c.authority.hostedData[peer]; ok && !c.node.SelfHosted() {
		close(signal)
		delete(c.authority.hostedData, peer)
	}
}

// hostedRelayData returns a channel closed by the next WireGuard data to or from peer that crosses a
// relay Paperboat hosts. The caller must register it before it reads the path, so no packet slips by.
func (r *relayAuthority) hostedRelayData(peer key.NodePublic) <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hostedData == nil {
		r.hostedData = make(map[key.NodePublic]chan struct{})
	}
	signal, ok := r.hostedData[peer]
	if !ok {
		signal = make(chan struct{})
		r.hostedData[peer] = signal
	}
	return signal
}

// hostedRelayRecent reports whether WireGuard data to or from peer crossed a hosted relay within
// relayUsageFreshness. relayAuthority.mu is held.
func (r *relayAuthority) hostedRelayRecentLocked(peer key.NodePublic, now time.Time) bool {
	observation := r.usagePeers[peer]
	if observation == nil {
		return false
	}
	for _, sample := range []relayUsageSample{observation.send, observation.receive} {
		if !sample.at.IsZero() && now.Sub(sample.at) <= relayUsageFreshness && !sample.node.SelfHosted() {
			return true
		}
	}
	return false
}
