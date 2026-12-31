package tailnet

import (
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/mesh"
	"github.com/pinksaucepasta/paperboat/relay/derpquic"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=network-key-custody
	"tailscale.com/types/key"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=network-fault-injection
	"tailscale.com/types/nettype"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=network-fault-injection
	"tailscale.com/wgengine/magicsock"
)

// A configuration names every other endpoint of the account with its scopes. Its bounds are the ones
// the server issues under (shared/peernetwork). Engine socket limits (MaxFlows) and the client's own
// scope request limit (api.MaxAdmittedNetworkScopes) are not configuration bounds.
const (
	MaxConfigurationBytes = peernetwork.MaxConfigurationBytes
)

// IdleRefresh is the average fallback renewal when no machine event announced a change (idleRefreshDelay).
const IdleRefresh = 20 * time.Minute
const NetworkPort = peernetwork.NetworkPort

var ErrAuthority = errors.New("peer network authority is invalid")
var ErrStaleAuthority = errors.New("peer network authority is stale")

// errBehindAuthority is ErrStaleAuthority for a process that has an older configuration in force than this machine
// stored: during an update the other worker applied one that this worker has yet to ask for.
var errBehindAuthority = fmt.Errorf("%w: another process stored a newer one", ErrStaleAuthority)

// refused is ErrAuthority naming the check that tripped (never a secret: field names, key ids, generations), so a
// log line or `pb doctor` says why every peer is refused (X-27: a bare "authority is invalid" hid a clock check).
func refused(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrAuthority, fmt.Sprintf(format, args...))
}

// ErrSelfMismatch is a signed configuration whose Self is not the identity this authority pinned: a registration
// the server holds for an older identity (a renewed certificate). Registering again replaces it.
var ErrSelfMismatch = errors.New("configuration describes another identity than this machine's")

var ErrExpiredAuthority = errors.New("peer network authority expired; reconnect to Paperboat")

// ErrRelayGrantExpired is a relay grant past its expiry on the server clock (F21-02), e.g. after a long control
// outage. It wraps derpquic.ErrExpired so the carrier retries (bounded by magicsock's relay reconnect backoff)
// instead of latching a final refusal, and relayCredential asks for a fresh grant on demand.
var ErrRelayGrantExpired = fmt.Errorf("relay grant expired; waiting for a fresh grant from Paperboat: %w", derpquic.ErrExpired)

// NetworkBinding is one of the shared signed configuration types, with NetworkScope, NetworkPeer and NetworkConfiguration
// (shared/peernetwork), as the server mints them.
type NetworkBinding = peernetwork.Binding
type NetworkScope = peernetwork.Scope
type NetworkPeer = peernetwork.Peer
type NetworkConfiguration = peernetwork.Configuration

// MaxPeerEndpoints bounds the candidate addresses one peer entry may carry.
const MaxPeerEndpoints = peernetwork.MaxPeerEndpoints

// NetworkKeys is satisfied by the existing authenticated, bounded JWKS cache.
type NetworkKeys interface {
	Lookup(context.Context, string) (ed25519.PublicKey, bool, error)
}
type AuthorityOptions struct {
	Store  config.ProfileStore
	Issuer string
	// Self pins locally approved application identity, not fields from the reply.
	Self NetworkBinding
	Keys NetworkKeys
	// LocalMachineID is the machine this engine runs on (its enrolled registration), so a dial to that
	// machine's own host runtime is known to be local; empty when the machine is not enrolled.
	LocalMachineID string
	// SingleEndpointStore says Store holds this endpoint's files only (the host runtime's state root), so those an
	// earlier enrollment left there are removed once this one's are written.
	SingleEndpointStore bool
	// Process is the listener's mesh.Server.Process: higher in every later process of this machine.
	Process uint32
	// IdleRefresh is the average renewal when no change was announced; zero is the default IdleRefresh. An engine
	// that does not hear every change (the carrier wakes on machine_access only) sets a shorter one.
	IdleRefresh time.Duration
	// OnAuthority is told the outcome of every renewed configuration: the refusal naming the tripped check, or nil
	// when it was accepted. The daemon shows it in pb status and pb doctor.
	OnAuthority func(error)
	// TestOnlyPacketListener supplies real filtered UDP sockets to network fault tests.
	TestOnlyPacketListener nettype.PacketListener
	// TestOnlyDERPCarrier wraps the authenticated carrier for network fault tests.
	TestOnlyDERPCarrier func(magicsock.DERPCarrier) magicsock.DERPCarrier
}

