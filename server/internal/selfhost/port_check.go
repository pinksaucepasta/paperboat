package selfhost

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"

	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

// PortCheck is one required inbound port on one address family, as the control plane saw it before the node goes live.
type PortCheck struct {
	Protocol  string `json:"protocol"`
	Port      int    `json:"port"`
	Family    string `json:"family"` // "ipv4" or "ipv6"
	Reachable bool   `json:"reachable"`
	Detail    string `json:"detail"`
}

// PortCheckError names every required port and family the control plane could not reach.
type PortCheckError struct {
	Failed []PortCheck
	Checks []PortCheck // every port that was looked at
}

// seen is what the check saw, as a server's ports are stored: closed when it is on either address.
func (e *PortCheckError) seen() map[string]string {
	out := map[string]string{}
	for _, c := range e.Checks {
		if c.Port == 0 {
			continue
		}
		key := c.Protocol + "/" + strconv.Itoa(c.Port)
		if !c.Reachable {
			out[key] = portClosed
		} else if out[key] == "" {
			out[key] = portOpen
		}
	}
	return out
}

// joinMessage names the closed ports for whoever runs an install line.
func (e *PortCheckError) joinMessage() string {
	var closed []string
	for _, c := range e.Failed {
		name := strings.ToUpper(c.Protocol) + " " + strconv.Itoa(c.Port)
		if c.Family == "ipv6" {
			name += " over IPv6"
		}
		closed = append(closed, name)
	}
	return "Paperboat can’t reach this server at " + strings.Join(closed, ", ") + ". Open what is missing in your cloud provider’s firewall."
}

func (e *PortCheckError) Error() string {
	var parts, other []string
	for _, c := range e.Failed {
		switch {
		case c.Port == 0 || c.Detail != "timeout" && c.Detail != "unreachable":
			other = append(other, strings.TrimSpace(fmt.Sprintf("%s %s", portName(c), c.Detail)))
		default:
			parts = append(parts, fmt.Sprintf("%s (%s)", portName(c), c.Detail))
		}
	}
	var out []string
	if parts != nil {
		out = append(out, "the control plane cannot reach "+strings.Join(parts, ", ")+"; open them in the cloud firewall")
	}
	return strings.Join(append(out, other...), "; ") + ", then retry"
}

func portName(c PortCheck) string {
	if c.Port == 0 {
		return c.Family + ":"
	}
	return fmt.Sprintf("%d/%s over %s", c.Port, c.Protocol, c.Family)
}

// nodeRole is the edgeports role of an inspected node's components.
func nodeRole(i Inspection) string {
	if len(i.Components) == 2 {
		return "both"
	}
	return i.Components[0].Capability
}

// checkNodePorts dials every single required port (edgeports.InboundRules; the public TCP range is the user's own
// tunnels, checked by pbh doctor) on each address. The node's services start only after the claim, so a port passes
// when the host answers: a connection, a refusal (TCP RST or ICMP port unreachable) or any UDP reply. A timeout or an
// unreachable host is a firewall that drops or rejects it. A node without a usable public IPv6 gets one informational row for it (v6Note).
func (s *Service) checkNodePorts(ctx context.Context, role string, v4, v6 netip.Addr, v6Note string, tcpOnly bool) []PortCheck {
	dial := s.PortProbeDial
	if dial == nil {
		dial = (&net.Dialer{Timeout: portProbeTimeout}).DialContext
	}
	out := []PortCheck{}
	for n, ip := range []netip.Addr{v4, v6} {
		family := []string{"ipv4", "ipv6"}[n]
		if !ip.IsValid() {
			// No IPv6 is allowed (shown as info, nothing to probe); no IPv4 never reaches here (nodeAddresses refuses it).
			out = append(out, PortCheck{Family: family, Reachable: true, Detail: v6Note})
			continue
		}
		for _, rule := range edgeports.InboundRules(role, edgeports.Claim) {
			if port, err := strconv.Atoi(rule.Ports); err == nil && rule.Ports != edgeports.HTTPRedirect && !(tcpOnly && rule.Protocol == "udp") {
				out = append(out, PortCheck{Protocol: rule.Protocol, Port: port, Family: family})
			}
		}
	}
	var wg sync.WaitGroup
	for n := range out {
		c := &out[n]
		if c.Port == 0 {
			continue
		}
		ip := v4
		if c.Family == "ipv6" {
			ip = v6
		}
		wg.Go(func() {
			check := func(context.Context, net.Conn) PortProbe { return PortProbe{Reachable: true, Detail: "connected"} }
			if c.Protocol == "udp" {
				check = answersSTUN
			}
			probe := probeNodePort(ctx, []netip.Addr{ip}, c.Protocol, c.Port, check, s.ingressFor("global"), dial)
			c.Detail = probe.Detail
			c.Reachable = hostAnswered(probe)
		})
	}
	wg.Wait()
	return out
}

func portCheckFailure(checks []PortCheck) error {
	var failed []PortCheck
	for _, c := range checks {
		if !c.Reachable {
			failed = append(failed, c)
		}
	}
	if failed == nil {
		return nil
	}
	return &PortCheckError{Failed: failed, Checks: checks}
}
