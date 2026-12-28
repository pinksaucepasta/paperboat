package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/relay/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

// An edge serving public TCP and UDP tunnels needs three things from its host: an outgoing (ephemeral) port
// range clear of the public range, a host firewall that lets 443, the carrier and relay ports and the public range in, and (which
// pbh cannot change) a cloud firewall that does the same. pbh sets up the first two on install and
// serve, removes exactly what it added on uninstall, and names the third. It also applies the
// per-address connection limits (edge_guard.go).

const (
	sysctlPath        = "/etc/sysctl.d/90-paperboat-edge.conf"
	udpSysctlPath     = "/etc/sysctl.d/90-paperboat-edge-udp.conf"
	outgoingProcPath  = "/proc/sys/net/ipv4/ip_local_port_range"
	hostnetRecordFile = "hostnet.json"
	edgeGuardFile     = "edge-guard.nft"
	firewallComment   = "paperboat-edge"
	// udpBufferBytes is the socket buffer quic-go asks for (7 MiB); the kernel caps a socket at net.core.rmem_max/wmem_max.
	udpBufferBytes = 7 << 20
)

// udpBufferKeys are the host limits behind udpBufferBytes.
var udpBufferKeys = []string{"net.core.rmem_max", "net.core.wmem_max"}

// hostPaths are the files pbh reads and writes; tests point them at a temp directory.
type hostPaths struct {
	sysctl, udp, proc, record, guard string
	// office is true beside the server: people behind one address then also have the console and their computers' pb open here.
	office bool
}

func defaultHostPaths(stateDir string) hostPaths {
	return hostPaths{sysctl: sysctlPath, udp: udpSysctlPath, proc: outgoingProcPath, record: filepath.Join(stateDir, hostnetRecordFile), guard: filepath.Join(stateDir, edgeGuardFile), office: containers.ServerInstalled(stateDir)}
}

// commander runs one host command and returns its combined output.
type commander func(ctx context.Context, name string, args ...string) (string, error)

func execCommander(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := localeC(exec.CommandContext(ctx, name, args...)).CombinedOutput()
	return string(out), err
}

// localeC runs a command with the C locale: ufw, firewall-cmd, iptables, nft and ip translate their output, and
// pbh reads it ("Rule added", "Status: active", "yes").
func localeC(cmd *exec.Cmd) *exec.Cmd {
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANGUAGE=C")
	return cmd
}

// hostnetRecord is what pbh changed, kept so uninstall removes exactly that.
type hostnetRecord struct {
	// Firewalls are the filtering layers pbh opened ports in: ufw or firewalld alone, or iptables and/or nft (a host can
	// drop in both).
	Firewalls []string `json:"firewalls,omitempty"`
	Added     []string `json:"added,omitempty"`
	// Rules is what the firewall rules were built from, so a runtime-only firewall is re-opened with the same set.
	Rules            []firewallRule `json:"rules,omitempty"`
	SysctlWritten    bool           `json:"sysctl_written,omitempty"`
	PreviousOutgoing string         `json:"previous_outgoing,omitempty"`
	// PreviousUDP maps each UDP buffer limit pbh raised to the value it had before.
	PreviousUDP map[string]string `json:"previous_udp,omitempty"`
	Guard       bool              `json:"guard,omitempty"`
}

func readHostnetRecord(path string) (hostnetRecord, error) {
	var r hostnetRecord
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &r)
	}
	return r, err
}

func writeHostnetRecord(path string, r hostnetRecord) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

var (
	publicRange   = fmt.Sprintf("%d:%d", edgeports.PublicTCPMin, edgeports.PublicTCPMax)
	outgoingRange = fmt.Sprintf("%d %d", edgeports.OutgoingMin, edgeports.OutgoingMax)
)

// firewallRule is one inbound allow rule: a protocol and a port or a colon range.
type firewallRule struct {
	Proto string `json:"proto"`
	Ports string `json:"ports"`
}

// hostFirewallRules is what a node's host firewall must let in (edgeports.InboundRules), with ranges
// in the colon form the host firewalls take.
func hostFirewallRules(c selfhost.Config) []firewallRule {
	role := ""
	if len(c.Components) > 0 {
		role = installationMode(c)
	}
	var rules []firewallRule
	for _, r := range edgeports.InboundRules(role, claimPortOf(c.Listen)) {
		rules = append(rules, firewallRule{r.Protocol, strings.Replace(r.Ports, "-", ":", 1)})
	}
	return rules
}

// rulesText names the rules the way an operator adds them to a cloud firewall: "TCP 443, 7272-7275 and UDP 443".
func rulesText(rules []firewallRule) string {
	var parts []string
	for _, proto := range []string{"tcp", "udp"} {
		var ports []string
		for _, r := range rules {
			if r.Proto == proto {
				ports = append(ports, strings.Replace(r.Ports, ":", "-", 1))
			}
		}
		slices.SortFunc(ports, func(a, b string) int { return firstPort(a) - firstPort(b) })
		if len(ports) > 0 {
			parts = append(parts, strings.ToUpper(proto)+" "+strings.Join(ports, ", "))
		}
	}
	return strings.Join(parts, " and ")
}