// Authority owns verified configuration and every engine attached through it.
// Application operation credentials and QUIC certificate validation remain mandatory.
type Authority struct {
	reregistered atomic.Pointer[time.Time]
	streamScopes bool
	scopeChanges chan struct{}
	admitted     map[api.AdmittedNetworkScope]int
	carrierPeers map[string]int // peers retained by live WireGuard-backed QUIC associations
	// expiresAt gates new flows; admitted flows are fenced by revocation.
	expiresAt atomic.Int64
	// renewalFailing is set while the last renewal failed: Paperboat is not answering.
	renewalFailing atomic.Bool
	// savedRelays is the digest of the relay state last persisted (relay_restore.go); refreshes are serialized.
	savedRelays  [32]byte
	savedHome    string // the home relay in that file (saveHome); the same goroutine's
	mu           sync.Mutex
	updateMu     sync.Mutex // custody I/O must never hold the expiry/lifecycle lock
	options      AuthorityOptions
	current      *NetworkConfiguration
	private      key.NodePrivate
	closed       bool
	lastVerified time.Time
	done         chan struct{}
	server       *UDPServer
	clientEngine *mesh.Server
	lastReSTUN   time.Time // guarded by mu
	// clientRelay: the client engine was started with at least one relay region (from a descriptor or configured nodes).
	clientRelay bool
	// reportMu guards the endpoint report schedule (endpoint_report.go).
	reportMu         sync.Mutex
	reportTimer      *time.Timer
	lastReport       time.Time
	startupReported  bool
	firstReportAsked time.Time // when the first report was first asked for (holdFirstReportLocked)
	reported         *[]string // the last endpoint set the server accepted; nil before the first
	clients          map[string]authorizedClient
	withdrawing      map[string]withdrawnPeer // withdrawal.go
	clientSlots      chan struct{}
	regional         *RegionalCandidates
	relay            relayAuthority
	recoveryWorkers  sync.WaitGroup
	refreshSlot      chan struct{}
	// refreshedFrom is when the last applied renewal sent its request (guarded by refreshSlot).
	refreshedFrom time.Time
	// announced is when the server last announced a change no applied renewal covers yet; nil when none is pending.
	announced     atomic.Pointer[time.Time]
	refreshWake   chan struct{}
	refreshUrgent chan struct{}
	refreshNow    chan struct{}
	refusals      refusalBackoff // fresh grants asked for after relay refusals (relay_refusal.go)
	admission     relayAdmission // the announced relay admission state (relay_admission_events.go)
	networkMoved  chan struct{}
	relayProbe    chan struct{} // fired with networkMoved: the relay latency watcher probes at once (RelayProbeWake)
	relayAnswered chan struct{}
}

type authorizedClient struct {
	client *UDPClient
	peer   NetworkBinding
	scopes []NetworkScope
	node   key.NodePublic
}

func (a *Authority) EligibleRegionalNodes(role, transport string, allowedRegions map[string]bool, now time.Time) ([]RegionalNode, Redundancy, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.regional == nil || a.closed {
		return nil, RedundancyNone, ErrRegionalAuthority
	}
	return eligible(a.regional, role, transport, allowedRegions, now)
}

// RequestRefresh asks Run to renew the signed configuration now, for example when a peer's
// regional probe arrives while the relay health observations have gone stale. Requests collapse
// and Run spaces the renewals it starts for them.
func (a *Authority) RequestRefresh() {
	select {
	case a.refreshNow <- struct{}{}:
	default:
	}
}

