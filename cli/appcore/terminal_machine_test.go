//go:build linux

package appcore

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/nativesession"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/process"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	hostserver "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	hostsession "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/endpointidentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/derpquic"
	"github.com/pinksaucepasta/paperboat/shared/peerconsumer"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

const (
	hostMachine  = "machine_host"
	hostTerminal = "ses_host"
	hostAccess   = "access_host"
	hostToken    = "terminal-token"
	hostNode     = "relay_host"
	hostEpoch    = "epoch_host"
)

// screenPlatform keeps what the terminals show.
type screenPlatform struct {
	*apiPlatform
	mu     sync.Mutex
	screen bytes.Buffer
}

func (p *screenPlatform) TerminalOutput(_ string, data []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.screen.Write(data)
}

func (p *screenPlatform) waitShows(t *testing.T, text string) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		p.mu.Lock()
		shown := bytes.Contains(p.screen.Bytes(), []byte(text))
		p.mu.Unlock()
		if shown {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the phone never showed %q", text)
		}
	}
}

type oneKey struct{ public ed25519.PublicKey }

func (k oneKey) Lookup(context.Context, string) (ed25519.PublicKey, bool, error) {
	return k.public, true, nil
}

// terminalOwner is the person the server's terminal credential names.
type terminalOwner struct{}

func (terminalOwner) Authorize(context.Context, protocol.Frame) (hostserver.Authorization, error) {
	return hostserver.Authorization{JournalBinding: "owner", UserID: "acct_me", AccountID: "acct_me", ActorAccountID: "acct_me", ClientID: "cli_1", SessionID: hostTerminal,
		TerminalRole: hostserver.TerminalRoleOwner, ResourceID: hostAccess, MachineID: hostMachine, ExpiresAt: time.Now().Add(time.Hour)}, nil
}

// terminalHost is a machine's terminal service, with a real shell.
func terminalHost(t *testing.T) *hostserver.NativeAssociationManager {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	root := shorttemp.Dir(t)
	adapter, err := pty.NewShellAdapter(root)
	must(err)
	sessions, err := hostsession.NewManager(hostsession.ManagerConfig{Launch: func(command pty.Command) (hostsession.PTYProcess, error) { return adapter.Start(command) }, MaxSessions: 2})
	must(err)
	shell, err := filepath.EvalSymlinks("/bin/sh")
	must(err)
	launcher, err := process.NewShellLauncher(shell, []string{"HOME=" + root, "PATH=/usr/bin:/bin", "TERM=xterm-256color"}, sessions)
	must(err)
	dispatcher, err := hostserver.NewDispatcher(hostserver.DispatcherConfig{Sessions: sessions, SessionLauncher: launcher, Health: health.New("host", []string{"terminal.v1", "health.v1"}, nil), WorkspaceRoot: root, Random: rand.Reader})
	must(err)
	journal, err := operation.NewJournal(32)
	must(err)
	host, err := hostserver.New(hostserver.Config{Negotiator: protocol.Negotiator{Available: map[string]bool{"terminal.v1": true, "health.v1": true}}, Journal: journal, Authorizer: terminalOwner{}, Handler: dispatcher, MaxConcurrent: 4, HeartbeatInterval: time.Second, MutationDeadline: 5 * time.Second})
	must(err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = host.Shutdown(ctx)
		_ = sessions.Shutdown(ctx)
	})
	limiter, err := hostserver.NewConnectionLimiter(8)
	must(err)
	associations, err := hostserver.NewNativeAssociationManager(hostserver.NativeAssociationConfig{Server: host, Limiter: limiter, Authorizer: func(token string) (hostserver.Authorizer, error) {
		if token != hostToken {
			return nil, hostserver.ErrCredentialPolicy
		}
		return terminalOwner{}, nil
	}})
	must(err)
	return associations
}