func firstPort(ports string) int {
	first, _, _ := strings.Cut(ports, "-")
	n, _ := strconv.Atoi(first)
	return n
}

// cloudRule is the rule an operator adds to the cloud firewall, security group or security list.
func cloudRule(rules []firewallRule) string {
	return "allow inbound " + rulesText(rules) + " from 0.0.0.0/0 (and ::/0 for IPv6)"
}

// cloudFirewall is what to open in the cloud provider's own firewall. Paperboat checks it by connecting from the server: on the server's
// own machine that never passes the provider's firewall.
func cloudFirewall(c selfhost.Config) string {
	return "Your provider's own firewall can't be checked from this machine. If it has one (security group, security list, VPC firewall), " + cloudRule(hostFirewallRules(c)) + "."
}

// openPorts ends an installation: what the provider's firewall has to let in, for people to read on out.
func openPorts(c selfhost.Config, out io.Writer) string {
	ports, tunnels := map[string][]int{}, ""
	for _, r := range hostFirewallRules(c) {
		if port, err := strconv.Atoi(r.Ports); err == nil {
			ports[r.Proto] = append(ports[r.Proto], port)
		} else { // the public tunnel ports, the same for TCP and UDP
			tunnels = strings.Replace(r.Ports, ":", "-", 1)
		}
	}
	var text strings.Builder
	screenLine(&text, "Ports to open", dim(out, "Open these in your provider's firewall."))
	screenLine(&text, "", "TCP      "+portList(ports["tcp"]))
	screenLine(&text, "", "UDP      "+portList(ports["udp"]))
	if tunnels != "" {
		screenLine(&text, "", "Both     "+tunnels+"   "+dim(out, "For public TCP and UDP tunnels"))
	}
	screenLine(&text, "", "ICMP     all   "+dim(out, "Recommended: for ping, and IPv6 needs it"))
	screenLine(&text, "", "               "+dim(out, "for large packets"))
	return text.String()
}