// NetworkChanged tells Run the local network changed (a link, route or address change): a failing renewal stops
// backing off and runs at once, as Tailscale's control client and DERP redial do on a link change.
func (a *Authority) NetworkChanged() {
	select {
	case a.networkMoved <- struct{}{}:
	default:
	}
	select {
	case a.relayProbe <- struct{}{}:
	default:
	}
}

// LinkChanged passes a network change an app saw (mesh.Server.LinkChanged) to the engines this authority runs; their
// monitors then report it to Run, the relay recovery and the endpoint reports like any other link change.
func (a *Authority) LinkChanged(replaced bool) {
	a.mu.Lock()
	engines := []*mesh.Server{a.clientEngine}
	if a.server != nil {
		engines = append(engines, a.server.server)
	}
	a.mu.Unlock()
	for _, engine := range engines {
		if engine != nil {
			engine.LinkChanged(replaced)
		}
	}
}

// RelayProbeWake fires on every network or link change (NetworkChanged, from the engine's netmon callback): the home
// relay is re-measured and re-picked at once, as Tailscale's link change re-runs netcheck.
func (a *Authority) RelayProbeWake() <-chan struct{} {
	if a == nil {
		return nil
	}
	return a.relayProbe
}

// RequestUrgentRefresh asks Run to renew now for a change the server announced (a machine event: an access
// revocation, a peer change). Unlike RequestRefresh it has tokens of its own in the renewal budget, and
// such renewals are spaced by urgentRefreshSpacing.
func (a *Authority) RequestUrgentRefresh() {
	select {
	case a.refreshUrgent <- struct{}{}:
	default:
	}
}

// ChangeAnnounced records that the server announced a change (a machine event), so CatchUp applies it before the next
// stream. The caller also asks Run to renew (RequestRefresh, RequestUrgentRefresh).
func (a *Authority) ChangeAnnounced() {
	now := time.Now()
	a.announced.Store(&now)
}

func NewAuthority(options AuthorityOptions) (*Authority, error) {
	issuer, err := config.NormalizeIssuer(options.Issuer)
	if err != nil || issuer != options.Issuer || options.Keys == nil || !options.Self.ValidLocal() {
		return nil, ErrAuthority
	}
	return &Authority{options: options, done: make(chan struct{}), refreshSlot: make(chan struct{}, 1), refreshWake: make(chan struct{}, 1), refreshNow: make(chan struct{}, 1), networkMoved: make(chan struct{}, 1), relayProbe: make(chan struct{}, 1), relayAnswered: make(chan struct{}, 1), refreshUrgent: make(chan struct{}, 1)}, nil
}

// publicKeyCacheLimit bounds the validated peer keys remembered: an account holds at most a thousand machines.
const publicKeyCacheLimit = 8192

var (
	publicKeys = struct {
		sync.Mutex
		valid map[string]key.NodePublic
	}{valid: make(map[string]key.NodePublic)}
	// lowOrderProbe is a fixed private key: ECDH with it fails for a low-order point. Building it costs one X25519
	// scalar multiplication, so it is built once.
	lowOrderProbe = sync.OnceValue(func() *ecdh.PrivateKey {
		var scalar [32]byte
		scalar[0] = 1
		probe, _ := ecdh.X25519().NewPrivateKey(scalar[:])
		return probe
	})
)

// publicKey parses and validates a peer's WireGuard public key. Validation is an X25519 scalar multiplication
// and the recovery loop validates every peer on every pass (about a third of an idle carrier's CPU, profiled
// 2026-11-11), so a validated key is remembered.
func publicKey(value string) (key.NodePublic, error) {
	publicKeys.Lock()
	remembered, ok := publicKeys.valid[value]
	publicKeys.Unlock()
	if ok {
		return remembered, nil
	}
	result, err := validatePublicKey(value)
	if err != nil {
		return result, err
	}
	publicKeys.Lock()
	if len(publicKeys.valid) >= publicKeyCacheLimit {
		clear(publicKeys.valid)
	}
	publicKeys.valid[value] = result
	publicKeys.Unlock()
	return result, nil
}

