package tunnelmanager

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hoststate"
)

// An app listening on only one loopback family is reached through "localhost",
// whichever family the resolver lists first (or lists at all).
func TestLocalhostDialerReachesEitherLoopbackFamily(t *testing.T) {
	for _, address := range []string{"127.0.0.1:0", "[::1]:0"} {
		t.Run(address, func(t *testing.T) {
			listener, err := net.Listen("tcp", address)
			if err != nil {
				t.Skipf("no listener on %s: %v", address, err)
			}
			defer listener.Close()
			go func() {
				if c, err := listener.Accept(); err == nil {
					c.Close()
				}
			}()
			_, port, _ := net.SplitHostPort(listener.Addr().String())
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			connection, err := (&LocalhostDialer{}).DialContext(ctx, "tcp", net.JoinHostPort("LocalHost", port))
			if err != nil {
				t.Fatalf("dial localhost:%s: %v", port, err)
			}
			connection.Close()
		})
	}
}

// The check is on the address itself, so it holds for every way a target is dialed and for names too.
func TestTunnelTargetsNeverOpened(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	own := listener.Addr().String()
	route := hoststate.TunnelConfigRoute{ID: "route_01", Protocol: "http", TLSVerification: "not_applicable", ConnectTimeoutMs: 1000, IdleTimeoutMs: 2000, DesiredState: "active"}
	for _, address := range []string{"169.254.169.254:80", "[fe80::1]:80", "[64:ff9b::a9fe:a9fe]:80", "0.0.0.0:80", "[::]:80", "[::ffff:0.0.0.0]:80", own} {
		for _, scheme := range []string{"http", "h2c"} {
			route.OriginScheme, route.OriginAddress = scheme, address
			if err := (NetworkOriginProber{Own: own}).ProbeOrigin(t.Context(), route); !errors.Is(err, ErrOriginBlocked) {
				t.Errorf("probe %s://%s: %v", scheme, address, err)
			}
			request, _ := http.NewRequest(http.MethodGet, "https://app.example.test/", nil)
			if _, err := (&OriginHTTPTransport{Own: own}).newGeneration().RoundTrip(t.Context(), route, request); !errors.Is(err, ErrOriginBlocked) {
				t.Errorf("request %s://%s: %v", scheme, address, err)
			}
		}
	}
	// A name is judged by what it resolves to at this connection.
	for _, ip := range []string{"169.254.169.254", "0.0.0.0"} {
		resolver := &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go answerDNS(server, netip.MustParseAddr(ip))
			return client, nil
		}}
		if _, err := (&LocalhostDialer{Dialer: net.Dialer{Resolver: resolver}}).DialContext(t.Context(), "tcp4", "rebound.example.test:80"); !errors.Is(err, ErrOriginBlocked) {
			t.Errorf("name of %s: %v", ip, err)
		}
	}
	if connection, err := (&LocalhostDialer{}).DialContext(t.Context(), "tcp", own); err != nil {
		t.Errorf("loopback: %v", err)
	} else {
		connection.Close()
	}
}

// answerDNS answers one query on a stream connection with ip.
func answerDNS(conn net.Conn, ip netip.Addr) {
	defer conn.Close()
	var size [2]byte
	if _, err := io.ReadFull(conn, size[:]); err != nil {
		return
	}
	query := make([]byte, binary.BigEndian.Uint16(size[:]))
	if _, err := io.ReadFull(conn, query); err != nil {
		return
	}
	var message dnsmessage.Message
	if message.Unpack(query) != nil || len(message.Questions) == 0 {
		return
	}
	question := message.Questions[0]
	message.Response, message.Additionals = true, nil
	message.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: question.Name, Type: question.Type, Class: question.Class, TTL: 1}, Body: &dnsmessage.AResource{A: ip.As4()}}}
	answer, err := message.Pack()
	if err != nil {
		return
	}
	_, _ = conn.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(answer))), answer...))
}

func TestUDPTunnelTargetsNeverOpened(t *testing.T) {
	origins := &UDPOrigins{}
	origin := origins.origin(udpRoute("169.254.169.254:53"))
	if err := origin.resolve(t.Context()); !errors.Is(err, ErrOriginBlocked) || origin.address.IsValid() {
		t.Fatalf("resolve: %v, address %v", err, origin.address)
	}
	if err := origins.Check(origin.route.ID); !errors.Is(err, ErrOriginBlocked) {
		t.Fatalf("health: %v", err)
	}
}

// A published device's name that leads to this machine itself reaches none of its services, over TCP or UDP; one whose
// name led elsewhere before is not used any more either.
func TestADeviceNeverLeadsBackToThisMachine(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	route := hoststate.TunnelConfigRoute{ID: "r", Protocol: "http", OriginScheme: "http", OriginAddress: "nas.example.test:80", ServiceID: "pn_nas", ConnectTimeoutMs: 1000}
	if connection, err := originDialer(route, net.Dialer{}, "").DialContext(t.Context(), "tcp", listener.Addr().String()); !errors.Is(err, ErrOriginBlocked) {
		if err == nil {
			connection.Close()
		}
		t.Fatalf("a device led to loopback: %v", err)
	}
	route.OriginAddress = "localhost:80" // an app of this machine
	connection, err := originDialer(route, net.Dialer{}, "").DialContext(t.Context(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatalf("an app of this machine: %v", err)
	}
	connection.Close()
	for address, blocked := range map[string]bool{"127.0.0.1:53": true, "[::1]:53": true, "192.168.31.20:53": false} {
		if err := originBlocked(netip.MustParseAddrPort(address), "", true); (err != nil) != blocked {
			t.Errorf("a device at %s: %v", address, err)
		}
	}
	origins := &UDPOrigins{}
	udp := udpRoute("169.254.169.254:53")
	origin := origins.origin(udp)
	origin.address = netip.MustParseAddrPort("192.168.31.20:53") // where its name led before
	if err := origin.resolve(t.Context()); !errors.Is(err, ErrOriginBlocked) || origin.address.IsValid() {
		t.Fatalf("UDP goes on to the old address %v: %v", origin.address, err)
	}
}

func TestLocalhostDialerLeavesOtherAddressesAlone(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	// An explicit IPv6 address must not fall back to IPv4.
	if connection, err := (&LocalhostDialer{}).DialContext(context.Background(), "tcp", net.JoinHostPort("::1", port)); err == nil {
		connection.Close()
		t.Fatal("explicit ::1 reached an IPv4-only listener")
	}
}