// portList is in ascending order, neighbours joined: "443, 7273-7275".
func portList(ports []int) string {
	slices.Sort(ports)
	var parts []string
	for i := 0; i < len(ports); i++ {
		first := i
		for i+1 < len(ports) && ports[i+1] == ports[i]+1 {
			i++
		}
		part := strconv.Itoa(ports[first])
		if i > first {
			part += "-" + strconv.Itoa(ports[i])
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, ", ")
}

// claimPortOf is the TCP port of the claim listener address (edgeports.Claim by default).
func claimPortOf(listen string) int {
	_, p, err := net.SplitHostPort(listen)
	if n, e := strconv.Atoi(p); err == nil && e == nil {
		return n
	}
	return edgeports.Claim
}

// setupHostNetwork moves the outgoing port range clear of the public range and opens the host
// firewall, recording each change. It never touches the cloud firewall. A node without a tunnel keeps
// the outgoing range and skips the edge guard, which only serve public tunnel ports.
func setupHostNetwork(ctx context.Context, run commander, paths hostPaths, out io.Writer, c selfhost.Config) error {
	if err := edgeports.Check(); err != nil {
		return commandError("the public port range overlaps the host's outgoing port range; this pbh build is misconfigured")
	}
	tunnel := slices.ContainsFunc(c.Components, func(v selfhost.Component) bool { return v.Capability == "tunnel" })
	record, err := readHostnetRecord(paths.record)
	if err != nil {
		return fmt.Errorf("%w: %w", commandError("read pbh host network record failed"), err)
	}
	if tunnel {
		if err := setOutgoingRange(ctx, run, paths, &record, out); err != nil {
			_ = writeHostnetRecord(paths.record, record)
			return err
		}
	}
	if err := setUDPBuffers(ctx, run, paths, &record, out); err != nil {
		_ = writeHostnetRecord(paths.record, record)
		return err
	}
	detected := detectFirewalls(ctx, run)
	record.Firewalls = mergeStrings(record.Firewalls, detected) // an earlier kind stays listed so uninstall removes what it added
	if len(detected) > 0 {
		record.Rules = hostFirewallRules(c)
		for _, kind := range detected {
			added, err := firewallAdd(ctx, run, kind, record.Rules)
			record.Added = mergeStrings(record.Added, added)
			if err != nil {
				_ = writeHostnetRecord(paths.record, record)
				if own := commandError(""); errors.As(err, &own) { // it says itself which rule is in the way
					return err
				}
				return fmt.Errorf("%w: %w", commandError(fmt.Sprintf("opening the %s host firewall for %s failed; add the rule by hand or run this command again", kind, rulesText(record.Rules))), err)
			}
			fmt.Fprintf(out, "Host firewall (%s): %s open\n", kind, rulesText(record.Rules))
		}
	} else {
		fmt.Fprintln(out, "Host firewall: none")
	}
	if tunnel {
		if err := setupEdgeGuard(ctx, run, paths, &record, out); err != nil {
			_ = writeHostnetRecord(paths.record, record)
			return err
		}
	}
	return writeHostnetRecord(paths.record, record)
}

func mergeStrings(a, b []string) []string {
	for _, s := range b {
		found := false
		for _, have := range a {
			found = found || have == s
		}
		if !found {
			a = append(a, s)
		}
	}
	return a
}

// setOutgoingRange makes net.ipv4.ip_local_port_range the range above the public one, in the running
// kernel and in a sysctl.d file so it survives a reboot. A later sysctl file that overrides it is named.
func setOutgoingRange(ctx context.Context, run commander, paths hostPaths, record *hostnetRecord, out io.Writer) error {
	current, err := currentOutgoing(paths.proc)
	if err != nil {
		return fmt.Errorf("%w: %w", commandError("could not read the host's outgoing port range"), err)
	}
	want := "net.ipv4.ip_local_port_range = " + outgoingRange + "\n"
	have, _ := os.ReadFile(paths.sysctl)
	if current == outgoingRange && string(have) == want {
		return nil
	}
	if record.PreviousOutgoing == "" && current != outgoingRange {
		record.PreviousOutgoing = current
	}
	if err := os.WriteFile(paths.sysctl, []byte(want), 0o644); err != nil {
		return fmt.Errorf("%w: %w", commandError("could not write "+paths.sysctl+"; run this command again"), err)
	}
	record.SysctlWritten = true
	if _, err := run(ctx, "sysctl", "-w", "net.ipv4.ip_local_port_range="+outgoingRange); err != nil {
		return fmt.Errorf("%w: %w", commandError("could not apply the outgoing port range with sysctl"), err)
	}
	if after, err := currentOutgoing(paths.proc); err != nil || after != outgoingRange {
		return commandError(fmt.Sprintf("the outgoing port range is %q after pbh set %q; another sysctl setting overrides it (check /etc/sysctl.conf and /etc/sysctl.d), and public tunnel ports %d-%d would collide with outgoing connections", after, outgoingRange, edgeports.PublicTCPMin, edgeports.PublicTCPMax))
	}
	fmt.Fprintf(out, "Outgoing ports moved to %s\n", outgoingRange)
	return nil
}

// setUDPBuffers raises net.core.rmem_max and wmem_max to what quic-go asks for, in the running kernel and in a
// sysctl.d file. The edge's QUIC listeners cannot raise them (the container has no NET_ADMIN) and at the stock
// 208 KiB a single stream at 50 ms RTT loses packets and stalls (PR-06). A value already higher is left alone.
// The edge only sees the new limit on sockets it opens afterwards, so the edge is restarted after this runs.
func setUDPBuffers(ctx context.Context, run commander, paths hostPaths, record *hostnetRecord, out io.Writer) error {
	var file string
	for _, key := range udpBufferKeys {
		raw, err := run(ctx, "sysctl", "-n", key)
		if err != nil && strings.Contains(raw, "No such file or directory") {
			// A container's network namespace has no such file: nothing to tune, and nothing depends on it (QUIC works
			// with the kernel's default buffers, only slower on long paths). Every other failure stays fatal.
			fmt.Fprintf(out, "%s is not available here; the default stays\n", key)
			continue
		}
		have, convErr := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || convErr != nil {
			return fmt.Errorf("%w: %w", commandError("could not read "+key+" with sysctl"), errors.Join(err, convErr))
		}
		_, ours := record.PreviousUDP[key]
		if have >= udpBufferBytes && !ours {
			continue
		}
		if !ours {
			if record.PreviousUDP == nil {
				record.PreviousUDP = map[string]string{}
			}
			record.PreviousUDP[key] = strconv.Itoa(have)
		}
		file += fmt.Sprintf("%s = %d\n", key, udpBufferBytes)
		if have == udpBufferBytes {
			continue
		}
		if _, err := run(ctx, "sysctl", "-w", fmt.Sprintf("%s=%d", key, udpBufferBytes)); err != nil {
			return fmt.Errorf("%w: %w", commandError("could not raise "+key+" with sysctl; QUIC tunnels would be slow at long distances"), err)
		}
		fmt.Fprintf(out, "%s raised to %d\n", key, udpBufferBytes)
	}
	if file == "" {
		return nil
	}
	if err := os.WriteFile(paths.udp, []byte(file), 0o644); err != nil {
		return fmt.Errorf("%w: %w", commandError("could not write "+paths.udp+"; run this command again"), err)
	}
	return nil
}

func currentOutgoing(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(raw))
	if len(fields) != 2 {
		return "", errors.New("unexpected outgoing port range format")
	}
	return fields[0] + " " + fields[1], nil
}

// detectFirewalls names the host firewalls that are filtering inbound traffic: ufw or firewalld (front ends that own
// their rules), iptables, and nft; a host can drop in several layers, and an accept in one does not open another's
// drop, so a rule is needed in each. iptables is not listed beside a front end (its policy is the front end's).
func detectFirewalls(ctx context.Context, run commander) []string {
	var kinds []string
	front := false
	if out, err := run(ctx, "ufw", "status"); err == nil && strings.Contains(out, "Status: active") {
		kinds, front = []string{"ufw"}, true
	} else if out, err := run(ctx, "firewall-cmd", "--state"); err == nil && strings.TrimSpace(out) == "running" {
		kinds, front = []string{"firewalld"}, true
	}
	ipt := iptablesFilters(ctx, run)
	if ipt && !front {
		kinds = append(kinds, "iptables")
	}
	if out, err := run(ctx, "nft", "list", "ruleset"); err == nil && len(nftInputChains(out, ipt)) > 0 {
		kinds = append(kinds, "nft")
	}
	return kinds
}