func validatePublicKey(value string) (key.NodePublic, error) {
	var result key.NodePublic
	raw, err := base64url.Decode(value)
	if err != nil || len(raw) != 32 || base64.RawURLEncoding.EncodeToString(raw) != value {
		return result, ErrAuthority
	}
	pub, _ := ecdh.X25519().NewPublicKey(raw)
	if _, err := lowOrderProbe().ECDH(pub); err != nil {
		return result, ErrAuthority
	}
	if err := result.UnmarshalText([]byte("nodekey:" + hex.EncodeToString(raw))); err != nil || result.IsZero() {
		return result, ErrAuthority
	}
	return result, nil
}
func privateKey(raw []byte) (key.NodePrivate, error) {
	var result key.NodePrivate
	if len(raw) != 32 || raw[0]&7 != 0 || raw[31]&128 != 0 || raw[31]&64 == 0 || result.UnmarshalText([]byte("privkey:"+hex.EncodeToString(raw))) != nil || result.IsZero() {
		return result, ErrAuthority
	}
	return result, nil
}

// verify checks a signed configuration. restored is a configuration this authority verified before and
// persisted: its body hash is checked against the persisted one by the caller instead of the signature (the
// signing keys may be unreachable with Paperboat), and it is used past its exp (F21-01).
func (a *Authority) verify(ctx context.Context, token string, now time.Time, restored bool) (NetworkConfiguration, string, error) {
	var cfg NetworkConfiguration
	if len(token) > MaxConfigurationBytes {
		return cfg, "", refused("configuration is %d bytes, over %d", len(token), MaxConfigurationBytes)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return cfg, "", refused("configuration has %d parts, not 3", len(parts))
	}
	decode := func(s string) ([]byte, error) {
		b, e := base64url.Decode(s)
		if e != nil || base64.RawURLEncoding.EncodeToString(b) != s {
			return nil, ErrAuthority
		}
		return b, nil
	}
	header, e1 := decode(parts[0])
	body, e2 := decode(parts[1])
	sig, e3 := decode(parts[2])
	var h struct {
		Algorithm string `json:"alg"`
		Type      string `json:"typ"`
		KeyID     string `json:"kid"`
	}
	if e1 != nil || e2 != nil || e3 != nil || len(header) > 1024 || peernetwork.DecodeSigned(header, &h) != nil || h.Algorithm != "EdDSA" || h.Type != peernetwork.ConfigurationType || !peernetwork.ValidID(h.KeyID) {
		return cfg, "", refused("configuration header is malformed (alg %q, typ %q, kid %q)", h.Algorithm, h.Type, h.KeyID)
	}
	if !restored {
		pub, found, err := a.options.Keys.Lookup(ctx, h.KeyID)
		switch {
		case err != nil:
			return cfg, "", refused("signing key %q lookup failed: %v", h.KeyID, err)
		case !found || len(pub) != ed25519.PublicKeySize:
			return cfg, "", refused("signing key %q is not known", h.KeyID)
		case !ed25519.Verify(pub, []byte(parts[0]+"."+parts[1]), sig):
			return cfg, "", refused("signature does not verify with key %q", h.KeyID)
		}
	}
	if err := peernetwork.DecodeSigned(body, &cfg); err != nil {
		return cfg, "", refused("configuration body is invalid: %v", err)
	}
	cfg.DropUnknownScopes()
	if err := cfg.Check(now); err != nil {
		return cfg, "", refused("%v (iat %d, exp %d, now %d, generation %d)", err, cfg.IssuedAt, cfg.ExpiresAt, now.Unix(), cfg.Generation)
	}
	if cfg.Issuer != a.options.Issuer {
		return cfg, "", refused("configuration issuer is not the configured server")
	}
	if cfg.ExpiresAt <= now.Unix() && !restored {
		return cfg, "", ErrExpiredAuthority
	}
	if fields := selfDifferences(cfg.Self, a.options.Self); len(fields) > 0 {
		return cfg, "", fmt.Errorf("%w: %w: differs in %s (configuration endpoint generation %d, machine generation %d; pinned %d, %d)", ErrAuthority, ErrSelfMismatch, strings.Join(fields, ", "), cfg.Self.EndpointGeneration, cfg.Self.MachineGeneration, a.options.Self.EndpointGeneration, a.options.Self.MachineGeneration)
	}
	hash := sha256.Sum256(body)
	return cfg, hex.EncodeToString(hash[:]), nil
}

