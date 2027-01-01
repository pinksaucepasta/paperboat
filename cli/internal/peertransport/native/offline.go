package native

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/shared/maintenance"
	"github.com/pinksaucepasta/paperboat/shared/peerconsumer"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// OfflineAdmission is one request to start a session without Paperboat (F21-11): the peer is the
// one the native session proved, Allowed is the host's signed scope decision for it.
type OfflineAdmission struct {
	Peer       tailnet.NetworkBinding
	Header     streamauth.Header
	Capability string
	Allowed    bool
}

// ErrOfflineRefused is returned to the host's own observers; the client sees a closed stream.
var ErrOfflineRefused = errors.New("offline session refused; it needs Paperboat online")

// OfflineConn is an admitted offline stream. The host application authorizes its requests from
// OfflinePeer instead of a server-signed credential.
type OfflineConn struct {
	net.Conn
	peer   tailnet.NetworkBinding
	header streamauth.Header
}

// OfflinePeer names the account and endpoint the signed scope admitted and the one session the
// stream was opened for.
func (c *OfflineConn) OfflinePeer() (accountID, endpointID, consumer, operationID string, deadline time.Time) {
	return c.peer.AccountID, c.peer.EndpointID, c.header.Consumer, c.header.OperationID, time.Unix(c.header.DeadlineUnix, 0)
}

// OfflineWorkspace is the team the client asked the launch's ENV layers from; empty means the machine's own.
func (c *OfflineConn) OfflineWorkspace() string { return c.header.Workspace }

// NetConn is the metered stream under the wrapper (bandwidth.MarkDenied finds the stream's flow through it).
func (c *OfflineConn) NetConn() net.Conn { return c.Conn }

// CloseWrite keeps half-close working through the wrapper.
func (c *OfflineConn) CloseWrite() error {
	if closer, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return closer.CloseWrite()
	}
	return nil
}

// acceptOffline decides an offline header with the same scope check as an online one, with the
// host itself as the resource: Allows(peer, self, capability, "accept"). The host's admitOffline
// records the decision first (audit fails closed) and may refuse, e.g. when its backlog is full.
// A refusal also returns its flow-log reason.
func (s *Session) acceptOffline(ctx context.Context, connection net.Conn, header streamauth.Header, capability string) (net.Conn, string, error) {
	if s.owner.admitOffline == nil {
		return nil, DenyUnavailable, ErrOfflineRefused
	}
	self, err := s.owner.authority.Self()
	if err != nil {
		return nil, DenyUnavailable, errors.Join(tailnet.ErrAdmission, err)
	}
	if s.owner.maintenance != nil {
		if err := s.owner.maintenance(ctx); err != nil {
			if header.Consumer == "ssh" && ctx.Err() == nil {
				_ = streamauth.WriteSSHRefusal(connection, maintenance.Code)
			}
			return nil, DenyUnavailable, errors.Join(ErrOfflineRefused, err)
		}
	}
	if header.Consumer == peerconsumer.PrivateTCP {
		return s.acceptOfflineExit(connection, header, self)
	}
	allowed := s.owner.authority.Allows(s.peerID, self.MachineID, capability, "accept")
	if !allowed && s.owner.refreshAuthority != nil {
		// A CLI endpoint that signed in after this host's last signed document is not in it yet (SSH to a team machine
		// makes no control-plane request, so nothing else delivers it): one on-demand refresh before refusing, as
		// authorizeIncoming does. A failed refresh leaves the refusal, the same as an unreachable control plane.
		if s.owner.refreshAuthority(ctx) == nil {
			allowed = s.owner.authority.Allows(s.peerID, self.MachineID, capability, "accept")
		}
	}
	if !allowed && header.Consumer == "ssh" {
		_ = streamauth.WriteSSHRefusal(connection, "no_access") // managedssh.RefusedNoAccess: pb says so, not OpenSSH
	}
	if err := s.owner.admitOffline(ctx, OfflineAdmission{Peer: s.binding, Header: header, Capability: capability, Allowed: allowed}); err != nil {
		reason := DenyUnavailable
		if !allowed {
			reason = DenyScope
		}
		return nil, reason, errors.Join(ErrOfflineRefused, err)
	}
	if !allowed {
		return nil, DenyScope, tailnet.ErrAdmission
	}
	scoped, err := s.bindScope(newLimitedConn(connection, header.MaximumBytes), self.MachineID, capability, "accept", time.Unix(header.DeadlineUnix, 0))
	if err != nil {
		return nil, DenyScope, err
	}
	return &OfflineConn{Conn: s.MeterIncoming(scoped, header, self.MachineID, false), peer: s.binding, header: header}, "", nil
}

// acceptOfflineExit takes a stream to one more destination of an exit node in use. Here the binding only has to name the
// peer this session proved, and this machine; whether that access still stands is the private validator's to say, before
// anything is dialed and for as long as the stream runs. Every other private target needs Paperboat.
func (s *Session) acceptOfflineExit(connection net.Conn, header streamauth.Header, self tailnet.NetworkBinding) (net.Conn, string, error) {
	binding, err := nativeprivate.Decode([]byte(header.Target), serverclock.Now().UTC())
	if err != nil {
		return nil, DenyHeaderInvalid, errors.Join(tailnet.ErrAdmission, err)
	}
	if binding.ResourceKind != nativeprivate.KindExit || binding.OwnerEndpointID != self.MachineID || binding.UserID != s.binding.AccountID || binding.CLIClientSessionID != s.binding.EndpointID {
		return nil, DenyScope, tailnet.ErrAdmission
	}
	return &OfflineConn{Conn: s.MeterIncoming(newLimitedConn(connection, header.MaximumBytes), header, binding.AccessSessionID, false), peer: s.binding, header: header}, "", nil
}

// OpenOffline asks the host to start a session from its own signed scopes. The client holds no
// scope for it; the host decides, and refuses by closing the stream.
func (s *Session) OpenOffline(ctx context.Context, header streamauth.Header) (net.Conn, error) {
	if !header.Offline {
		return nil, streamauth.ErrInvalid
	}
	encoded, err := header.MarshalBinary()
	if err != nil {
		return nil, err
	}
	connection, err := s.Open(ctx)
	if err != nil {
		return nil, err
	}
	if err := writeHeader(connection, encoded); err != nil {
		_ = connection.Close()
		return nil, err
	}
	if stream, ok := connection.(*streamConn); ok && s.base != nil {
		// Nothing answers this stream before the application does, so it only moves later callers off a silent association.
		watch, cancel := context.WithTimeout(s.owner.ctx, offlineWatch)
		go func() { defer cancel(); s.replaceWhenSilent(watch, stream.received, func() {}) }()
	}
	return newLimitedConn(connection, header.MaximumBytes), nil
}
