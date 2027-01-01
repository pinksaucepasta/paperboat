package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/database"
	"github.com/pinksaucepasta/paperboat/helper/internal/report"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/installation"
	"github.com/spf13/cobra"
)

// doctorDeps are the host and control-plane calls the checks make; tests replace them.
type doctorDeps struct {
	run    commander
	paths  hostPaths
	probe  func(ctx context.Context, transport string, port int, nonce string) (containers.PortProbe, error)
	listen func(nonce string) (port int, stop func(), err error)
	// ingress is the control plane's verdict on the endpoint host, with a reason when it is not verified.
	ingress func(ctx context.Context, host string) (containers.IngressState, error)
	// ownServer: the control plane runs on this machine, so its probes never pass the provider's firewall.
	ownServer bool
}

func (d doctorDeps) open(name string) string {
	if d.ownServer {
		return name + " is open on this machine"
	}
	return name + " is reachable from the control plane"
}

func doctorCommandC() *cobra.Command {
	command := &cobra.Command{
		Use:   "doctor",
		Short: "Check that the parts here run and that tunnel ports are reachable",
		Long: `Check that each part on this machine runs (` + partWords + `), and on a machine
with a tunnel edge or relay that it can serve public tunnel ports: the outgoing port range, the host firewall for
the ports this node listens on (carrier, relay, claim, TCP and UDP 443) and the public port range, per-address connection limits, and a reachability test of a
test port from the control plane. Each failed check names the fix. Installations without a tunnel
need no host setup and report so. Fails when nothing is installed in --state-dir.`,
		Example: "  pbh doctor",
		Args:    noArgsUsage("unexpected doctor arguments"),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, _ := cmd.Flags().GetString("state-dir")
			return doctor(cmd.Context(), dir, cmd.OutOrStdout())
		},
	}
	command.Flags().String("state-dir", defaultState, "installation state directory")
	return command
}

func doctor(ctx context.Context, dir string, out io.Writer) error {
	if dir == "" {
		dir = defaultState
	}
	if os.Geteuid() != 0 && dir == defaultState {
		return elevatedHere(ctx, out)
	}
	server, node, db := containers.ServerInstalled(dir), nodeInstalled(dir), databaseIsOurs()
	pages := containers.PagesInstalled(dir)
	m, _ := containers.LoadMachine(dir) // none before this machine joined
	watcher := slices.Contains(m.Parts, installation.Watcher)
	if !server && !node && !db && !pages && !watcher {
		return commandError("nothing of Paperboat is installed in " + dir + "; run pbh to set this machine up, or paste the install command from the console")
	}
	found, err := componentContainers(dir, "")
	if err != nil && (server || db || pages) {
		return err // a node alone with both turned off has no part to check
	}
	problems := checkParts(ctx, dir, found, execCommander, database.Running, out)
	if watcher && report.CannotTell(dir) {
		problems++
		fmt.Fprintln(out, "FIX  "+report.NoMail)
	}
	broken := func() error {
		if problems == 0 {
			return nil
		}
		return problemsFound(problems)
	}
	if c, err := containers.LoadServerConfig(dir); server && err == nil {
		problems += checkNames(ctx, c.Hosts(), pbhSetting(installation.Address), pbhSetting(installation.DNSProvider) != "", lookupHost, out)
	}
	if !node {
		fmt.Fprintln(out, "This machine runs no relay or edge; public tunnel ports need no host setup.")
		return broken()
	}
	c, err := selfhost.ReadConfig(dir)
	if err != nil {
		return withMessage("could not read the node's installation in "+dir+"; check that folder and run pbh doctor again", err)
	}
	running, err := selfhost.ComponentDirectories(dir)
	if err != nil {
		return err
	}
	c.Components = slices.DeleteFunc(c.Components, func(component selfhost.Component) bool { // turned off in the console
		return !slices.Contains(running, filepath.Join(dir, component.Capability))
	})
	if err := runDoctor(ctx, c, doctorDeps{
		run:   execCommander,
		paths: defaultHostPaths(dir),
		probe: func(ctx context.Context, transport string, port int, nonce string) (containers.PortProbe, error) {
			return containers.ProbePort(ctx, dir, transport, port, nonce)
		},
		listen: listenTestPort,
		ingress: func(ctx context.Context, host string) (containers.IngressState, error) {
			return containers.CheckIngress(ctx, dir, host)
		},
		ownServer: server,
	}, out); err != nil {
		return err
	}
	return broken()
}

