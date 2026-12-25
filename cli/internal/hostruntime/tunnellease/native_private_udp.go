package tunnellease

import (
	"context"
	"errors"
	"sync"

	"github.com/pinksaucepasta/paperboat/shared/udpflow"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/udplink"
)

var errNoPrivateDatagrams = errors.New("the connection to the machine carries no UDP packets")

// OpenMachinePackets is DialMachine for a UDP port: the same grant, naming udp, and a channel for its packets.
func (a *NativePrivateTCPAccess) OpenMachinePackets(ctx context.Context, machineID string, port int, handler udpflow.Handler) (udplink.Packets, error) {
	operation, grant, err := a.machineGrant(ctx, machineID, port, "udp")
	if err != nil {
		return nil, err
	}
	return a.openPackets(ctx, operation, grant, handler)
}

// OpenLANPackets is DialLAN for a UDP target.
func (a *NativePrivateTCPAccess) OpenLANPackets(ctx context.Context, target lanroute.Target, handler udpflow.Handler) (udplink.Packets, error) {
	operation, grant, err := a.lanGrant(ctx, target, "udp")
	if err != nil {
		return nil, err
	}
	packets, err := a.openPackets(ctx, operation, grant, handler)
	if err != nil {
		return nil, lanDialError(err)
	}
	return packets, nil
}

type privatePackets struct {
	*udpflow.Channel
	stream *nativePrivateTCPConnection
	once   sync.Once
	err    error
}

// Path is how the machine is reached, as a private TCP connection reports it.
func (p *privatePackets) Path() string { return p.stream.Path() }

func (p *privatePackets) Close() error {
	p.once.Do(func() { p.err = errors.Join(p.Channel.Close(), p.stream.Close()) })
	return p.err
}

func (a *NativePrivateTCPAccess) openPackets(ctx context.Context, operationID string, grant api.NativePrivateGrant, handler udpflow.Handler) (udplink.Packets, error) {
	stream, streamID, err := a.openStream(ctx, operationID, grant, "private_udp", a.config.DialPackets)
	if err != nil {
		return nil, err
	}
	datagrams, ok := stream.session.(interface{ Datagrams() *udpflow.Mux })
	var mux *udpflow.Mux
	if ok {
		mux = datagrams.Datagrams()
	}
	if mux == nil {
		return nil, nativePrivateTCPFailed(ctx, "target_connect", errors.Join(errNoPrivateDatagrams, stream.Close()))
	}
	stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
	channel, err := udpflow.Open(stream, mux, udpflow.IDOf(streamID), handler, nil)
	stop()
	if err != nil {
		return nil, nativePrivateTCPFailed(ctx, "target_connect", errors.Join(err, stream.Close()))
	}
	return &privatePackets{Channel: channel, stream: stream}, nil
}