// iptablesFilters reports whether iptables or ip6tables drops what it does not allow (a host can filter only IPv6).
func iptablesFilters(ctx context.Context, run commander) bool {
	for _, tool := range []string{"iptables", "ip6tables"} {
		if out, err := run(ctx, tool, "-S", "INPUT"); err == nil && inputFiltered(out) {
			return true
		}
	}
	return false
}

// inputFiltered reports whether an `iptables -S INPUT` listing drops what it does not allow.
func inputFiltered(listing string) bool {
	for _, line := range strings.Split(listing, "\n") {
		line = strings.TrimSpace(line)
		if line == "-P INPUT DROP" || line == "-P INPUT REJECT" || strings.HasPrefix(line, "-A INPUT -j REJECT") || strings.HasPrefix(line, "-A INPUT -j DROP") {
			return true
		}
	}
	return false
}

type nftChainRef struct{ family, table, chain string }

// xtablesChain is the INPUT chain iptables-nft keeps in its own "filter" table: iptables manages it (and cannot list
// a native nft rule inserted there), so it is handled through iptables, not nft.
func xtablesChain(family, table, chain string) bool {
	return (family == "ip" || family == "ip6") && table == "filter" && chain == "INPUT"
}

// nftTargetChains are the nft chains to put rules in: the iptables-nft chain is skipped only when iptables itself
// reports filtering (otherwise a native nft chain with that name is the host's only drop).
func nftTargetChains(ctx context.Context, run commander, ruleset string) []nftChainRef {
	return nftInputChains(ruleset, iptablesFilters(ctx, run))
}

// nftInputChains finds every filter base chain that hooks input with policy drop in the ip, ip6 and inet families
// (arp and bridge chains do not take tcp/udp rules): a host can filter IPv4 and IPv6 in separate tables, and a
// rule in only one of them leaves the other family closed.
func nftInputChains(ruleset string, skipXtables bool) []nftChainRef {
	var chains []nftChainRef
	var family, table, chain string
	for _, line := range strings.Split(ruleset, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		switch {
		case len(fields) >= 3 && fields[0] == "table":
			family, table, chain = fields[1], fields[2], ""
		case len(fields) >= 2 && fields[0] == "chain":
			chain = fields[1]
		case chain != "" && slices.Contains([]string{"ip", "ip6", "inet"}, family) && !(skipXtables && xtablesChain(family, table, chain)) && table != "firewalld" && strings.HasPrefix(strings.TrimSpace(line), "type filter hook input ") && strings.Contains(line, "policy drop"):
			chains = append(chains, nftChainRef{family, table, chain})
		}
	}
	return chains
}

// portsOf lists the ports of the rules that use proto, in the colon form ufw and iptables take.
func portsOf(rules []firewallRule, proto string) []string {
	var ports []string
	for _, r := range rules {
		if r.Proto == proto {
			ports = append(ports, r.Ports)
		}
	}
	return ports
}

// iptablesSpec is the one rule per protocol that allows its ports (multiport).
func iptablesSpec(proto string, ports []string) []string {
	return []string{"-p", proto, "-m", "multiport", "--dports", strings.Join(ports, ","), "-m", "comment", "--comment", firewallComment, "-j", "ACCEPT"}
}

// nftSpec is the rule that allows the ports of one protocol, after the nft insert/ chain/ table words.
func nftSpec(proto string, ports []string) []string {
	sorted := slices.Clone(ports) // nft lists a set in ascending order; the same order lets the rule be recognized again
	slices.SortFunc(sorted, func(a, b string) int { return portStart(a) - portStart(b) })
	return []string{proto, "dport", "{", strings.Replace(strings.Join(sorted, ", "), ":", "-", -1), "}", "accept", "comment", `"` + firewallComment + `"`}
}

func portStart(ports string) int {
	n, _, _ := strings.Cut(ports, ":")
	v, _ := strconv.Atoi(n)
	return v
}

