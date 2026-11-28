package peerquic

import (
	"testing"

	"github.com/quic-go/quic-go/qlog"
)

// A lost HANDSHAKE_DONE must not cost the connection while the server acknowledges 1-RTT packets.
func TestServerConfirmationProof(t *testing.T) {
	for _, item := range []struct {
		name      string
		direction string
		kind      qlog.PacketType
		frame     any
		confirmed bool
	}{
		{"handshake done", "received", qlog.PacketType1RTT, &qlog.HandshakeDoneFrame{}, true},
		{"1-RTT ack", "received", qlog.PacketType1RTT, &qlog.AckFrame{}, true},
		{"initial ack", "received", qlog.PacketTypeInitial, &qlog.AckFrame{}, false},
		{"handshake ack", "received", qlog.PacketTypeHandshake, &qlog.AckFrame{}, false},
		{"our own ack", "sent", qlog.PacketType1RTT, &qlog.AckFrame{}, false},
		{"server data", "received", qlog.PacketType1RTT, &qlog.PingFrame{}, false},
	} {
		recorder := &ptoRecorder{ptoTrace: newPTOTrace()}
		recorder.recordPacket(item.direction, qlog.PacketHeader{PacketType: item.kind}, []qlog.Frame{{Frame: item.frame}}, 0)
		confirmed := false
		select {
		case <-recorder.confirmed:
			confirmed = true
		default:
		}
		if confirmed != item.confirmed {
			t.Errorf("%s: confirmed=%v", item.name, confirmed)
		}
	}
}
