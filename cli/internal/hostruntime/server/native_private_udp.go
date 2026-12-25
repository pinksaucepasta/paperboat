package server

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"

	"github.com/pinksaucepasta/paperboat/shared/admission"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"

	"github.com/pinksaucepasta/paperboat/cli/internal/bandwidth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/appidentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
)

// ErrNoDatagrams is a private UDP stream on a peer connection without datagrams.
var ErrNoDatagrams = errors.New("the peer connection carries no UDP packets")

// NativePrivateUDPOpen checks a binding's target on this machine and returns what carries the packets of stream's
// channel to it until ctx ends. mux is nil when the packets travel on stream itself. count, when set, hears each packet.
type NativePrivateUDPOpen func(ctx context.Context, binding nativeprivate.Binding, stream net.Conn, mux *udpflow.Mux, id udpflow.ID, count PacketCount) (func() error, error)

// PacketCount hears the size of each packet; upload is towards the machine's service.
type PacketCount func(bytes int, upload bool)

// ServeNativePrivateUDP is ServeNativePrivateTCP for one UDP port: the same admission before the first packet, and the
// same end when access is revoked. One stream carries every local client of the peer; its packets name them.
func ServeNativePrivateUDP(ctx context.Context, header streamauth.Header, client net.Conn, mux *udpflow.Mux, current NativePrivateTCPCurrent, open NativePrivateUDPOpen, count PacketCount) error {
	if open == nil || header.Consumer != "private_udp" {
		return ErrNativePrivateBinding
	}
	return serveNativePrivate(ctx, header, client, "udp", current, func(ctx context.Context, _ *admission.Lease, binding nativeprivate.Binding) (func() error, error) {
		if binding.ResourceKind == "machine_service" {
			ctx = appidentity.WithVisitor(ctx, appidentity.FromClaims(header.Credential)) // verified when the stream was admitted
		}
		return open(ctx, binding, client, mux, udpflow.IDOf(header.StreamID), count)
	})
}

// CountPrivateUDP meters the packets of a stream and ends it at its credential's byte limit.
func CountPrivateUDP(stream net.Conn, maximum uint64) PacketCount {
	var total atomic.Uint64
	return func(bytes int, upload bool) {
		bandwidth.CountPacket(stream, bytes, upload)
		if total.Add(uint64(bytes)) > maximum {
			_ = stream.Close()
		}
	}
}

// BridgeNativePrivateUDP joins a peer's channel, whose packets are datagrams, to the worker's, whose packets travel on the
// loopback stream worker. Neither side waits for the other: what does not fit is dropped, as on any network.
func BridgeNativePrivateUDP(stream, worker net.Conn, mux *udpflow.Mux, id udpflow.ID, count PacketCount) error {
	if mux == nil {
		return ErrNoDatagrams
	}
	var status [1]byte
	if _, err := io.ReadFull(worker, status[:]); err != nil {
		return err
	}
	if _, err := stream.Write(status[:]); err != nil || status[0] != 0 {
		return err
	}
	var peer *udpflow.Channel
	var ready sync.WaitGroup // the service may answer before the peer's channel is there
	ready.Add(1)
	local, err := udpflow.Open(worker, nil, id, func(client netip.AddrPort, payload []byte) {
		if ready.Wait(); peer != nil {
			peer.Send(client, payload)
		}
	}, nil)
	if err == nil {
		defer local.Close()
		peer, err = udpflow.Accept(stream, mux, id, func(client netip.AddrPort, payload []byte) {
			count(len(payload), true)
			local.Send(client, payload)
		}, func(bytes int) { count(bytes, false) })
	}
	ready.Done()
	if err != nil {
		return err
	}
	defer peer.Close()
	select {
	case <-peer.Done():
	case <-local.Done():
	}
	return nil
}
