package derpquic

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
	"tailscale.com/types/key"
)

// A team member's CLI and the shared host (another account) name each other with standing machine_access scopes the
// server stamps with the grant expiry (F5-10). The relay pairs them on the reciprocal memberships, with no
// machine_network scope; a different generation or capability pairs nothing, so a revoked share (generation bump) stops
// pairing on the next grant.
func TestTeamMachineAccessMembershipsPairAcrossAccounts(t *testing.T) {
	now := time.Now()
	later := now.Add(time.Minute).Unix()
	member, host := KeyString(key.NewNode().Public()), KeyString(key.NewNode().Public())
	grant := func(account, endpoint, self string, scopes ...Scope) Grant {
		return Grant{RelayGrant: peernetwork.RelayGrant{AccountID: account, EndpointID: endpoint, WireGuardPublicKey: self, ExpiresAt: later, Memberships: scopes}}.withIndex()
	}
	at := func(capability, direction string, generation uint64) Scope {
		s := scope("machine_access", "host_endpoint", capability, direction, later)
		s.ResourceGeneration = generation
		return s
	}
	h := grant("owner", "host_endpoint", host, at("exec", "accept", 7), at("managed_ssh", "accept", 7))
	if m := grant("member", "member_cli", member, at("exec", "dial", 7), at("managed_ssh", "dial", 7)); !allowedAdmitted(m, h) || !allowedAdmitted(h, m) || controlAdmitted(m, h) {
		t.Fatal("the member and the shared host are not paired for data, or are paired for relay control")
	}
	if m := grant("member", "member_cli", member, at("exec", "dial", 8)); allowedAdmitted(m, h) {
		t.Fatal("a scope of another generation paired the member with the host")
	}
	if m := grant("member", "member_cli", member, at("terminal", "dial", 7)); allowedAdmitted(m, h) {
		t.Fatal("a capability the host does not accept paired the member with the host")
	}
}

// The pair the server mints for a team member and the shared host (F5-10) forwards packets on a live relay: data both
// ways and relay control (the pair is data-authorized, so control passes although the accounts differ); a host that
// accepts other capabilities than the member dials gets nothing.
func TestTeamMemberAndSharedHostForwardThroughTheRelay(t *testing.T) {
	f := newFixture(t)
	_, address, _ := f.start("127.0.0.1:0")
	km, kh := key.NewNode().Public(), key.NewNode().Public()
	cm, ch := certificate(t), certificate(t)
	gm, gh := f.grant(km, cm, "member_cli"), f.grant(kh, ch, "shared_host")
	gh.AccountID = "host_owner"
	team := func(direction string, capabilities ...string) []Scope {
		var out []Scope
		for _, c := range capabilities {
			out = append(out, Scope{ResourceKind: "machine_access", ResourceID: "host_endpoint", ResourceGeneration: 7, Capability: c, Direction: direction, Port: 443, ExpiresAt: gm.ExpiresAt})
		}
		return out
	}
	gm.Memberships = team("dial", "exec", "managed_ssh")
	gh.Memberships = team("accept", "exec", "managed_ssh")
	m, h := f.client(address, cm, gm), f.client(address, ch, gh)
	connect(t, m)
	connect(t, h)
	request, reply := []byte("ssh to the shared host"), []byte("host answers the member")
	if err := m.Send(kh, request); err != nil {
		t.Fatal(err)
	}
	receive(t, h, km, request)
	if err := h.Send(km, reply); err != nil {
		t.Fatal(err)
	}
	receive(t, m, kh, reply)
	if err := m.SendControl(kh, []byte("relay control")); err != nil {
		t.Fatal(err)
	}
	receive(t, h, km, []byte("relay control"))

	other := f.grant(kh, ch, "shared_host_terminal_only")
	other.AccountID = "host_owner"
	other.Memberships = team("accept", "terminal")
	if allowedAdmitted(gm.withIndex(), other.withIndex()) {
		t.Fatal("a host accepting only terminal was paired with a member dialing exec and managed_ssh")
	}
}

// A team's saved policy moves the generation of its members' rights, and the shared host has its new grant before the
// member: the relay refuses the pair and tells the member, and only the member, that its grant is outdated. It did not, and
// a member's open terminal hung until something else made the member's computer ask (16 to 21 s). Whose right is gone, or
// was never there, is told nothing.
func TestTheRelayTellsWhoseGrantIsOutdated(t *testing.T) {
	right := func(direction string, generation uint64) []Scope {
		return []Scope{{ResourceKind: "machine_access", ResourceID: "host_endpoint", ResourceGeneration: generation, Capability: "exec", Direction: direction, Port: 443}}
	}
	for _, c := range []struct {
		name         string
		member, host []Scope
		told         [2]bool // the member, the host
	}{
		{"the member is behind", right("dial", 7), right("accept", 8), [2]bool{true, false}},
		{"the host is behind", right("dial", 8), right("accept", 7), [2]bool{false, true}},
		{"both are current", right("dial", 8), right("accept", 8), [2]bool{false, false}},
		{"both dial", right("dial", 7), right("dial", 8), [2]bool{false, false}},
	} {
		for _, carrier := range []string{"quic", "wss", "mesh"} {
			t.Run(c.name+" "+carrier, func(t *testing.T) {
				f := newFixture(t)
				fh, hostAddress := f, ""
				var s *Server
				var address string
				if carrier == "mesh" {
					a, b := meshPair(t, true)
					f, fh, address, hostAddress = a.f, b.f, a.addr, b.addr
				} else {
					s, address, _ = f.start("127.0.0.1:0")
					hostAddress = address
				}
				km, kh := key.NewNode().Public(), key.NewNode().Public()
				cm, ch := certificate(t), certificate(t)
				gm, gh := f.grant(km, cm, "member_cli"), fh.grant(kh, ch, "shared_host")
				gh.AccountID = "host_owner"
				gm.Memberships, gh.Memberships = c.member, c.host
				gm.Memberships[0].ExpiresAt, gh.Memberships[0].ExpiresAt = gm.ExpiresAt, gh.ExpiresAt
				var told [2]atomic.Bool
				h := fh.client(hostAddress, ch, gh)
				h.config.Outdated = func(uint64) { told[1].Store(true) }
				connect(t, h)
				var m Carrier
				if carrier == "wss" {
					w, _ := f.wss(s, cm, gm, nil)
					w.config.Outdated = func(uint64) { told[0].Store(true) }
					connectWSS(t, w)
					m = w
				} else {
					q := f.client(address, cm, gm)
					q.config.Outdated = func(uint64) { told[0].Store(true) }
					connect(t, q)
					m = q
				}
				packet := []byte("both sides keep sending")
				send := func() {
					_ = m.Send(kh, packet)
					_ = h.Send(km, packet)
				}
				if c.told != [2]bool{} {
					eventually(t, func() bool { send(); return told[0].Load() || told[1].Load() })
				}
				for end := time.Now().Add(3 * outdatedEvery); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
					send()
				}
				if got := [2]bool{told[0].Load(), told[1].Load()}; got != c.told {
					t.Fatalf("told the member and the host %v, want %v", got, c.told)
				}
			})
		}
	}
}
