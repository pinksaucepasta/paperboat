package main

import (
	"errors"
	"net/netip"
	"strconv"
	"strings"

	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// serviceTarget is what a user named to publish: one of the machine's own ports, a LAN host or a LAN subnet.
type serviceTarget struct {
	kind   string
	port   int
	target string // host: IP literal or DNS name; subnet: canonical CIDR
}

// parseServiceTarget reads a port, an IP address, a host name or a subnet (192.168.1.7/24 means its range).
func parseServiceTarget(value string) (serviceTarget, error) {
	value = strings.TrimSpace(value)
	if prefix, err := netip.ParsePrefix(value); err == nil {
		value = prefix.Masked().String()
	}
	kind, port, target, err := wire.ParseTarget(value)
	switch {
	case errors.Is(err, wire.ErrTargetRefused):
		return serviceTarget{}, localArgumentError("this target is never published: use the host's address on its network (pb discover shows it) or its full DNS name; loopback, link-local and cloud metadata addresses, and single, .local and .lan names, are refused")
	case err != nil && strings.Contains(value, "/"):
		return serviceTarget{}, localArgumentError("a subnet is an address and a prefix length from /16 to /32, such as 192.168.1.0/24 (IPv6: /48 to /128)")
	case err != nil:
		return serviceTarget{}, localArgumentError("say a port from 1 to 65535, an IP address, a DNS name such as nas.example.test, or a subnet such as 192.168.1.0/24")
	}
	return serviceTarget{kind: kind, port: port, target: target}, nil
}

// canonicalPorts reads a --ports list ("8000-8100, 22") into the form the server stores ("22,8000-8100").
func canonicalPorts(value string) (string, error) {
	ports, err := wire.CanonicalPorts(strings.ReplaceAll(value, " ", ""))
	if err != nil || ports == "" {
		return "", localArgumentError("ports are numbers and ranges from 1 to 65535 such as 22,80,8000-8100, at most " + strconv.Itoa(wire.MaxServicePorts) + " ports in " + strconv.Itoa(wire.MaxPortRanges) + " ranges")
	}
	return ports, nil
}

// serviceClients are ready-made commands for well-known ports, %a the address: the order they are shown in. The console
// and the phone show the same ones.
var serviceClients = []struct {
	port    int
	command string
}{
	{22, "ssh user@%a"},
	{5432, "psql -h %a -U postgres"},
	{3306, "mysql -h %a -u root -p"},
	{6379, "redis-cli -h %a"},
	{27017, "mongosh mongodb://%a"},
	{445, "open smb://%a"},
	{3389, "open rdp://%a"},
	{5900, "open vnc://%a"},
	{1883, "mosquitto_sub -h %a -t '#'"},
}

// webServicePorts open in a browser.
var webServicePorts = []int{80, 443, 3000, 5000, 5001, 8000, 8080, 8123, 8443, 8888, 9000, 32400}

// connectLines are ready-to-run commands and URLs for a LAN host's local address, by the ports it has.
func connectLines(address, ports string) []string {
	var lines []string
	for _, client := range serviceClients {
		if portSetHas(ports, client.port) {
			lines = append(lines, strings.ReplaceAll(client.command, "%a", address))
		}
	}
	for _, port := range webServicePorts {
		if portSetHas(ports, port) {
			scheme := "http"
			if port == 443 || port == 8443 || port == 5001 {
				scheme = "https"
			}
			lines = append(lines, "open "+scheme+"://"+address+":"+strconv.Itoa(port))
		}
	}
	return lines
}

// portSetHas reports whether a canonical port set ("22,80-81"; "" is none yet) includes port.
func portSetHas(set string, port int) bool {
	for item := range strings.SplitSeq(set, ",") {
		low, high, found := strings.Cut(item, "-")
		first, _ := strconv.Atoi(low)
		last := first
		if found {
			last, _ = strconv.Atoi(high)
		}
		if first > 0 && port >= first && port <= last {
			return true
		}
	}
	return false
}

// defaultServiceName is the name published without --name: what the host announced, else one made of the target.
func defaultServiceName(t serviceTarget, hints []string) string {
	return wire.DefaultName(t.kind, t.target, hints)
}