// selfDifferences names the fields of a configuration's Self that differ from the pinned identity.
func selfDifferences(s, want NetworkBinding) []string {
	var fields []string
	for _, f := range []struct {
		name string
		diff bool
	}{
		{"account_id", s.AccountID != want.AccountID}, {"endpoint_id", s.EndpointID != want.EndpointID}, {"role", s.Role != want.Role},
		{"machine_id", s.MachineID != want.MachineID}, {"endpoint_generation", s.EndpointGeneration != want.EndpointGeneration},
		{"machine_generation", s.MachineGeneration != want.MachineGeneration},
		{"quic_certificate_fingerprint", s.QUICCertificateFingerprint != want.QUICCertificateFingerprint},
		{"quic_public_key", s.QUICPublicKey != want.QUICPublicKey},
	} {
		if f.diff {
			fields = append(fields, f.name)
		}
	}
	return fields
}

// PrepareKey returns only the public registration material. Repeated calls reuse
// a pending key, so loss of a registration response cannot lose private custody.
func (a *Authority) PrepareKey(rotate bool) (string, uint64, error) {
	a.updateMu.Lock()
	defer a.updateMu.Unlock()
	a.mu.Lock()
	closed := a.closed
	a.mu.Unlock()
	if closed {
		return "", 0, ErrAuthority
	}
	var public string
	var generation uint64
	err := a.state(func(s *config.PeerNetworkState) error {
		if s.KeyGeneration >= 1<<53-1 {
			return ErrAuthority
		}
		generation = s.KeyGeneration
		raw := s.PrivateKey
		if rotate || len(raw) == 0 || len(s.PendingKey) != 0 {
			if len(s.PendingKey) == 0 {
				k := key.NewNode().Raw32()
				s.PendingKey = append([]byte(nil), k[:]...)
				clear(k[:])
			}
			raw = s.PendingKey
		}
		k, err := privateKey(raw)
		if err != nil {
			return err
		}
		public = base64.RawURLEncoding.EncodeToString(k.Public().AppendTo(nil))
		return nil
	})
	if err != nil {
		return "", 0, err
	}
	return public, generation, nil
}
func (a *Authority) state(update func(*config.PeerNetworkState) error) error {
	return a.options.Store.UpdatePeerNetworkState(a.options.Issuer, a.options.Self.AccountID, a.options.Self.EndpointID, update)
}

