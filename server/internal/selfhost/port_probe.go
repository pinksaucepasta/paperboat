package selfhost

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

// ErrPortProbeInvalid reports a probe request outside what the probe may do: a public tunnel port without a
// 16-64 URL-safe character nonce, a node port with one, or any other transport and port.
var ErrPortProbeInvalid = errors.New("port probe request is invalid")

const (
	portProbeTimeout = 4 * time.Second // one dial
	portProbeBudget  = 8 * time.Second // resolution, dial and every read and write of one probe
)

// PortProbe is what the control plane saw when it connected to a node's own public address, for pbh
// doctor to turn into the missing rule: "refused" and "nonce_mismatch" mean the host answered (a
// firewall rule is open), "unreachable" a host firewall REJECT, "timeout" a cloud firewall drop.
type PortProbe struct {
	Reachable bool   `json:"reachable"`
	Detail    string `json:"detail"`
}

// ProbePort connects from the control plane to the authenticated node's verified public ingress address. On
// transport "tcp" with a port in the public range it expects the node's test listener to write nonce
// back, on "udp" to send nonce back; on a node port (edgeports.NodeMin-NodeMax, held by the edge or relay, so pbh cannot listen
// there) an accepted connection counts, with no nonce. Of the node ports on "udp" only
// the relay's STUN port (edgeports.RelayWSS) is asked one STUN binding request. Only the credential's own node is ever
// dialed, only a public address (a private one of a node an admin added), and only these ports,
// so the probe cannot scan anything else.
func (s *Service) ProbePort(ctx context.Context, credential, transport string, port int, nonce string) (PortProbe, error) {
	validNonce := len(nonce) >= 16 && len(nonce) <= 64 && strings.Trim(nonce, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") == ""
	var check func(context.Context, net.Conn) PortProbe
	switch {
	case transport == "tcp" && edgeports.PublicTCP(port) && validNonce:
		check = func(ctx context.Context, c net.Conn) PortProbe { return echoesNonce(ctx, c, nonce) }
	case transport == "udp" && edgeports.PublicTCP(port) && validNonce:
		check = func(ctx context.Context, c net.Conn) PortProbe { return returnsNonce(ctx, c, nonce) }
	case transport == "tcp" && port >= edgeports.NodeMin && port <= edgeports.NodeMax && nonce == "":
		check = func(context.Context, net.Conn) PortProbe { return PortProbe{Reachable: true, Detail: "connected"} }
	case transport == "udp" && port == edgeports.RelayWSS && nonce == "":
		check = answersSTUN
	default:
		return PortProbe{}, ErrPortProbeInvalid
	}
	if !s.available() {
		return PortProbe{}, ErrRuntimeReadinessUnavailable
	}
	if len(credential) < 32 || len(credential) > 4096 {
		return PortProbe{}, ErrUnauthorized
	}
	// Only the addresses ingress verification proved are dialed, never endpoint_host: the node chose
	// that name, so resolving it would let a node point the control plane anywhere.
	var v4, v6, scopeKind string
	var verified bool
	err := s.database.SQL().QueryRowContext(ctx, `SELECT coalesce(host(n.public_ingress_ipv4),''),
coalesce(host(n.public_ingress_ipv6),''),n.public_ingress_verified_at IS NOT NULL,i.scope_kind
FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id
WHERE i.runtime_hash=$1 AND i.state='active' AND i.claim_complete
AND(i.expires_at IS NULL OR i.expires_at>$2)`, digest(credential), s.now().UTC()).Scan(&v4, &v6, &verified, &scopeKind)
	if errors.Is(err, sql.ErrNoRows) {
		return PortProbe{}, ErrUnauthorized
	}
	if err != nil {
		return PortProbe{}, err
	}
	dial := s.PortProbeDial
	if dial == nil {
		dial = (&net.Dialer{Timeout: portProbeTimeout}).DialContext
	}
	var addresses []netip.Addr
	for _, v := range []string{v4, v6} {
		if ip, err := netip.ParseAddr(v); verified && err == nil {
			addresses = append(addresses, ip)
		}
	}
	return probeNodePort(ctx, addresses, transport, port, check, func(ip netip.Addr) bool { return s.ingressIP(ip, scopeKind) }, dial), nil
}

// probeNodePort dials the first allowed address and runs check on the connection, all
// within portProbeBudget. Canceling ctx closes the connection, so blocked reads and writes return at once.
func probeNodePort(ctx context.Context, addresses []netip.Addr, transport string, port int, check func(context.Context, net.Conn) PortProbe, allowed func(netip.Addr) bool, dial func(context.Context, string, string) (net.Conn, error)) PortProbe {
	ctx, cancel := context.WithTimeout(ctx, portProbeBudget)
	defer cancel()
	for _, ip := range addresses {
		if !allowed(ip) {
			continue
		}
		connection, err := dial(ctx, transport, net.JoinHostPort(ip.Unmap().String(), strconv.Itoa(port)))
		if err != nil {
			return PortProbe{Detail: classifyDialError(err)}
		}
		defer connection.Close()
		defer context.AfterFunc(ctx, func() { _ = connection.Close() })()
		result := check(ctx, connection)
		if !result.Reachable && ctx.Err() != nil {
			return PortProbe{Detail: "timeout"}
		}
		return result
	}
	return PortProbe{Detail: "not_public"}
}

// stepDeadline is now+d, or ctx's deadline when that is sooner.
func stepDeadline(ctx context.Context, d time.Duration) time.Time {
	t := time.Now().Add(d)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(t) {
		return deadline
	}
	return t
}

func echoesNonce(ctx context.Context, connection net.Conn, nonce string) PortProbe {
	_ = connection.SetDeadline(stepDeadline(ctx, 3*time.Second))
	got := make([]byte, len(nonce))
	if n, _ := io.ReadFull(connection, got); n == len(nonce) && string(got) == nonce {
		return PortProbe{Reachable: true, Detail: "connected"}
	}
	return PortProbe{Detail: "nonce_mismatch"}
}

// returnsNonce sends nonce in a packet, at most three times with a second each, and wants it back.
func returnsNonce(ctx context.Context, connection net.Conn, nonce string) PortProbe {
	got, detail := make([]byte, len(nonce)+1), "timeout"
	for try := 0; try < 3 && ctx.Err() == nil; try++ {
		_ = connection.SetDeadline(stepDeadline(ctx, time.Second))
		if _, err := connection.Write([]byte(nonce)); err != nil {
			return PortProbe{Detail: classifyDialError(err)}
		}
		n, err := connection.Read(got)
		if err != nil {
			if detail = classifyDialError(err); detail != "timeout" {
				return PortProbe{Detail: detail}
			}
			continue
		}
		if string(got[:n]) == nonce {
			return PortProbe{Reachable: true, Detail: "connected"}
		}
		return PortProbe{Detail: "nonce_mismatch"}
	}
	return PortProbe{Detail: detail}
}

// stunResponseMax bounds the one datagram read per try; a datagram that fills the buffer is refused as
// possibly truncated.
const stunResponseMax = 1024

// answersSTUN sends an RFC 5389 binding request, at most twice with 2 s each (never after ctx ends), and
// counts only a well-formed binding success that echoes the magic cookie and transaction id. The layout
// follows ~/ref/tailscale/net/stun/stun.go (Request, ParseResponse), which netcheck uses the same way to
// probe a DERP's STUN port.
func answersSTUN(ctx context.Context, connection net.Conn) PortProbe {
	// The relay (tailscale's stun.ParseBindingRequest) drops a request without this SOFTWARE and a FINGERPRINT.
	request := make([]byte, 20, 40)
	binary.BigEndian.PutUint16(request[0:], 0x0001) // binding request
	binary.BigEndian.PutUint16(request[2:], 20)     // bytes of attributes
	binary.BigEndian.PutUint32(request[4:], 0x2112A442)
	_, _ = rand.Read(request[8:20])
	request = append(request, "\x80\x22\x00\x08tailnode"...)
	fingerprint := crc32.ChecksumIEEE(request) ^ 0x5354554e
	request = append(request, 0x80, 0x28, 0x00, 0x04)
	request = binary.BigEndian.AppendUint32(request, fingerprint)
	response := make([]byte, stunResponseMax+1)
	detail := "timeout"
	for try := 0; try < 2 && ctx.Err() == nil; try++ {
		_ = connection.SetDeadline(stepDeadline(ctx, 2*time.Second))
		if _, err := connection.Write(request); err != nil {
			return PortProbe{Detail: classifyDialError(err)}
		}
		n, err := connection.Read(response)
		if err != nil {
			// A closed UDP port answers with ICMP, which the next read reports as refused.
			if detail = classifyDialError(err); detail != "timeout" {
				return PortProbe{Detail: detail}
			}
			continue
		}
		if stunBindingSuccess(response[:n], request) {
			return PortProbe{Reachable: true, Detail: "connected"}
		}
		return PortProbe{Detail: "nonce_mismatch"}
	}
	return PortProbe{Detail: detail}
}

// stunBindingSuccess reports whether packet is exactly one binding success header plus its declared,
// 4-byte aligned attributes, with the request's magic cookie and transaction id.
func stunBindingSuccess(packet, request []byte) bool {
	if len(packet) < 20 || len(packet) > stunResponseMax {
		return false
	}
	length := int(binary.BigEndian.Uint16(packet[2:4]))
	if binary.BigEndian.Uint16(packet) != 0x0101 || length%4 != 0 || len(packet) != 20+length || !bytes.Equal(packet[4:20], request[4:20]) {
		return false
	}
	// Every attribute's padded value must fit, as ~/ref/tailscale/net/stun/stun.go foreachAttr checks.
	for attributes := packet[20:]; len(attributes) > 0; {
		if len(attributes) < 4 {
			return false
		}
		padded := 4 + (int(binary.BigEndian.Uint16(attributes[2:4]))+3)&^3
		if padded > len(attributes) {
			return false
		}
		attributes = attributes[padded:]
	}
	return true
}

func classifyDialError(err error) string {
	var timeout interface{ Timeout() bool }
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return "unreachable"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "timeout"
	}
	return "error"
}
