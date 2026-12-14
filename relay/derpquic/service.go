package derpquic

import (
	"context"
	"reflect"
	"time"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=authorized-pair-control-service
	"tailscale.com/types/key"
)

// ControlHandler consumes upstream discovery control for the registered local
// service. It must honor cancellation and must not retain request payloads.
type ControlHandler func(context.Context, ControlRequest) ([]byte, error)
type localService struct {
	identity ServiceDescriptor
	key      key.NodePublic
	handle   ControlHandler
}
type controlLease struct{ pair *PairLease }

type ControlRequest struct {
	authorization *controlLease
	server        *Server
	source        *peerConn
	Payload       []byte
}

func (s *Server) SetControlService(identity ServiceDescriptor, handler ControlHandler) error {
	if !identity.Valid() || handler == nil {
		return ErrAdmission
	}
	k, _ := ParseKey(identity.WireGuardPublicKey)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener != nil || s.service != nil {
		return ErrProtocol
	}
	s.service = &localService{identity, k, handler}
	return nil
}
func (s *Server) serviceAllowedLocked(p *peerConn) bool {
	return s.service != nil && p != nil && s.registeredLocked(p) && p.grant.PeerRelay != nil && *p.grant.PeerRelay == s.service.identity && (!s.draining || time.Now().Before(s.deadline))
}
func (r ControlRequest) SourceDisco() (key.DiscoPublic, error) {
	r.server.mu.Lock()
	defer r.server.mu.Unlock()
	if !r.server.serviceAllowedLocked(r.source) {
		return key.DiscoPublic{}, ErrAdmission
	}
	if r.source.namespace != ([32]byte{}) {
		return r.source.generationDisco, nil
	}
	return ParseDiscoKey(r.source.grant.DiscoPublicKey)
}
func (r ControlRequest) AuthorizePair(a, b key.DiscoPublic) (*PairLease, error) {
	s := r.server
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining {
		return nil, ErrOverload
	}
	if a.IsZero() || b.IsZero() || a == b || !s.serviceAllowedLocked(r.source) {
		return nil, ErrAdmission
	}
	first, second, ok := s.pairConnsLocked(r.source, DiscoKeyString(a), DiscoKeyString(b))
	if !ok || first == nil || second == nil || r.source != first && r.source != second {
		return nil, ErrAdmission
	}
	lease := &PairLease{server: s, a: first, b: second, disco: [2]key.DiscoPublic{discoForGrant(first.grant), discoForGrant(second.grant)}, account: first.grant.AccountID, fences: [2]*grantFence{s.fences[grantID(first.grant)], s.fences[grantID(second.grant)]}}
	if _, ok := lease.validLocked(); !ok {
		return nil, ErrAdmission
	}
	r.authorization.pair = lease
	return lease, nil
}

// PairLease retains verified pair authority across DERP reconnects. Control
// replies additionally require the original authenticated connection owners.
// Renewal can extend its deadline only through fresh verified compatible grants.
type PairLease struct {
	server  *Server
	a, b    *peerConn
	disco   [2]key.DiscoPublic
	account string
	fences  [2]*grantFence
}

func (l *PairLease) AccountID() string { return l.account }
func (l *PairLease) validLocked() (time.Time, bool) {
	s := l.server
	if !s.serviceAllowedLocked(l.a) || !s.serviceAllowedLocked(l.b) || !s.authorizedLocked(l.a, l.b, time.Now()) || l.a.grant.DiscoPublicKey != DiscoKeyString(l.disco[0]) || l.b.grant.DiscoPublicKey != DiscoKeyString(l.disco[1]) {
		return time.Time{}, false
	}
	return l.capabilityValidLocked()
}
func (l *PairLease) capabilityValidLocked() (time.Time, bool) {
	s := l.server
	now := time.Now()
	if s.service == nil || s.draining && !now.Before(s.deadline) {
		return time.Time{}, false
	}
	for _, f := range l.fences {
		if f == nil || s.fences[grantID(f.Grant)] != f || f.PeerRelay == nil || *f.PeerRelay != s.service.identity {
			return time.Time{}, false
		}
	}
	a, b := l.fences[0].Grant, l.fences[1].Grant
	if !allowed(a, b, now) || a.DiscoPublicKey != DiscoKeyString(l.disco[0]) || b.DiscoPublicKey != DiscoKeyString(l.disco[1]) {
		return time.Time{}, false
	}
	expires := time.Unix(allowedPairExpiry(a, b, now), 0)
	if s.draining && s.deadline.Before(expires) {
		expires = s.deadline
	}
	return expires, true
}