// Apply validates and persists authority before changing traffic admission.
func (a *Authority) Apply(ctx context.Context, token string) error {
	if ctx == nil {
		return ErrAuthority
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cfg, hash, err := a.verify(ctx, token, serverclock.Now(), false)
	if err != nil {
		return err
	}
	a.updateMu.Lock()
	defer a.updateMu.Unlock()
	a.mu.Lock()
	closed := a.closed
	a.mu.Unlock()
	if closed {
		return ErrAuthority
	}
	var selected key.NodePrivate
	var stored uint64
	err = a.state(func(s *config.PeerNetworkState) error {
		stored = s.Generation
		if cfg.Generation < s.Generation {
			return ErrStaleAuthority
		}
		if cfg.Generation == s.Generation && hash != s.ConfigHash {
			return refused("generation %d is already held with different content", cfg.Generation)
		}
		if s.VirtualAddress != "" && s.VirtualAddress != cfg.Self.VirtualAddress {
			return refused("the virtual address changed")
		}
		match := func(raw []byte) bool {
			k, e := privateKey(raw)
			if e != nil {
				return false
			}
			if base64.RawURLEncoding.EncodeToString(k.Public().AppendTo(nil)) != cfg.Self.WireGuardPublicKey {
				return false
			}
			selected = k
			return true
		}
		if cfg.Self.KeyGeneration == s.KeyGeneration && match(s.PrivateKey) {
		} else if cfg.Self.KeyGeneration == s.KeyGeneration+1 && match(s.PendingKey) {
			clear(s.PrivateKey)
			s.PrivateKey = append([]byte(nil), s.PendingKey...)
			clear(s.PendingKey)
			s.PendingKey = nil
			s.KeyGeneration = cfg.Self.KeyGeneration
		} else {
			return refused("configuration key generation %d does not match the local key (generation %d)", cfg.Self.KeyGeneration, s.KeyGeneration)
		}
		s.Generation = cfg.Generation
		s.ConfigHash = hash
		s.VirtualAddress = cfg.Self.VirtualAddress
		return nil
	})
	if err == nil {
		// Kept for a restart without Paperboat (its hash is now custody's); a failed write loses only that.
		if saveErr := a.options.Store.SavePeerNetworkConfiguration(a.options.Issuer, a.options.Self.AccountID, a.options.Self.EndpointID, token); saveErr != nil {
			diagnosticlog.TryWarn("peer network configuration was not kept for an offline restart", "error", saveErr)
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return ErrAuthority
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, ErrStaleAuthority) {
		if a.current == nil || a.current.Generation < stored {
			return errBehindAuthority
		}
		return err
	}
	if err != nil {
		a.dropLocked()
		return err
	}
	if serverclock.Now().Unix() >= cfg.ExpiresAt {
		return ErrExpiredAuthority
	}
	return a.installLocked(cfg, selected, serverclock.Now())
}

func (a *Authority) installLocked(cfg NetworkConfiguration, selected key.NodePrivate, verifiedAt time.Time) error {
	if a.current != nil && a.current.Self != cfg.Self {
		a.dropLocked()
	}
	a.withdrawLocked(a.current, cfg)
	a.current = &cfg
	a.lastVerified = verifiedAt
	a.expiresAt.Store(cfg.ExpiresAt)
	select {
	case a.refreshWake <- struct{}{}:
	default:
	}
	a.private = selected
	if err := a.replaceLocked(); err != nil {
		a.dropLocked()
		return err
	}
	return nil
}

var errRestoreReadOnly = errors.New("peer network state read only")

// ErrNothingToRestore is Restore's answer when no verified configuration was persisted.
var ErrNothingToRestore = errors.New("no verified peer network configuration to restore")

// Restore installs the configuration this authority last verified and persisted, so a daemon restarted while
// Paperboat is unreachable keeps its peers (F21-01, offline until revoked). It is the exact persisted document:
// same body hash, generation, binding and key as the state it was installed with. A configuration already in
// force is kept. The next successful refresh replaces it as usual.
func (a *Authority) Restore(ctx context.Context) error {
	token, err := a.options.Store.LoadPeerNetworkConfiguration(a.options.Issuer, a.options.Self.AccountID, a.options.Self.EndpointID, MaxConfigurationBytes)
	if err != nil {
		return err
	}
	var hash, address string
	var raw []byte
	var generation, keyGeneration uint64
	err = a.state(func(s *config.PeerNetworkState) error {
		hash, address, generation, keyGeneration = s.ConfigHash, s.VirtualAddress, s.Generation, s.KeyGeneration
		raw = append([]byte(nil), s.PrivateKey...)
		return errRestoreReadOnly
	})
	defer clear(raw)
	if !errors.Is(err, errRestoreReadOnly) {
		return err
	}
	if token == "" {
		return ErrNothingToRestore
	}
	cfg, got, err := a.verify(ctx, token, serverclock.Now(), true)
	if err != nil || got != hash || cfg.Generation != generation || cfg.Self.VirtualAddress != address || cfg.Self.KeyGeneration != keyGeneration {
		return errors.Join(ErrAuthority, err)
	}
	selected, err := privateKey(raw)
	if err != nil {
		return err
	}
	if base64.RawURLEncoding.EncodeToString(selected.Public().AppendTo(nil)) != cfg.Self.WireGuardPublicKey {
		return ErrAuthority
	}
	a.updateMu.Lock()
	a.mu.Lock()
	installed := false
	switch {
	case a.closed:
		err = ErrAuthority
	case a.current == nil:
		err = a.installLocked(cfg, selected, time.Unix(cfg.IssuedAt, 0))
		installed = err == nil
	}
	a.mu.Unlock()
	a.updateMu.Unlock()
	if installed {
		a.restoreRelays(ctx)
		// A restart cleans a store that already holds two pairs: renewals answered "unchanged" write nothing.
		a.removeSupersededFiles()
	}
	return err
}

func (a *Authority) dropLocked() {
	a.withdrawing = nil
	a.expiresAt.Store(0)
	a.relay.mu.Lock()
	recovery := a.relay.recovery
	a.relay.recovery = nil
	a.relay.tokens = nil
	a.relay.grants = nil
	a.relay.retained = nil
	a.relay.usagePeers = nil
	a.relay.mu.Unlock()
	if recovery != nil {
		recovery.stop()
	}
	if a.server != nil {
		_ = a.server.Close()
		a.server = nil
	}
	for id, lease := range a.clients {
		_ = lease.client.Close()
		delete(a.clients, id)
	}
	if a.clientEngine != nil {
		a.clientEngine.Close()
		a.clientEngine = nil
	}
	a.current = nil
	a.notifyScopeChangesLocked()
	a.private = key.NodePrivate{}
	a.reportMu.Lock()
	if a.reportTimer != nil {
		a.reportTimer.Stop()
		a.reportTimer = nil
	}
	a.reported, a.lastReport, a.startupReported, a.firstReportAsked = nil, time.Time{}, false, time.Time{}
	a.reportMu.Unlock()
}
func (a *Authority) Close() error {
	a.mu.Lock()
	if !a.closed {
		a.closed = true
		close(a.done)
		a.dropLocked()
	}
	a.mu.Unlock()
	a.recoveryWorkers.Wait()
	return nil
}

// OutOfSync reports whether Paperboat has not answered the last renewal (or the configuration in force is past
// its refresh hint): the daemon is running on its last verified state (pb status/doctor "out of sync with
// Paperboat").
func (a *Authority) OutOfSync() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.current != nil && (a.renewalFailing.Load() || serverclock.Now().Unix() >= a.current.ExpiresAt)
}

// LastVerifiedAt is when the configuration in force was verified and installed; zero without one.
func (a *Authority) LastVerifiedAt() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.current == nil {
		return time.Time{}
	}
	return a.lastVerified
}

