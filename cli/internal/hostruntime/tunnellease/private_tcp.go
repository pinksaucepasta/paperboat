package tunnellease

import (
	"context"
	"errors"
	"io"

	"github.com/pinksaucepasta/paperboat/cli/internal/privatetunnelproxy"
)

var (
	ErrPrivateTCPClientInvalid     = errors.New("invalid private temporary tunnel TCP client")
	ErrPrivateTCPClientUnavailable = errors.New("private temporary tunnel TCP carrier unavailable")
)

// AuthorizedPrivateTCPStreamSource opens one already-authorized, ephemeral
// carrier stream. The source owns control-plane grant acquisition and current
// route/session fencing. This package never receives or stores the grant.
type AuthorizedPrivateTCPStreamSource func(context.Context) (io.ReadWriteCloser, error)

// PrivateTCPProxyConfig describes a literal-loopback client for one private
// tunnel target. The listener is always created by privatetunnelproxy on
// 127.0.0.1. TargetPort is sent through the bounded private-tunnel preface;
// no origin address or credential is sent to the carrier source.
type PrivateTCPProxyConfig struct {
	ListenPort         uint16
	TargetPort         uint16
	MaximumConnections int
	OpenStream         AuthorizedPrivateTCPStreamSource
}

// PrivateTCPAccessRequest is the narrow hostd API seam used by the future
// `pb access tunnel` command. RouteID is server-owned safe metadata. The
// caller cannot supply an origin address, carrier identity, or credential.
type PrivateTCPAccessRequest struct {
	RouteID            string
	ListenPort         uint16
	ListenAddress      string
	MaximumConnections int
}

// StartPrivateTCPAccess creates the access-only listener from the stable
// runtime source. Every accepted local connection performs fresh discovery,
// grant issuance, and exact private_access_tcp carrier authorization.
func (r *MachineLeaseRuntime) StartPrivateTCPAccess(ctx context.Context, request PrivateTCPAccessRequest) (*privatetunnelproxy.Proxy, error) {
	if r == nil || ctx == nil || request.RouteID == "" {
		return nil, ErrPrivateTCPClientInvalid
	}
	r.mu.Lock()
	if r.closed || r.private == nil {
		r.mu.Unlock()
		return nil, ErrMachineLeaseRuntimeClosed
	}
	source := r.private
	r.mu.Unlock()
	return privatetunnelproxy.Start(ctx, privatetunnelproxy.Config{
		ListenPort: request.ListenPort, ListenAddress: request.ListenAddress, MaximumConnections: request.MaximumConnections,
		Dial: func(openContext context.Context) (io.ReadWriteCloser, error) {
			stream, err := source.OpenPrivateTCP(openContext, request.RouteID)
			if err != nil {
				return nil, errors.Join(ErrPrivateTCPClientUnavailable, err)
			}
			return stream, nil
		},
	})
}