func (l *PairLease) Valid() (time.Time, bool) {
	l.server.mu.Lock()
	defer l.server.mu.Unlock()
	return l.capabilityValidLocked()
}

// tryControlService returns true only when the packet addressed our local service.
func (s *Server) tryControlService(p *peerConn, msg packet) bool {
	s.mu.Lock()
	service := s.service
	if service == nil || msg.peer != service.key {
		s.mu.Unlock()
		return false
	}
	valid := s.serviceAllowedLocked(p)
	s.mu.Unlock()
	if !valid {
		s.drop(DroppedService)
		return true
	}
	ctx, cancel := context.WithTimeout(p.context(), 5*time.Second)
	authorization := new(controlLease)
	reply, err := service.handle(ctx, ControlRequest{server: s, source: p, Payload: msg.data, authorization: authorization})
	cancel()
	if err != nil || len(reply) == 0 || len(reply) > MaxPacket {
		s.drop(DroppedService)
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	lease := authorization.pair
	validPair := false
	if lease != nil {
		_, validPair = lease.validLocked()
	}
	if !s.serviceAllowedLocked(p) || !validPair {
		s.drop(DroppedService)
		return true
	}
	s.noteSendLocked(p) // an admitted control exchange is the connection writing, like a routed packet (dupset.go)
	if !p.out.push(queued{packet: packet{peer: service.key, data: reply, control: true}, source: p, service: true, lease: lease}) {
		s.drop(DroppedQueueFull)
	}
	return true
}

// A fence is retained only while its signed authority is continuously compatible.
// Revoke and incompatible renewals replace the record, permanently fencing old leases.
// A high-water mark must outlive every older signed grant, even when its own
// grant expires sooner. Retention never extends that grant's authority.
type grantFence struct {
	Grant
	retainUntil int64
}

func newGrantFence(g Grant, now time.Time) *grantFence {
	return &grantFence{Grant: g, retainUntil: now.Add(MaxGrantLifetime + MaxClockSkew).Unix()}
}

func grantID(g Grant) string { return g.AccountID + "\x00" + g.EndpointID }
func sameGrantAuthority(a, b Grant) bool {
	now := time.Now().Unix()
	normalize := func(g Grant) Grant {
		g.IssuedAt = 0
		g.ExpiresAt = 0
		g.Generation = 0
		g.signedHash = [32]byte{}
		g.index = nil // derived from the memberships compared below
		// Memberships are re-stamped with each grant's expiry: a renewal of the same ones is the same authority, so
		// it keeps the fence and its pairs instead of closing them every renewal.
		memberships := make([]Scope, 0, len(g.Memberships))
		for _, m := range g.Memberships {
			if m.ExpiresAt > now {
				m.ExpiresAt = 0
				memberships = append(memberships, m)
			}
		}
		g.Memberships = memberships
		return g
	}
	return reflect.DeepEqual(normalize(a), normalize(b))
}

func discoForGrant(g Grant) key.DiscoPublic { d, _ := ParseDiscoKey(g.DiscoPublicKey); return d }

// pairConnsLocked finds the connections in source's namespace whose disco keys are ak and bk. Two endpoints with one
// disco key refuse the pair (ok false); the connections of one route (an update's two workers, dupset.go) share theirs
// and count as one: source itself, else the route's active connection.
func (s *Server) pairConnsLocked(source *peerConn, ak, bk string) (first, second *peerConn, ok bool) {
	pick := func(slot **peerConn, p *peerConn) bool {
		if *slot == nil {
			*slot = p
			return true
		}
		route := routeKey(p.key, p.namespace)
		if routeKey((*slot).key, (*slot).namespace) != route {
			return false
		}
		if p == source || *slot != source && s.peers[route] == p {
			*slot = p
		}
		return true
	}
	for _, p := range s.registeredConnsLocked() {
		if p.namespace != source.namespace {
			continue
		}
		disco := p.grant.DiscoPublicKey
		if p.namespace != ([32]byte{}) {
			disco = DiscoKeyString(p.generationDisco)
		}
		if disco == ak && !pick(&first, p) || disco == bk && !pick(&second, p) {
			return nil, nil, false
		}
	}
	return first, second, true
}