// firewallAdd opens the rules and returns what it added (rules that were already
// there are not returned, so uninstall leaves them alone).
func firewallAdd(ctx context.Context, run commander, kind string, rules []firewallRule) ([]string, error) {
	var added []string
	switch kind {
	case "ufw":
		// `ufw allow` turns a matching DENY/LIMIT/REJECT rule into an allow ("Rule updated") and uninstall could not
		// put it back, so a conflict is reported before anything is changed.
		status, err := run(ctx, "ufw", "status")
		if err != nil {
			return added, err
		}
		for _, r := range rules {
			if spec := r.Ports + "/" + r.Proto; ufwConflict(status, spec) {
				return added, commandError(fmt.Sprintf("ufw has a rule for %s that is not an allow from anywhere; remove or change it first, pbh will not overwrite it", spec))
			}
		}
		for _, r := range rules {
			spec := r.Ports + "/" + r.Proto
			out, err := run(ctx, "ufw", "allow", spec)
			if err != nil {
				return added, err
			}
			if entry := ufwOwned(spec, out); entry != "" { // a row ufw did create is ours even if another was updated
				added = append(added, entry)
			}
			if ufwUpdated(out) {
				// The preflight keeps ufw from replacing a rule; if it did anyway, say so instead of ignoring a change
				// pbh cannot undo.
				return added, commandError(fmt.Sprintf("ufw updated an existing rule for %s instead of adding one (%q); check sudo ufw status numbered and restore it", spec, strings.TrimSpace(out)))
			}
		}
	case "firewalld":
		zones, err := firewalldZones(ctx, run)
		if err != nil {
			return added, err
		}
		reload := false
		for _, zone := range zones {
			for _, r := range rules {
				spec := strings.Replace(r.Ports, ":", "-", 1) + "/" + r.Proto
				if out, err := run(ctx, "firewall-cmd", "--permanent", "--zone="+zone, "--query-port="+spec); err == nil && strings.TrimSpace(out) == "yes" {
					// Configured already; a reload that failed earlier left it out of the running firewall.
					if live, err := run(ctx, "firewall-cmd", "--zone="+zone, "--query-port="+spec); err != nil || strings.TrimSpace(live) != "yes" {
						reload = true
					}
					continue
				}
				if _, err := run(ctx, "firewall-cmd", "--permanent", "--zone="+zone, "--add-port="+spec); err != nil {
					return added, err
				}
				added = append(added, zone+" "+spec)
				reload = true
			}
		}
		if reload {
			if _, err := run(ctx, "firewall-cmd", "--reload"); err != nil {
				return added, err
			}
		}
	case "iptables":
		for _, tool := range iptablesTools(ctx, run) {
			for _, proto := range []string{"tcp", "udp"} {
				spec := iptablesSpec(proto, portsOf(rules, proto))
				if _, err := run(ctx, tool, append([]string{"-C", "INPUT"}, spec...)...); err == nil {
					continue
				}
				if _, err := run(ctx, tool, append([]string{"-I", "INPUT", "1"}, spec...)...); err != nil {
					return added, err
				}
				added = append(added, tool+" "+strings.Join(spec, " "))
			}
		}
	case "nft":
		out, err := run(ctx, "nft", "list", "ruleset")
		if err != nil {
			return added, err
		}
		chains := nftTargetChains(ctx, run, out)
		if len(chains) == 0 {
			return added, errors.New("no nftables input chain with policy drop")
		}
		for _, c := range chains {
			listed, err := run(ctx, "nft", "list", "chain", c.family, c.table, c.chain)
			if err != nil {
				return added, err
			}
			for _, proto := range []string{"tcp", "udp"} {
				if nftRulePresent(listed, rules, proto) {
					continue
				}
				args := append([]string{"insert", "rule", c.family, c.table, c.chain}, nftSpec(proto, portsOf(rules, proto))...)
				if _, err := run(ctx, "nft", args...); err != nil {
					return added, err
				}
				if len(added) == 0 {
					added = append(added, "nft")
				}
			}
		}
	}
	return added, nil
}

// nftRulePresent reports whether the chain listing holds the paperboat rule for proto.
func nftRulePresent(listed string, rules []firewallRule, proto string) bool {
	want := strings.Join(nftSpec(proto, portsOf(rules, proto)), " ")
	for _, line := range strings.Split(listed, "\n") {
		line, _, _ = strings.Cut(line, " # handle ") // a rule with more conditions is not ours
		if strings.TrimSpace(line) == want {
			return true
		}
	}
	return false
}

// noIPv6Filtering recognizes ip6tables failing because the kernel has no IPv6 filter table.
func noIPv6Filtering(output string) bool {
	return strings.Contains(output, "Table does not exist") || strings.Contains(output, "Address family not supported")
}

// splitIptablesLine splits an `iptables -S` line into its arguments (false when a quote is left open), undoing the double quotes (and backslash
// escapes inside them) iptables puts around values with spaces, so a delete replays the exact arguments.
func splitIptablesLine(line string) ([]string, bool) {
	var args []string
	var current strings.Builder
	inQuote, started := false, false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case inQuote && c == '\\' && i+1 < len(line):
			i++
			current.WriteByte(line[i])
		case c == '"':
			inQuote, started = !inQuote, true
		case !inQuote && (c == ' ' || c == '\t'):
			if started {
				args = append(args, current.String())
				current.Reset()
				started = false
			}
		default:
			current.WriteByte(c)
			started = true
		}
	}
	if started {
		args = append(args, current.String())
	}
	return args, !inQuote
}