func problemsFound(problems int) error {
	if problems == 1 {
		return commandError("1 problem found; fix it and run pbh doctor again")
	}
	return commandError(fmt.Sprintf("%d problems found; fix them and run pbh doctor again", problems))
}

// partRuns says whether a part of this machine runs; container is "" for the database.
func partRuns(ctx context.Context, name, container string, run commander, databaseRunning func(context.Context) bool) bool {
	if name == databasePart {
		return databaseRunning(ctx)
	}
	state, err := run(ctx, "docker", "inspect", "-f", "{{.State.Running}}", container)
	return err == nil && strings.TrimSpace(state) == "true"
}

// checkParts says for each part on this machine whether it runs, and returns how many problems it found.
func checkParts(ctx context.Context, dir string, found map[string]string, run commander, databaseRunning func(context.Context) bool, out io.Writer) (problems int) {
	for _, name := range everyPart {
		container, here := found[name]
		if !here {
			continue
		}
		if partRuns(ctx, name, container, run, databaseRunning) {
			fmt.Fprintf(out, "ok   the %s is running\n", name)
			continue
		}
		problems++
		fmt.Fprintf(out, "FIX  the %s is not running; run pbh logs %s, then pbh restart %s\n", name, name, name)
	}
	if status, err := containers.ReadServerStatus(dir); err == nil && (status.State == "failed" || status.State == "migrate_failed") {
		problems++
		what := "the server failed"
		if status.State == "migrate_failed" {
			what = "the server's database update failed"
		}
		fmt.Fprintf(out, "FIX  %s: %s; run pbh logs server\n", what, status.Detail)
	}
	return problems
}

var lookupHost = net.DefaultResolver.LookupHost // tests replace it

// checkNames says for each name of this machine whether its DNS record is there and leads here, and returns how many do not. address is
// empty or a name when this machine's own is not known; automatic is whether Paperboat makes the records at a DNS company.
func checkNames(ctx context.Context, hosts []string, address string, automatic bool, lookup func(context.Context, string) ([]string, error), out io.Writer) (problems int) {
	own, ownErr := netip.ParseAddr(address)
	for _, host := range hosts {
		found, err := lookup(ctx, host)
		here := slices.ContainsFunc(found, func(a string) bool {
			ip, err := netip.ParseAddr(a)
			return err == nil && ip.Unmap() == own.Unmap()
		})
		if missing := (*net.DNSError)(nil); errors.As(err, &missing) && missing.IsNotFound || err == nil && len(found) == 0 {
			problems++
			if automatic {
				fmt.Fprintf(out, "FIX  %s has no DNS record. Paperboat makes it itself: pbh logs server says what your DNS company answers\n", host)
			} else {
				fmt.Fprintf(out, "FIX  %s has no DNS record. Add one at your DNS company that points at this machine's public address\n", host)
			}
		} else if err != nil {
			problems++
			fmt.Fprintf(out, "FIX  %s could not be looked up: %v\n", host, err)
		} else if ownErr == nil && !here {
			problems++
			elsewhere := "Change that record at your DNS company"
			if automatic {
				elsewhere = "Paperboat never changes a record it did not make: delete that one at your DNS company"
			}
			fmt.Fprintf(out, "FIX  %s leads to %s, not to this machine (%s). %s\n", host, strings.Join(found, ", "), own, elsewhere)
		} else {
			fmt.Fprintf(out, "ok   %s leads to %s\n", host, strings.Join(found, ", "))
		}
	}
	return problems
}

// fix is what to do on a machine with a node alone, or with the server beside it, where pbh install is refused and pbh apply
// leaves the host's network as it is.
func (d doctorDeps) fix(node, server string) string {
	if d.ownServer {
		return server
	}
	return node
}