// usableLocked: past exp the last verified configuration stays in force while Paperboat is unreachable (offline
// until revoked, F21-01): scopes end at their own expiry or by a newer configuration, never by the refresh hint.
func (a *Authority) usableLocked() bool { return a.current != nil }

// Allows is the network scope check; it does not replace operation-token checks.
func (a *Authority) Allows(peerID, resourceID, capability, direction string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.usableLocked() {
		diagnosticlog.TryInfo("native scope admission", "reason", "authority_unusable")
		return false
	}
	peerFound, resourceFound, capabilityFound, directionFound := false, false, false, false
	for _, p := range a.current.Peers {
		if p.Identity.EndpointID == peerID {
			peerFound = true
			for _, s := range p.Scopes {
				if s.ResourceKind != "machine_network" && s.ResourceID == resourceID {
					resourceFound = true
					if s.Capability == capability {
						capabilityFound = true
						if s.Direction == direction {
							directionFound = true
						}
					}
				}
				if s.ResourceKind != "machine_network" && s.ResourceID == resourceID && s.Capability == capability && s.Direction == direction && scopeLive(s, serverclock.Now().Unix()) {
					return true
				}
			}
		}
	}
	diagnosticlog.TryInfo("native scope admission", "reason", "scope_rejected", "peer_found", peerFound, "resource_found", resourceFound, "capability_found", capabilityFound, "direction_found", directionFound)
	return false
}