// phoneAndMachine is a signed-in core, a machine with a real shell and the relay between them. Only the server is a
// fixture: it signs what a server signs. cut ends the terminal's link from the machine's side.
func phoneAndMachine(t *testing.T) (core *Core, platform *screenPlatform, cut func()) {
	t.Setenv("IN_TS_TEST", "true")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	signerPublic, signer, _ := ed25519.GenerateKey(rand.Reader)
	sign := func(typ string, value any) string {
		header, _ := json.Marshal(map[string]string{"alg": "EdDSA", "typ": typ, "kid": "key_1"})
		body, _ := json.Marshal(value)
		unsigned := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(body)
		return unsigned + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(signer, []byte(unsigned)))
	}
	encode := base64.RawURLEncoding.EncodeToString

	var routes sync.Map // path: func(*http.Request) any
	var base *apiPlatform
	core, base = apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		answer, ok := routes.Load(r.URL.Path)
		if !ok {
			t.Logf("the server has no %s %s", r.Method, r.URL.Path)
			refuse(w, http.StatusNotFound, "not_found")
			return
		}
		value := answer.(func(*http.Request) any)(r)
		if r.URL.Path != "/.well-known/jwks.json" {
			value = map[string]any{"data": value}
		}
		_ = json.NewEncoder(w).Encode(value)
	})
	platform = &screenPlatform{apiPlatform: base}
	core.platform = platform
	route := func(path string, answer func(*http.Request) any) { routes.Store(path, answer) }

	// The identities of the phone and the machine, under the account's key.
	issuer := core.issuer
	phoneKeys, err := core.store.FreshPeerIdentityKeys(issuer, "acct_me", "cli_1")
	must(err)
	machineRoot := shorttemp.Dir(t)
	machineStore := config.ProfileStore{Path: filepath.Join(machineRoot, "profiles.json"), Secrets: config.FileSecretStore{Dir: filepath.Join(machineRoot, "secrets")}}
	_, machineQUIC, _ := ed25519.GenerateKey(rand.Reader)
	rootPublic := phoneKeys.RootPrivate.Public().(ed25519.PublicKey)
	now := time.Now().UTC().Truncate(time.Second)
	certify := func(role endpointidentity.Role, id string, key ed25519.PrivateKey, serial uint64) (endpointidentity.Certificate, []byte, tls.Certificate) {
		certificate, err := endpointidentity.Sign(phoneKeys.RootPrivate, endpointidentity.Claims{AccountID: "acct_me", Role: role, EndpointID: id, QUICPublicKey: key.Public().(ed25519.PublicKey), Generation: 1, Serial: serial, IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(90 * 24 * time.Hour)})
		must(err)
		raw, err := certificate.MarshalBinary()
		must(err)
		leaf, err := endpointidentity.NewTLSCertificate(certificate, rootPublic, key, now, time.Hour)
		must(err)
		return certificate, raw, leaf
	}
	phoneCertificate, phoneRaw, _ := certify(endpointidentity.RoleCLI, "cli_1", phoneKeys.QUICPrivate, 1)
	machineCertificate, machineRaw, machineLeaf := certify(endpointidentity.RoleMachine, hostMachine, machineQUIC, 2)
	_, err = core.store.SavePeerCertificate(issuer, "cli_1", phoneRaw)
	must(err)
	fingerprint := sha256.Sum256(rootPublic)
	accountKey := api.E2EEKey{KeyID: "aek_" + hex.EncodeToString(fingerprint[:]), PublicKey: encode(rootPublic), Fingerprint: hex.EncodeToString(fingerprint[:]), Generation: 1}
	document := func(c endpointidentity.Certificate, raw []byte, role string) func(*http.Request) any {
		return func(*http.Request) any {
			return api.EndpointCertificateDocument{Version: 1, AccountID: "acct_me", KeyID: accountKey.KeyID, EndpointID: c.Claims.EndpointID, Role: role, Generation: 1, Serial: c.Claims.Serial, IssuedAt: c.Claims.IssuedAt.Format(time.RFC3339), ExpiresAt: c.Claims.ExpiresAt.Format(time.RFC3339), Certificate: encode(raw), CertificateFingerprint: c.Fingerprint()}
		}
	}
	route("/v1/endpoints/cli_1/certificates/1", document(phoneCertificate, phoneRaw, "cli"))
	route("/v1/endpoints/"+hostMachine+"/certificates/1", document(machineCertificate, machineRaw, "machine"))
	route("/v1/peer-keys", func(*http.Request) any {
		return api.PeerTransportKeySet{Version: 1, TrustedKeys: []api.E2EEKey{accountKey}}
	})
	route("/v1/e2ee/bootstrap", func(r *http.Request) any {
		var input api.E2EEBootstrapInput
		_ = json.NewDecoder(r.Body).Decode(&input)
		return api.E2EEBootstrapResult{KeyID: accountKey.KeyID, TrustedKeys: []api.E2EEKey{accountKey}, Certificate: input.Certificate}
	})
	route("/.well-known/jwks.json", func(*http.Request) any {
		return map[string]any{"keys": []any{map[string]string{"kty": "OKP", "crv": "Ed25519", "use": "sig", "alg": "EdDSA", "kid": "key_1", "x": encode(signerPublic)}}}
	})

	// The relay.
	relayPublic, relayPrivate, _ := ed25519.GenerateKey(rand.Reader)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "relay"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	relayDER, err := x509.CreateCertificate(rand.Reader, template, template, relayPublic, relayPrivate)
	must(err)
	relayLeaf, err := x509.ParseCertificate(relayDER)
	must(err)
	relayRoots := x509.NewCertPool()
	relayRoots.AddCert(relayLeaf)
	socket, err := net.ListenPacket("udp4", "127.0.0.1:0")
	must(err)
	relay, err := derpquic.NewServer(derpquic.Verifier{Issuer: issuer, NodeID: hostNode, NodeGeneration: 1, ProcessEpoch: hostEpoch, Keys: map[string]ed25519.PublicKey{"key_1": signerPublic}})
	must(err)
	relayCtx, stopRelay := context.WithCancel(context.Background())
	relayDone := make(chan struct{})
	go func() {
		defer close(relayDone)
		_ = relay.Serve(relayCtx, socket, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{relayDER}, PrivateKey: relayPrivate}}})
	}()
	t.Cleanup(func() { stopRelay(); _ = relay.Close(); _ = socket.Close(); <-relayDone; relay.Wait() })
	node := tailnet.RegionalNode{NodeID: hostNode, NodeGeneration: 1, ProcessEpoch: hostEpoch, Region: "test", FailureDomain: "local", Roles: []string{"relay"}, Transports: []string{"derp_quic"}, EndpointHost: "127.0.0.1", EndpointQUICPort: uint16(socket.LocalAddr().(*net.UDPAddr).Port), State: "ready", ObservedAt: now.Unix(), ExpiresAt: now.Unix() + 90, CapacityObservedAt: now.Unix()}

	// What the server signs for each side: who may reach whom, and through which relay.
	capability := peerconsumer.NetworkCapability("terminal")
	signed := func(self, peer tailnet.NetworkBinding, direction string) api.PeerNetworkConfigurationResult {
		scope := tailnet.NetworkScope{ResourceKind: "machine_access", ResourceID: hostAccess, ResourceGeneration: 1, Capability: capability, Direction: direction, Port: tailnet.NetworkPort, ExpiresAt: now.Unix() + 300}
		configuration := tailnet.NetworkConfiguration{Version: 1, Issuer: issuer, Audience: "paperboat-network", IssuedAt: now.Unix(), ExpiresAt: now.Unix() + 300, Generation: 1, Self: self, Peers: []tailnet.NetworkPeer{{Identity: peer, Scopes: []tailnet.NetworkScope{scope}}}}
		candidates := tailnet.RegionalCandidates{Schema: "paperboat.regional-candidates.v1", Issuer: issuer, Audience: "paperboat-regional-candidates", AccountID: "acct_me", EndpointID: self.EndpointID, AuthorizationGeneration: 1, Generation: 1, IssuedAt: now.Unix(), ExpiresAt: now.Unix() + 60, Nodes: []tailnet.RegionalNode{node}}
		grant := peernetwork.RelayGrant{Version: 1, Issuer: issuer, Audience: "paperboat-relay", IssuedAt: now.Unix(), ExpiresAt: now.Unix() + 60, Generation: 1, AccountID: "acct_me", EndpointID: self.EndpointID, WireGuardPublicKey: self.WireGuardPublicKey, DiscoPublicKey: self.DiscoPublicKey, CertificateFingerprint: self.QUICCertificateFingerprint, QUICPublicKey: self.QUICPublicKey, NodeID: hostNode, NodeGeneration: 1, ProcessEpoch: hostEpoch,
			Memberships: []derpquic.Scope{{ResourceKind: scope.ResourceKind, ResourceID: scope.ResourceID, ResourceGeneration: 1, Capability: capability, Direction: direction, Port: scope.Port, ExpiresAt: scope.ExpiresAt}}}
		return api.PeerNetworkConfigurationResult{Configuration: sign("paperboat-network-config+jwt", configuration), CandidateSet: sign("paperboat-regional-candidates+jwt", candidates), RelayGrants: []string{sign("paperboat-relay-grant+jwt", grant)}}
	}

	// The machine.
	machineBinding := tailnet.NetworkBinding{AccountID: "acct_me", EndpointID: hostMachine, Role: "machine", MachineID: hostMachine, EndpointGeneration: 1, MachineGeneration: 1, QUICCertificateFingerprint: machineCertificate.Fingerprint(), QUICPublicKey: encode(machineCertificate.Claims.QUICPublicKey), VirtualAddress: "fd7a:115c:a1e0::92"}
	machineAuthority, err := tailnet.NewAuthority(tailnet.AuthorityOptions{Store: machineStore, Issuer: issuer, Self: machineBinding, Keys: oneKey{signerPublic}})
	must(err)
	t.Cleanup(func() { _ = machineAuthority.Close() })
	machineBinding.WireGuardPublicKey, machineBinding.KeyGeneration, err = machineAuthority.PrepareKey(false)
	must(err)
	machineBinding.KeyGeneration++
	machineBinding.DiscoPublicKey, err = machineAuthority.DiscoveryPublicKey()
	must(err)
	associations := terminalHost(t)
	var attached atomic.Pointer[net.Conn]
	streams, err := nativesession.New(nativesession.Config{
		Authorize: func(_ context.Context, header streamauth.Header) (string, error) {
			if header.Consumer != "terminal" || header.Credential != hostToken {
				return "", hostserver.ErrCredentialPolicy
			}
			return hostAccess, nil
		},
		ServeStream: func(_ context.Context, _ streamauth.Header, stream net.Conn) error {
			attached.Store(&stream)
			return associations.Serve(stream)
		},
		ServeTransfer: func(_ context.Context, stream net.Conn) error { return stream.Close() },
	})
	must(err)
	// It listens once its document names a peer.
	listen := sync.OnceValue(func() error {
		regions, err := machineAuthority.ConfigureRegionalRelays(&tls.Config{MinVersion: tls.VersionTLS13, RootCAs: relayRoots, Certificates: []tls.Certificate{machineLeaf}})
		if err != nil {
			return err
		}
		owner, err := native.NewOwner(native.Config{Authority: machineAuthority, TLS: &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, NextProtos: []string{peerquic.ALPN}, Certificates: []tls.Certificate{machineLeaf}}}) //nolint:gosec // the peer's identity is checked by its account certificate
		if err != nil {
			return err
		}
		if _, err := machineAuthority.Listen(regions[0]); err != nil {
			return errors.Join(err, owner.Close())
		}
		ctx, stop := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); _ = owner.Listen(ctx, regions[0], streams.Serve) }()
		t.Cleanup(func() { stop(); _ = owner.Close(); <-done; streams.Wait() })
		return nil
	})

	// The phone's registration completes both sides' documents.
	var mu sync.Mutex
	var phoneNetwork api.PeerNetworkConfigurationResult
	route("/v1/peer-network/register", func(r *http.Request) any {
		var request api.PeerNetworkRegistration
		_ = json.NewDecoder(r.Body).Decode(&request)
		phone := tailnet.NetworkBinding{AccountID: "acct_me", EndpointID: "cli_1", Role: "cli", EndpointGeneration: 1, KeyGeneration: request.ExpectedKeyGeneration + 1, WireGuardPublicKey: request.WireGuardPublicKey, DiscoPublicKey: request.DiscoPublicKey, QUICCertificateFingerprint: request.QUICCertificateFingerprint, QUICPublicKey: encode(phoneCertificate.Claims.QUICPublicKey), VirtualAddress: "fd7a:115c:a1e0::91"}
		mu.Lock()
		defer mu.Unlock()
		phoneNetwork = signed(phone, machineBinding, "dial")
		machine := signed(machineBinding, phone, "accept")
		if err := machineAuthority.Apply(context.Background(), machine.Configuration); err != nil {
			t.Errorf("machine configuration: %v", err)
		}
		if err := machineAuthority.ApplyRegionalCandidates(context.Background(), machine.CandidateSet); err != nil {
			t.Errorf("machine candidates: %v", err)
		}
		if err := machineAuthority.ApplyRelayGrants(context.Background(), machine.RelayGrants); err != nil {
			t.Errorf("machine relay grants: %v", err)
		}
		if err := listen(); err != nil {
			t.Errorf("machine listener: %v", err)
		}
		return api.PeerNetworkRegistrationResult{KeyGeneration: phone.KeyGeneration, VirtualAddress: phone.VirtualAddress}
	})
	route("/v1/peer-network/config", func(*http.Request) any {
		mu.Lock()
		defer mu.Unlock()
		return phoneNetwork
	})

	route("/v1/machines/"+hostMachine, func(*http.Request) any {
		return api.UserMachine{ID: hostMachine, Alias: "host", State: "online", Online: true, InstallationGeneration: 1}
	})
	route("/v1/machines/"+hostMachine+"/terminal-sessions", func(*http.Request) any {
		return api.TerminalSession{ID: hostTerminal, Name: "one", State: "running"}
	})
	route("/v1/machines/"+hostMachine+"/connection-descriptor", func(*http.Request) any {
		expires := time.Now().Add(time.Minute)
		return api.ConnectionDescriptor{Schema: api.ConnectionSchemaV1, Issuer: issuer, MachineGeneration: 1, Connectable: true, ExpiresAt: expires,
			Environment: api.Environment{ID: "env_1", Kind: terminalprotocol.EnvironmentMachine, ResourceID: hostMachine, Alias: "host", State: "online", Root: "/"},
			Terminal: &api.Terminal{Protocol: terminalprotocol.TerminalSubprotocol, SessionID: hostTerminal,
				Auth: api.AuthMaterial{Method: "bearer", Token: hostToken, ExpiresAt: expires, Scopes: []string{"terminal:operate"}, AccessSessionID: hostAccess}}}
	})

	peer, err := tunnel.NewPeerTerminalTunnel(tunnel.PeerTerminalConfig{Issuer: issuer, Store: core.store, Auth: core.session.source, TLS: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: relayRoots}, HTTPClient: core.http, Background: core.background.Load})
	must(err)
	core.session.tunnel = peer
	register, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	must(peer.RegisterNetwork(register))
	return core, platform, func() { _ = (*attached.Load()).Close() }
}