// runDoctor checks what an edge with public ports needs from its host and names the first thing missing.
func runDoctor(ctx context.Context, c selfhost.Config, d doctorDeps, out io.Writer) error {
	tunnel := false
	for _, component := range c.Components {
		tunnel = tunnel || component.Capability == "tunnel"
	}
	problems := 0
	report := func(ok bool, good, bad string) {
		if ok {
			fmt.Fprintln(out, "ok   "+good)
			return
		}
		problems++
		fmt.Fprintln(out, "FIX  "+bad)
	}
	if !tunnel {
		fmt.Fprintln(out, "This installation does not serve tunnels; public tunnel ports need no host setup.")
		listeners(ctx, c, d, false, out, report)
		return nil
	}
	current, err := currentOutgoing(d.paths.proc)
	report(err == nil && current == outgoingRange, "outgoing port range is "+outgoingRange+", clear of the public range", fmt.Sprintf("outgoing port range is %q, so public tunnel ports %d-%d would collide with outgoing connections; %s", current, edgeports.PublicTCPMin, edgeports.PublicTCPMax, d.fix("run pbh install to move it to "+outgoingRange, "run sudo sysctl -w net.ipv4.ip_local_port_range=\""+outgoingRange+"\" and remove what overrides it in /etc/sysctl.conf or /etc/sysctl.d")))
	rules := hostFirewallRules(c)
	kinds := detectFirewalls(ctx, d.run)
	if len(kinds) == 0 {
		report(true, "host firewall (none active) lets "+rulesText(rules)+" in", "")
	}
	for _, kind := range kinds {
		report(firewallRulePresent(ctx, d.run, kind, rules), "host firewall ("+kind+") lets "+rulesText(rules)+" in", "the "+kind+" host firewall does not allow "+rulesText(rules)+"; "+d.fix("run pbh install to add the rule", "add the rule by hand"))
	}
	report(edgeGuardPresent(ctx, d.run), "per-address connection limits are on (nftables table "+edgeGuardTable+")", "per-address connection limits are off; install nftables and "+d.fix("run pbh install", "run pbh restart"))
	nonce := probeNonce()
	port, stop, err := d.listen(nonce)
	if err != nil {
		return fmt.Errorf("%w: %w", commandError("could not open a test port in "+publicRange+" on this host"), err)
	}
	defer stop()
	for _, transport := range []string{"tcp", "udp"} {
		name := fmt.Sprintf("test port %d/%s", port, transport)
		result, err := d.probe(ctx, transport, port, nonce)
		if err != nil {
			report(false, "", "the control plane could not check "+name+" ("+shown(err)+"); check the node is claimed and the service runs, then rerun pbh doctor")
			continue
		}
		report(result.Reachable, d.open(name), reachabilityAdvice(name, result.Detail, rules, d.fix("run pbh install to open "+rulesText(rules)+" (or add the rule by hand)", "add "+rulesText(rules)+" by hand")))
	}
	listeners(ctx, c, d, true, out, report)
	state, err := d.ingress(ctx, c.EndpointHost)
	if err != nil {
		report(false, "", "could not read the endpoint host status from the control plane ("+shown(err)+"); check the node is claimed and the service runs, then rerun pbh doctor")
	} else {
		report(state.Verified, "the control plane verified "+c.EndpointHost+" reaches this node", ingressAdvice(c.EndpointHost, state.Reason))
	}
	if d.ownServer {
		fmt.Fprintln(out, cloudFirewall(c))
	}
	if problems > 0 {
		return problemsFound(problems)
	}
	return nil
}

