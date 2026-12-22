package datacarrier

import (
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
	"github.com/quic-go/quic-go"
)

// carryDatagrams lets the carrier's UDP routes use the QUIC connection's datagrams when both ends have them. It runs
// before the carrier is handed out.
func (s *Server) carryDatagrams(connection *quic.Conn) {
	if connection == nil {
		return
	}
	if support := connection.ConnectionState().SupportsDatagrams; support.Local && support.Remote {
		s.datagrams = udpflow.NewMux(s.ctx, connection)
	}
}

// Datagrams is the carrier's datagram channel set, nil on a carrier without them (HTTP/2 over TCP).
func (s *Server) Datagrams() *udpflow.Mux { return s.datagrams }