// A terminal opened on the phone stays attached once the phone said that it is on screen, which it does on every link,
// and takes its keys and its size, also on the link that the app makes by itself after a loss.
func TestPhoneTerminalStaysAttachedOnceOnScreen(t *testing.T) {
	core, platform, cut := phoneAndMachine(t)
	losses := make(chan errorreport.Fault, 16)
	defer errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) {
		if f.Code == "terminal_session_failed" && slices.Contains(f.ErrorChain, "foreground") {
			losses <- f
		}
	})()
	recorded := func(reasons ...string) {
		t.Helper()
		select {
		case loss := <-losses:
			if !slices.Contains(reasons, loss.ErrorType) || slices.Contains(loss.ErrorChain, "path_unknown") {
				t.Fatalf("recorded %s %v, want %v with its path", loss.ErrorType, loss.ErrorChain, reasons)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no record of the lost link, want %v", reasons)
		}
	}
	defer core.Close() // before the machine and the relay go
	handle := call(t, core, "terminal.open", `{"machineId":"`+hostMachine+`"}`)["handle"].(string)
	if err := core.TerminalVisible(handle, true); err != nil {
		t.Fatal(err)
	}
	attached := func() {
		t.Helper()
		waitEvent(t, &platform.eventPlatform, func(event map[string]any) bool {
			t.Logf("the app is told %v", event)
			return event["state"] == "attached"
		})
	}
	attached()
	platform.waitShows(t, " ") // the shell's prompt
	drops := 0
	for quiet := time.After(4 * time.Second); ; {
		select {
		case event := <-platform.events:
			if event["state"] == "reconnecting" {
				drops++
			}
			continue
		case <-quiet:
		}
		break
	}
	if drops > 0 {
		t.Fatalf("the terminal dropped %d times in 4 seconds", drops)
	}
	takes := func(columns int, size string) {
		t.Helper()
		if err := core.TerminalResize(handle, columns, 33); err != nil {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond) // keys and size are not ordered with each other
		if err := core.TerminalWrite(handle, []byte("stty size\n")); err != nil {
			t.Fatal(err)
		}
		platform.waitShows(t, size)
	}
	takes(143, "33 143")
	// The app reattaches by itself: the new link takes them too.
	reattaches := func() {
		t.Helper()
		waitEvent(t, &platform.eventPlatform, func(event map[string]any) bool { return event["state"] == "reconnecting" })
		attached()
	}
	cut()
	reattaches()
	recorded("ended_by_peer", "goodbye")
	takes(167, "33 167")
	core.TerminalReconnectAll()
	reattaches()
	recorded("network_changed")
	call(t, core, "terminal.reconnect", `{"handle":"`+handle+`"}`)
	reattaches()
	recorded("asked")
}
