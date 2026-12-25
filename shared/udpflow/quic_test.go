package udpflow

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"math/big"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
)

// A real QUIC server and client through a table: the client must prove itself in the handshake, or an HTTP/3 download
// stays at the pace of a stranger. quic-go's client moves to a connection ID that only ever travels encrypted.
func TestARealQUICClientProvesItself(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	server, err := quic.ListenAddr("127.0.0.1:0", &tls.Config{NextProtos: []string{"x"}, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	const size = 2 << 20
	go func() {
		for {
			conn, err := server.Accept(t.Context())
			if err != nil {
				return
			}
			go func() {
				if stream, err := conn.OpenUniStream(); err == nil {
					_, _ = stream.Write(make([]byte, size))
					_ = stream.Close()
				}
			}()
		}
	}()

	front, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.MustParseAddrPort("127.0.0.1:0")))
	if err != nil {
		t.Fatal(err)
	}
	defer front.Close()
	table := NewTable(NewShared(DefaultLimits()), 0)
	go func() {
		origins := map[netip.AddrPort]*net.UDPConn{}
		buffer := make([]byte, MaxPacket)
		for {
			n, client, err := front.ReadFromUDPAddrPort(buffer)
			if err != nil {
				return
			}
			if table.Inbound(client, buffer[:n], time.Now()) != Pass {
				continue
			}
			origin := origins[client]
			if origin == nil {
				if origin, err = net.DialUDP("udp", nil, server.Addr().(*net.UDPAddr)); err != nil {
					return
				}
				defer origin.Close()
				origins[client] = origin
				go func() {
					reply := make([]byte, MaxPacket)
					for {
						n, err := origin.Read(reply)
						if err != nil {
							return
						}
						if table.Outbound(client, reply[:n], time.Now()) == Pass {
							_, _ = front.WriteToUDPAddrPort(reply[:n], client)
						}
					}
				}()
			}
			_, _ = origin.Write(buffer[:n])
		}
	}()

	for range 20 { // the connection IDs are random: every one must do
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		// Held until the end: a closed socket's port may come again, and two clients on one port are one address.
		socket, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.MustParseAddrPort("127.0.0.1:0")))
		if err != nil {
			t.Fatal(err)
		}
		defer socket.Close()
		conn, err := quic.Dial(ctx, socket, front.LocalAddr(), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"x"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		stream, err := conn.AcceptUniStream(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := io.Copy(io.Discard, stream); err != nil || n != size {
			t.Fatalf("%d bytes, %v", n, err)
		}
		cancel()
		_ = conn.CloseWithError(0, "")
	}
	if got := len(table.Proven()); got != 20 {
		t.Fatalf("%d of 20 clients proved themselves", got)
	}
}

// What an attacker can make another service say must not pass for a QUIC connection.
func TestOnlyAQUICServerOpensAQUICConnection(t *testing.T) {
	long := func(to, from string) []byte {
		b := append([]byte{0xc0, 0, 0, 0, 1, byte(len(to))}, to...)
		b = append(append(b, byte(len(from))), from...)
		return append(b, make([]byte, 1200)...)
	}
	short := append([]byte{0x40}, make([]byte, 100)...)
	for name, c := range map[string]struct {
		hello, answer []byte
		again, open   bool
	}{
		"a connection":                {long("serverid", "me"), long("me", "real"), true, true},
		"the client never went on":    {long("serverid", "me"), long("me", "real"), false, false},
		"an echo":                     {long("same-id-", "same-id-"), long("same-id-", "same-id-"), true, false},
		"an echo, other names":        {long("serverid", "me"), long("serverid", "me"), true, false},
		"another client's":            {long("serverid", "me"), long("you", "real"), true, false},
		"no connection ID of its own": {long("serverid", "me"), long("me", ""), true, false},
		"a hello too small":           {long("serverid", "me")[:900], long("me", "real"), true, false},
		"version negotiation":         {long("serverid", "me"), append([]byte{0xc0, 0, 0, 0, 0}, long("me", "real")[5:]...), true, false},
	} {
		var q quicExchange
		q.inbound(c.hello)
		q.outbound(c.answer)
		if c.again {
			q.inbound(short)
		}
		if q.outbound(short) != c.open {
			t.Errorf("%s: open=%v", name, !c.open)
		}
	}
}