// firewalldZones names the zones public traffic enters: the zone of each interface with a default route, or the
// default zone for an interface bound to none. A rule added to another zone would leave the uplink closed.
func firewalldZones(ctx context.Context, run commander) ([]string, error) {
	out, err := run(ctx, "firewall-cmd", "--get-default-zone")
	if err != nil {
		return nil, err
	}
	def := strings.TrimSpace(out)
	var zones []string
	add := func(zone string) {
		if zone != "" && !slices.Contains(zones, zone) {
			zones = append(zones, zone)
		}
	}
	for _, iface := range publicInterfaces(ctx, run) {
		zone, err := run(ctx, "firewall-cmd", "--get-zone-of-interface="+iface)
		if zone = strings.TrimSpace(zone); err != nil || zone == "" || zone == "no zone" {
			zone = def
		}
		add(zone)
	}
	if len(zones) == 0 { // no uplink found: the default zone is where an unbound interface lands
		add(def)
	}
	return zones, nil
}

// ufwRule reads one row of `ufw status` (or `ufw status numbered` after its [N] prefix): the port/protocol spec, whether
// it is the IPv6 row, and whether it is a plain inbound ALLOW from anywhere (not DENY, OUT, FWD or limited to a source).
func ufwRule(line string) (spec string, v6, allowAnywhere bool) {
	line, _, _ = strings.Cut(line, "#")
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return "", false, false
	}
	spec, rest := fields[0], fields[1:]
	if rest[0] == "(v6)" {
		v6, rest = true, rest[1:]
	}
	if len(rest) < 2 || rest[0] != "ALLOW" {
		return spec, v6, false
	}
	rest = rest[1:]
	if rest[0] == "IN" {
		rest = rest[1:]
	}
	source := strings.Join(rest, " ")
	return spec, v6, (!v6 && source == "Anywhere") || (v6 && source == "Anywhere (v6)")
}

// ufwConflict reports whether `ufw status` has a rule for spec from anywhere whose action is not ALLOW: the same
// To and From with another action, which `ufw allow` would replace.
func ufwConflict(status, spec string) bool {
	for _, line := range strings.Split(status, "\n") {
		line, _, _ = strings.Cut(line, "#")
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != spec {
			continue
		}
		rest := fields[1:]
		v6 := rest[0] == "(v6)"
		if v6 {
			rest = rest[1:]
		}
		if len(rest) < 2 || rest[0] == "ALLOW" || !slices.Contains([]string{"DENY", "REJECT", "LIMIT"}, rest[0]) {
			continue
		}
		rest = rest[1:]
		if rest[0] == "IN" {
			rest = rest[1:]
		}
		if source := strings.Join(rest, " "); (!v6 && source == "Anywhere") || (v6 && source == "Anywhere (v6)") {
			return true
		}
	}
	return false
}

// ufwAllows reports whether `ufw status` lists an inbound ALLOW from anywhere for spec, for IPv4 or IPv6.
func ufwAllows(status, spec string, v6 bool) bool {
	for _, line := range strings.Split(status, "\n") {
		if s, isV6, ok := ufwRule(line); ok && s == spec && isV6 == v6 {
			return true
		}
	}
	return false
}

// ufwUpdated reports whether an `ufw allow` answer says it replaced a rule ("Rule updated", "Rules updated").
func ufwUpdated(output string) bool {
	return strings.Contains(strings.ToLower(output), "updated")
}

// ufwOwned says what pbh added for `ufw allow spec`: ufw answers per address family ("Rule added", "Rule added
// (v6)", "Skipping adding existing rule [(v6)]"). Both families new (or IPv6 off) is the plain spec; only one new
// family is "spec v4" or "spec v6", so uninstall removes just that row and not the administrator's other one.
func ufwOwned(spec, output string) string {
	var v4, v6 bool
	for _, line := range strings.Split(output, "\n") {
		switch strings.TrimSpace(line) {
		case "Rule added":
			v4 = true
		case "Rule added (v6)":
			v6 = true
		}
	}
	switch {
	case v4 && (v6 || !strings.Contains(output, "(v6)")):
		return spec
	case v4:
		return spec + " v4"
	case v6:
		return spec + " v6"
	}
	return ""
}

// ufwRemove undoes one ufwOwned entry. `ufw delete allow` removes both families, so a one-family entry deletes its
// row by number, looked up again after every delete because the numbers shift.
func ufwRemove(ctx context.Context, run commander, entry string) error {
	spec, family, single := strings.Cut(entry, " ")
	if !single {
		_, err := run(ctx, "ufw", "delete", "allow", spec)
		return err
	}
	for range 4 { // a spec has at most a few rows; the bound stops a listing that never changes
		out, err := run(ctx, "ufw", "status", "numbered")
		if err != nil {
			return err
		}
		number := ""
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "[") {
				continue
			}
			n, row, ok := strings.Cut(strings.TrimPrefix(line, "["), "]")
			if s, isV6, allow := ufwRule(row); ok && allow && s == spec && isV6 == (family == "v6") {
				number = strings.TrimSpace(n)
				break
			}
		}
		if number == "" {
			return nil
		}
		if _, err := run(ctx, "ufw", "--force", "delete", number); err != nil {
			return err
		}
	}
	return nil
}

