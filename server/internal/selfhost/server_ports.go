package selfhost

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/quicprobe"
)

const (
	portOpen   = "open"
	portClosed = "closed"
)

// CheckServerPorts looks at a server's ports from outside now, and asks pbh for its part (the range of public ports, where only pbh can
// listen, and the server's own firewall) at its next check-in.
func (s *Service) CheckServerPorts(ctx context.Context, actor string, scope Scope, id string, operator bool) (Server, error) {
	scope, err := s.serverScope(ctx, actor, scope, id, true, operator)
	if err != nil {
		return Server{}, err
	}
	if _, err := s.database.SQL().ExecContext(ctx, `UPDATE paperboat.selfhost_servers SET ports_requested_at=now() WHERE server_id=$1`, id); err != nil {
		return Server{}, err
	}
	if err := s.probeServer(ctx, id); err != nil {
		return Server{}, err
	}
	return s.readServer(ctx, scope, id)
}

// ReportedPorts is pbh's part of a check: whether a test connection from outside reached the range of public ports (ProbePort), and the
// host firewall that does not let pbh's ports in, empty when all of them do.
type ReportedPorts struct {
	TCPRange string `json:"tcp_range"`
	UDPRange string `json:"udp_range"`
	Firewall string `json:"firewall"`
}

func (p ReportedPorts) valid() bool {
	for _, state := range []string{p.TCPRange, p.UDPRange} {
		if state != "" && state != portOpen && state != portClosed {
			return false
		}
	}
	return p.Firewall == "" || validLabel(p.Firewall, 32)
}

// ReportPorts stores pbh's part of a check and looks at the other ports from outside.
func (s *Service) ReportPorts(ctx context.Context, credential string, reported ReportedPorts) error {
	if !reported.valid() {
		return ErrInvalid
	}
	node, err := s.runtimeNode(ctx, credential)
	if err != nil {
		return err
	}
	public := strconv.Itoa(edgeports.PublicTCPMin) + "-" + strconv.Itoa(edgeports.PublicTCPMax)
	seen, _ := json.Marshal(map[string]string{"tcp/" + public: reported.TCPRange, "udp/" + public: reported.UDPRange})
	var id string
	if err = s.database.SQL().QueryRowContext(ctx, `UPDATE paperboat.selfhost_servers SET ports=ports||$2::jsonb,ports_firewall=$3,ports_requested_at=NULL
 WHERE server_id=(SELECT server_id FROM paperboat.selfhost_installations WHERE node_id=$1 AND state='active' LIMIT 1) AND ports_requested_at IS NOT NULL RETURNING server_id`, node, string(seen), reported.Firewall).Scan(&id); errors.Is(err, sql.ErrNoRows) {
		return nil // nobody asked, or the check is done
	} else if err != nil {
		return err
	}
	return s.probeServer(ctx, id)
}

// probeServer dials every single port of what a server runs at its public address, and nothing else, and stores what it saw. The address is
// the one its ingress was verified at, or the one it was added at: never a name the server reported.
func (s *Service) probeServer(ctx context.Context, id string) error {
	var address, kind string
	var tunnels, relay bool
	if err := s.database.SQL().QueryRowContext(ctx, `SELECT coalesce((SELECT host(coalesce(n.public_ingress_ipv4,n.public_ingress_ipv6)) FROM paperboat.selfhost_installations i
  JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id WHERE i.server_id=v.server_id AND i.state='active' AND n.public_ingress_verified_at IS NOT NULL ORDER BY i.capability DESC LIMIT 1),v.address),
 `+serverRunsTunnelsSQL+`,`+serverRunsRelaySQL+`,v.scope_kind FROM paperboat.selfhost_servers v WHERE v.server_id=$1`, id).Scan(&address, &tunnels, &relay, &kind); err != nil {
		return notFoundIsUnauthorized(err)
	}
	allowed := s.ingressFor(kind)
	ip, err := netip.ParseAddr(address)
	if err != nil || !allowed(ip) {
		return ErrInvalid
	}
	dial := s.PortProbeDial
	if dial == nil {
		dial = (&net.Dialer{Timeout: portProbeTimeout}).DialContext
	}
	seen := map[string]string{}
	var mu sync.Mutex
	var probes sync.WaitGroup
	for _, use := range edgeports.ServerPorts(tunnels, relay) {
		port, err := strconv.Atoi(use.Ports)
		if err != nil {
			continue // the range: pbh's part
		}
		probes.Go(func() {
			check := func(context.Context, net.Conn) PortProbe { return PortProbe{Reachable: true} }
			switch {
			case use.Protocol == "udp" && port == edgeports.RelayWSS:
				check = answersSTUN
			case use.Protocol == "udp":
				check = answersQUIC
			}
			state := portClosed
			if probe := probeNodePort(ctx, []netip.Addr{ip}, use.Protocol, port, check, allowed, dial); hostAnswered(probe) {
				state = portOpen
			}
			mu.Lock()
			defer mu.Unlock()
			seen[use.Protocol+"/"+use.Ports] = state
		})
	}
	probes.Wait()
	if ctx.Err() != nil {
		return ctx.Err() // cut short: proves nothing
	}
	raw, _ := json.Marshal(seen)
	_, err = s.database.SQL().ExecContext(ctx, `UPDATE paperboat.selfhost_servers SET ports=ports||$2::jsonb,ports_checked_at=now() WHERE server_id=$1`, id, string(raw))
	return err
}

// hostAnswered reports whether a probe got past every firewall: something answered, or the host itself refused because nothing listens yet.
func hostAnswered(probe PortProbe) bool {
	return probe.Reachable || probe.Detail == "refused" || probe.Detail == "nonce_mismatch"
}

// answersQUIC sends a version probe (quicprobe), at most twice.
func answersQUIC(ctx context.Context, connection net.Conn) PortProbe {
	request, response, detail := quicprobe.Request(), make([]byte, 1500), "timeout"
	for try := 0; try < 2 && ctx.Err() == nil; try++ {
		_ = connection.SetDeadline(stepDeadline(ctx, 2*time.Second))
		if _, err := connection.Write(request); err != nil {
			return PortProbe{Detail: classifyDialError(err)}
		}
		n, err := connection.Read(response)
		if err != nil {
			if detail = classifyDialError(err); detail != "timeout" {
				return PortProbe{Detail: detail}
			}
			continue
		}
		if quicprobe.Answers(request, response[:n]) {
			return PortProbe{Reachable: true, Detail: "connected"}
		}
		return PortProbe{Detail: "nonce_mismatch"}
	}
	return PortProbe{Detail: detail}
}