// DialStanding is the scope a new terminal, exec, file transfer or inspector stream to machineID dials on when its own access session
// is not in this document yet, mirroring the host's standing rule (native Session.standingResource): the machine's
// standing machine_access rule for capability (a team host), else the personal mesh pair (the caller's own machine,
// whose host admits its own account by its signed rules). Empty when neither is held. Like Tailscale's SSH, which
// decides from the netmap it holds (ref/tailscale/ssh/tailssh/tailssh.go evalSSHPolicy), the stream then needs no
// control-plane round trip; the host still verifies the operation credential and its own rules.
func (a *Authority) DialStanding(peerID, machineID, capability string) string {
	if machineID == "" || !peernetwork.StandingStream(capability) {
		return ""
	}
	if a.Allows(peerID, machineID, capability, "dial") {
		return machineID
	}
	return a.PersonalScope(peerID)
}

// PersonalScope is the id of the live personal mesh pair (machine_network connect, dial) this document holds for
// peerID, or empty.
func (a *Authority) PersonalScope(peerID string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.usableLocked() {
		return ""
	}
	for _, p := range a.current.Peers {
		if p.Identity.EndpointID != peerID {
			continue
		}
		for _, s := range p.Scopes {
			if s.ResourceKind == "machine_network" && s.Capability == "connect" && s.Direction == "dial" && scopeLive(s, serverclock.Now().Unix()) {
				return s.ResourceID
			}
		}
	}
	return ""
}

// Self returns the currently authorized local binding without exposing the
// mutable configuration document. Callers must treat failure as revocation.
func (a *Authority) Self() (NetworkBinding, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.usableLocked() {
		return NetworkBinding{}, ErrAuthority
	}
	return a.current.Self, nil
}

// Peer returns one currently authorized peer binding. The returned value is a
// copy; every subsequent operation must still pass Allows at its own boundary.
func (a *Authority) Peer(endpointID string) (NetworkBinding, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.usableLocked() {
		return NetworkBinding{}, ErrAuthority
	}
	for _, peer := range a.current.Peers {
		if peer.Identity.EndpointID == endpointID && peerAdmissionExpiry(peer) > serverclock.Now().Unix() {
			return peer.Identity, nil
		}
	}
	return NetworkBinding{}, ErrAdmission
}

// PeerAt resolves the signed identity assigned to an accepted virtual address.
func (a *Authority) PeerAt(address netip.Addr) (NetworkBinding, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.usableLocked() || !address.IsValid() {
		return NetworkBinding{}, ErrAuthority
	}
	for _, peer := range a.current.Peers {
		if peer.Identity.VirtualAddress == address.String() {
			return peer.Identity, nil
		}
	}
	return NetworkBinding{}, ErrAdmission
}

// AllowsAdmitted checks explicit resource withdrawal without reapplying the
// admission credential's lifetime to work that has already been accepted.
func (a *Authority) AllowsAdmitted(peerID, resourceID, capability, direction string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.current == nil {
		return false
	}
	for _, p := range a.current.Peers {
		if p.Identity.EndpointID != peerID {
			continue
		}
		for _, scope := range p.Scopes {
			if scope.ResourceKind != "machine_network" && scope.ResourceID == resourceID && scope.Capability == capability && scope.Direction == direction {
				return true
			}
		}
	}
	return false
}