// ownedIptablesRule reports whether an `iptables -S` rule is one pbh added: its --comment argument is exactly ours.
func ownedIptablesRule(fields []string) bool {
	for i := 0; i+1 < len(fields); i++ {
		if fields[i] == "--comment" && fields[i+1] == firewallComment {
			return true
		}
	}
	return false
}

type nftRuleRef struct{ family, table, chain, handle string }

// ownedNftRules finds the rules pbh added in every table and chain of an `nft -a list ruleset`: a tcp/udp dport
// rule whose comment is exactly ours.
func ownedNftRules(listing string) []nftRuleRef {
	var refs []nftRuleRef
	var family, table, chain string
	for _, line := range strings.Split(listing, "\n") {
		line = strings.TrimSpace(line)
		fields := strings.Fields(line)
		switch {
		case len(fields) >= 3 && fields[0] == "table":
			family, table, chain = fields[1], fields[2], ""
		case len(fields) >= 2 && fields[0] == "chain":
			chain = fields[1]
		case chain != "" && (strings.HasPrefix(line, "tcp dport ") || strings.HasPrefix(line, "udp dport ")) && strings.Contains(line, ` comment "`+firewallComment+`" # handle `):
			handle := strings.TrimSpace(line[strings.Index(line, "# handle ")+len("# handle "):])
			refs = append(refs, nftRuleRef{family, table, chain, handle})
		}
	}
	return refs
}

// iptablesTools lists iptables, plus ip6tables when IPv6 input is filtered too.
func iptablesTools(ctx context.Context, run commander) []string {
	tools := []string{"iptables"}
	if out, err := run(ctx, "ip6tables", "-S", "INPUT"); err == nil && inputFiltered(out) {
		tools = append(tools, "ip6tables")
	}
	return tools
}