// listeners reports every edge and relay listener of c: probed from the control plane when canProbe (the
// probe needs the tunnel component's credential) and the probe accepts the port, otherwise a skip line.
func listeners(ctx context.Context, c selfhost.Config, d doctorDeps, canProbe bool, out io.Writer, report func(ok bool, good, bad string)) {
	for _, component := range c.Components {
		for _, p := range nodePorts(component) {
			name := fmt.Sprintf("%s %d (%s)", strings.ToUpper(p.transport), p.port, p.service)
			if p.skip == "" && !canProbe {
				p.skip = "only an installation with a tunnel component can ask the control plane to probe"
			}
			if p.skip != "" {
				fmt.Fprintf(out, "skip %s: %s; make sure inbound %s %d is allowed\n", name, p.skip, strings.ToUpper(p.transport), p.port)
				continue
			}
			result, err := d.probe(ctx, p.transport, p.port, "")
			if err != nil {
				report(false, "", "the control plane could not check "+name+" ("+shown(err)+"); check the node is claimed and the service runs, then rerun pbh doctor")
				continue
			}
			report(result.Reachable, d.open(name), nodePortAdvice(name, p.transport, p.port, component.Capability, result.Detail))
		}
	}
}

type nodePort struct {
	transport string
	port      int
	service   string // what listens there, for the report
	skip      string // why the control plane cannot probe it; "" when it can
}

// nodePorts lists every listener of component: its TCP port (probed in edgeports.NodeMin-NodeMax), the
// relay's STUN on UDP at its TCP port (probed only at edgeports.RelayWSS) and its QUIC port (never probed:
// the control plane sends no QUIC). What the probe does not accept comes back with a skip reason.
func nodePorts(component selfhost.Component) []nodePort {
	var ports []nodePort
	if component.TCPPort > 0 {
		p := nodePort{"tcp", component.TCPPort, component.Capability, ""}
		if p.port < edgeports.NodeMin || p.port > edgeports.NodeMax {
			p.skip = fmt.Sprintf("the control plane probes only TCP %d-%d", edgeports.NodeMin, edgeports.NodeMax)
		}
		ports = append(ports, p)
		if component.Capability == "relay" {
			stun := nodePort{"udp", component.TCPPort, "relay STUN", ""}
			if stun.port != edgeports.RelayWSS {
				stun.skip = fmt.Sprintf("the control plane probes STUN only on UDP %d", edgeports.RelayWSS)
			}
			ports = append(ports, stun)
		}
	}
	if component.QUICPort > 0 {
		ports = append(ports, nodePort{"udp", component.QUICPort, component.Capability + " QUIC", "the control plane does not send QUIC"})
	}
	return ports
}

// nodePortAdvice describes what the control plane saw on an edge or relay port and the usual fix.
func nodePortAdvice(name, transport string, port int, capability, detail string) string {
	prefix := name + " is not reachable from the control plane: "
	rule := strings.ToUpper(transport) + " " + strconv.Itoa(port)
	switch detail {
	case "timeout":
		return prefix + "timed out, usually a cloud firewall drop; allow inbound " + rule + " from anywhere (security group, security list or VPC firewall)"
	case "refused":
		return prefix + "connection refused; nothing listens on that port. Run pbh logs " + partOf(capability) + " to see why"
	case "unreachable":
		return prefix + "rejected by the network (unreachable), usually the host firewall or routing; see the host firewall check above, or allow inbound " + rule + " by hand"
	case "not_public":
		return prefix + "the registered endpoint host does not resolve to a public address; point its DNS record at this machine's public IP address"
	default:
		return prefix + "check result '" + detail + "'; verify the endpoint host and firewalls"
	}
}

// partOf is the part of this machine that runs a capability: the edge is stored as "tunnel".
func partOf(capability string) string {
	if capability == "tunnel" {
		return "edge"
	}
	return capability
}

// reachabilityAdvice turns what the control plane saw into the rule that is missing.
func reachabilityAdvice(name, detail string, rules []firewallRule, openHost string) string {
	prefix := name + " is not reachable from the control plane: "
	switch detail {
	case "timeout":
		return prefix + "timed out, usually a cloud firewall drop; add " + cloudRule(rules) + " (security group, security list or VPC firewall)"
	case "unreachable":
		return prefix + "rejected by the network (unreachable), usually this host's firewall or routing; " + openHost
	case "refused":
		return prefix + "the host answered but nothing listened; another firewall layer or a port forward is in the way"
	case "nonce_mismatch":
		return prefix + "something else answered on that port; check for a proxy or NAT in front of this host"
	case "not_public":
		return prefix + "the registered endpoint host does not resolve to a public address; point its DNS record at this machine's public IP address"
	default:
		return prefix + "check result '" + detail + "'; verify the endpoint host and firewalls"
	}
}