// firewallRemove undoes firewallAdd for the rules recorded.
func firewallRemove(ctx context.Context, run commander, kind string, added []string) error {
	var errs []error
	switch kind {
	case "ufw":
		for _, entry := range added {
			if err := ufwRemove(ctx, run, entry); err != nil {
				errs = append(errs, err)
			}
		}
	case "firewalld":
		for _, entry := range added { // "<zone> <port/proto>", as firewallAdd recorded it
			zone, spec, _ := strings.Cut(entry, " ")
			if _, err := run(ctx, "firewall-cmd", "--permanent", "--zone="+zone, "--remove-port="+spec); err != nil {
				errs = append(errs, err)
			}
		}
		if len(added) > 0 {
			if _, err := run(ctx, "firewall-cmd", "--reload"); err != nil {
				errs = append(errs, err)
			}
		}
	case "iptables":
		// Found by comment, not by the record, so a rule the service re-added or a lost record cannot leave one behind.
		for _, tool := range []string{"iptables", "ip6tables"} {
			listed, err := run(ctx, tool, "-S", "INPUT")
			if err != nil {
				// A missing tool, or a kernel without IPv6 filtering, has nothing of ours; any other failure must
				// not look like success.
				if !errors.Is(err, exec.ErrNotFound) && !(tool == "ip6tables" && noIPv6Filtering(listed+err.Error())) {
					errs = append(errs, fmt.Errorf("list %s INPUT rules: %w", tool, err))
				}
				continue
			}
			for _, line := range strings.Split(listed, "\n") {
				fields, ok := splitIptablesLine(line)
				if !ok {
					errs = append(errs, fmt.Errorf("%s -S INPUT: unbalanced quote in rule %q", tool, line))
					continue
				}
				if len(fields) < 3 || fields[0] != "-A" || fields[1] != "INPUT" || !ownedIptablesRule(fields) {
					continue
				}
				if _, err := run(ctx, tool, append([]string{"-D", "INPUT"}, fields[2:]...)...); err != nil {
					errs = append(errs, err)
				}
			}
		}
	case "nft":
		listed, err := run(ctx, "nft", "-a", "list", "ruleset")
		if err != nil {
			if !errors.Is(err, exec.ErrNotFound) {
				errs = append(errs, fmt.Errorf("list nftables rules: %w", err))
			}
			break
		}
		for _, r := range ownedNftRules(listed) {
			if _, err := run(ctx, "nft", "delete", "rule", r.family, r.table, r.chain, "handle", r.handle); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// reapplyHostFirewall re-adds a runtime-only rule (iptables, nft) and the edge guard after a reboot;
// the service calls it on every start. ufw and firewalld rules persist on their own.
func reapplyHostFirewall(ctx context.Context, run commander, paths hostPaths, out io.Writer) {
	record, err := readHostnetRecord(paths.record)
	if err != nil {
		return
	}
	for _, kind := range record.Firewalls {
		if kind != "iptables" && kind != "nft" {
			continue
		}
		if len(record.Rules) == 0 {
			fmt.Fprintf(out, "pbh: the host network record lists no firewall rules to re-open; run pbh doctor to see what is missing\n")
			break
		}
		// Rules the service recreates are pbh's, so uninstall must remove them too.
		added, err := firewallAdd(ctx, run, kind, record.Rules)
		if len(added) > 0 {
			record.Added = mergeStrings(record.Added, added)
			_ = writeHostnetRecord(paths.record, record)
		}
		if err != nil {
			fmt.Fprintf(out, "pbh: could not re-open the %s host firewall for %s: %v\n", kind, rulesText(record.Rules), err)
		}
	}
	if record.Guard {
		if skipped, err := applyEdgeGuard(ctx, run, paths); err != nil || skipped != "" {
			fmt.Fprintf(out, "pbh: could not re-apply the per-address connection limits (nftables table %s): %v%s\n", edgeGuardTable, err, skipped)
		}
	}
}

// removeHostNetwork undoes setupHostNetwork: the firewall rules pbh added, its sysctl file, and the
// outgoing range it replaced.
func removeHostNetwork(ctx context.Context, run commander, paths hostPaths, out io.Writer) error {
	record, err := readHostnetRecord(paths.record)
	if err != nil {
		return fmt.Errorf("%w: %w", commandError("read pbh host network record failed; nothing removed"), err)
	}
	var errs []error
	// iptables and nft rules are found by their comment whether or not the record lists them; ufw and
	// firewalld rules carry no comment, so those are removed from the record.
	kinds := record.Firewalls
	if len(kinds) == 0 {
		kinds = []string{"iptables", "nft"}
	}
	for _, kind := range kinds {
		if (kind == "ufw" || kind == "firewalld") && len(record.Added) == 0 {
			continue
		}
		if err := firewallRemove(ctx, run, kind, record.Added); err != nil {
			errs = append(errs, fmt.Errorf("remove %s rules: %w", kind, err))
		} else if len(record.Firewalls) > 0 {
			fmt.Fprintf(out, "Removed the %s host firewall rules pbh added.\n", kind)
		}
	}
	if record.Guard {
		if err := removeEdgeGuard(ctx, run); err != nil {
			errs = append(errs, fmt.Errorf("remove nftables table %s: %w", edgeGuardTable, err))
		} else {
			_ = os.Remove(paths.guard)
			fmt.Fprintln(out, "Removed the per-address connection limits.")
		}
	}
	if record.SysctlWritten {
		if err := os.Remove(paths.sysctl); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		} else if record.PreviousOutgoing != "" {
			if _, err := run(ctx, "sysctl", "-w", "net.ipv4.ip_local_port_range="+record.PreviousOutgoing); err != nil {
				errs = append(errs, fmt.Errorf("restore outgoing port range %s: %w", record.PreviousOutgoing, err))
			} else {
				fmt.Fprintf(out, "Outgoing port range restored to %s.\n", record.PreviousOutgoing)
			}
		}
	}
	if len(record.PreviousUDP) > 0 {
		if err := os.Remove(paths.udp); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
		for key, previous := range record.PreviousUDP {
			if _, err := run(ctx, "sysctl", "-w", key+"="+previous); err != nil {
				errs = append(errs, fmt.Errorf("restore %s=%s: %w", key, previous, err))
			}
		}
	}
	for _, path := range []string{paths.sysctl, paths.udp} { // pbh's own files, even when the record is gone
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%w: %w", commandError("could not remove every host network change pbh made; the record is kept so uninstall can be rerun"), errors.Join(errs...))
	}
	if err := os.Remove(paths.record); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// firewallRulePresent reports whether the rules firewallAdd installs are active now.
func firewallRulePresent(ctx context.Context, run commander, kind string, rules []firewallRule) bool {
	switch kind {
	case "ufw":
		out, err := run(ctx, "ufw", "status")
		if err != nil {
			return false
		}
		v6 := strings.Contains(out, "(v6)") // ufw adds the IPv6 rule itself when IPv6 is enabled
		for _, r := range rules {
			spec := r.Ports + "/" + r.Proto
			if !ufwAllows(out, spec, false) || (v6 && !ufwAllows(out, spec, true)) {
				return false
			}
		}
		return true
	case "firewalld":
		zones, err := firewalldZones(ctx, run)
		if err != nil {
			return false
		}
		for _, zone := range zones { // what is live, not only what is configured
			for _, r := range rules {
				spec := strings.Replace(r.Ports, ":", "-", 1) + "/" + r.Proto
				if out, err := run(ctx, "firewall-cmd", "--zone="+zone, "--query-port="+spec); err != nil || strings.TrimSpace(out) != "yes" {
					return false
				}
			}
		}
		return true
	case "iptables":
		for _, tool := range iptablesTools(ctx, run) {
			for _, proto := range []string{"tcp", "udp"} {
				if _, err := run(ctx, tool, append([]string{"-C", "INPUT"}, iptablesSpec(proto, portsOf(rules, proto))...)...); err != nil {
					return false
				}
			}
		}
		return true
	case "nft":
		out, err := run(ctx, "nft", "list", "ruleset")
		chains := nftTargetChains(ctx, run, out)
		if err != nil || len(chains) == 0 {
			return false
		}
		for _, c := range chains {
			listed, err := run(ctx, "nft", "list", "chain", c.family, c.table, c.chain)
			if err != nil || !nftRulePresent(listed, rules, "tcp") || !nftRulePresent(listed, rules, "udp") {
				return false
			}
		}
		return true
	}
	return false
}