// ingressAdvice turns what this host sees at the endpoint host into the one fix that is missing.
func ingressAdvice(host, reason string) string {
	prefix := "the control plane has not verified " + host + ": "
	switch reason {
	case "unresolved":
		return prefix + "the name does not resolve; add an A/AAAA record for it that points at this node"
	case "unreachable":
		return prefix + "TCP 443 on it cannot be reached; point its DNS record at this node and open TCP 443 (host firewall and cloud security group)"
	case "identity_mismatch":
		return prefix + "the address answers, but not as this node; its DNS record points at another machine, or a proxy or TLS terminator sits in front of port 443"
	default:
		return prefix + "this host reaches itself there, but the control plane has not checked yet; wait a minute, then rerun pbh doctor"
	}
}

func probeNonce() string {
	nonce := make([]byte, 24)
	_, _ = rand.Read(nonce) // never fails
	return base64.RawURLEncoding.EncodeToString(nonce)
}

// reportPorts does this host's part of the console's port check: what only it can see (its own firewall), and with tunnels a test
// connection from outside to one free port of the range their ports are taken from.
func reportPorts(ctx context.Context, dir string, node *containers.UpdateNode, tunnels bool) error {
	c, err := selfhost.ReadConfig(dir)
	if err != nil {
		return err
	}
	var report containers.PortReport
	for _, kind := range detectFirewalls(ctx, execCommander) {
		if !firewallRulePresent(ctx, execCommander, kind, hostFirewallRules(c)) {
			report.Firewall = kind
			break
		}
	}
	if tunnels {
		nonce := probeNonce()
		port, stop, err := listenTestPort(nonce)
		if err != nil {
			return err
		}
		defer stop()
		for transport, state := range map[string]*string{"tcp": &report.TCPRange, "udp": &report.UDPRange} {
			seen, err := containers.ProbePort(ctx, dir, transport, port, nonce)
			switch {
			case err != nil: // not looked at; the report still carries the rest
				fmt.Fprintf(os.Stderr, "port check of %s %d failed: %s\n", transport, port, shown(err))
			case seen.Reachable:
				*state = "open"
			case seen.Detail == "not_public": // Paperboat has not found the way in yet: nothing was looked at
			default:
				*state = "closed"
			}
		}
	}
	return node.ReportPorts(ctx, report)
}

// listenTestPort opens a listener on a free port in the public range over TCP and UDP. It answers
// every connection, and every packet that carries nonce, with nonce, so the control plane can tell this host from anything else on the path.
func listenTestPort(nonce string) (int, func(), error) {
	span := big.NewInt(int64(edgeports.PublicTCPMax - edgeports.PublicTCPMin + 1))
	var lastErr error
	for range 100 {
		offset, err := rand.Int(rand.Reader, span)
		if err != nil {
			return 0, nil, err
		}
		port := edgeports.PublicTCPMin + int(offset.Int64())
		listener, err := net.Listen("tcp", net.JoinHostPort("", strconv.Itoa(port)))
		if err != nil {
			lastErr = err
			continue
		}
		packets, err := net.ListenPacket("udp", net.JoinHostPort("", strconv.Itoa(port)))
		if err != nil {
			_ = listener.Close()
			lastErr = err
			continue
		}
		go func() {
			got := make([]byte, len(nonce)+1)
			for {
				n, from, err := packets.ReadFrom(got)
				if err != nil {
					return
				}
				if string(got[:n]) == nonce {
					_, _ = packets.WriteTo(got[:n], from)
				}
			}
		}()
		go func() {
			for {
				connection, err := listener.Accept()
				if err != nil {
					return
				}
				_ = connection.SetWriteDeadline(time.Now().Add(3 * time.Second))
				_, _ = io.WriteString(connection, nonce)
				_ = connection.Close()
			}
		}()
		return port, func() { _, _ = listener.Close(), packets.Close() }, nil
	}
	return 0, nil, lastErr
}
