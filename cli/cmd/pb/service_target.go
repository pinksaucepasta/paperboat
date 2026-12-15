package main

import (
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// maxPortRanges is the most ranges one service may declare (CONTRACT §1).
const maxPortRanges = 32

// serviceTarget is what a user named to publish: one of the machine's own ports, a LAN host or a LAN CIDR.
type serviceTarget struct {
	kind   string
	port   int
	target string // host: IP literal or DNS name; subnet: canonical CIDR
}

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// parseServiceTarget tells a port, an IP, a host name and a CIDR apart. The server stays the judge of
// blocked ranges and prefix lengths; this only refuses what can never be a target.
func parseServiceTarget(value string) (serviceTarget, error) {
	value = strings.TrimSpace(value)
	if number, err := strconv.Atoi(value); err == nil {
		if number < 1 || number > 65535 {
			return serviceTarget{}, localArgumentError("a port is a number from 1 to 65535")
		}
		return serviceTarget{kind: api.ServiceKindPort, port: number}, nil
	}
	if strings.Contains(value, "/") {
		prefix, err := netip.ParsePrefix(value)
		if err != nil || prefix.Addr().Zone() != "" {
			return serviceTarget{}, localArgumentError("a network is an address and a prefix length such as 192.168.1.0/24")
		}
		return serviceTarget{kind: api.ServiceKindSubnet, target: prefix.Masked().String()}, nil
	}
	if addr, err := netip.ParseAddr(value); err == nil {
		if addr.Zone() != "" {
			return serviceTarget{}, localArgumentError("an IPv6 address with a zone (%name) cannot be published; use its plain address")
		}
		return serviceTarget{kind: api.ServiceKindHost, target: addr.Unmap().String()}, nil
	}
	host := strings.ToLower(strings.TrimSuffix(value, "."))
	labels := strings.Split(host, ".")
	last := labels[len(labels)-1]
	if len(labels) < 2 || last == "local" || last == "lan" || len(host) > 253 {
		return serviceTarget{}, localArgumentError("a host is an IP address or a full DNS name such as nas.example.test; single names and .local/.lan names are not published, so use the host's IP address (pb discover shows it)")
	}
	for _, label := range labels {
		if !dnsLabel.MatchString(label) {
			return serviceTarget{}, localArgumentError("a host is an IP address or a DNS name of letters, digits and hyphens, a port number, or a network such as 192.168.1.0/24")
		}
	}
	return serviceTarget{kind: api.ServiceKindHost, target: host}, nil
}

// canonicalPorts turns "all" or a list like "8000-8100, 22,80,81" into the sorted, merged form the server
// stores ("22,80-81,8000-8100").
func canonicalPorts(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "all" {
		return value, nil
	}
	var ranges [][2]int
	for _, item := range strings.Split(value, ",") {
		low, high, found := strings.Cut(strings.TrimSpace(item), "-")
		first, err := strconv.Atoi(strings.TrimSpace(low))
		last := first
		if err == nil && found {
			last, err = strconv.Atoi(strings.TrimSpace(high))
		}
		if err != nil || first < 1 || last > 65535 || first > last {
			return "", localArgumentError("--ports is all, or ports and ranges from 1 to 65535 such as 22,80,8000-8100")
		}
		ranges = append(ranges, [2]int{first, last})
	}
	sort.Slice(ranges, func(i, j int) bool { return ranges[i][0] < ranges[j][0] })
	merged := ranges[:1]
	for _, r := range ranges[1:] {
		if end := &merged[len(merged)-1]; r[0] <= end[1]+1 {
			end[1] = max(end[1], r[1])
		} else {
			merged = append(merged, r)
		}
	}
	if len(merged) > maxPortRanges {
		return "", localArgumentError(fmt.Sprintf("--ports allows at most %d ranges; use all or merge them", maxPortRanges))
	}
	parts := make([]string, len(merged))
	for i, r := range merged {
		parts[i] = strconv.Itoa(r[0])
		if r[1] != r[0] {
			parts[i] += "-" + strconv.Itoa(r[1])
		}
	}
	return strings.Join(parts, ","), nil
}

// portSetHas reports whether a canonical port set ("all" or "22,80-81") includes port.
func portSetHas(set string, port int) bool {
	if set == "all" {
		return true
	}
	for _, item := range strings.Split(set, ",") {
		low, high, found := strings.Cut(item, "-")
		first, _ := strconv.Atoi(low)
		last := first
		if found {
			last, _ = strconv.Atoi(high)
		}
		if port >= first && port <= last {
			return true
		}
	}
	return false
}

// serviceLabel makes a DNS label of free text: lowercase letters, digits and single hyphens, at most 63
// characters, "" when nothing is left.
func serviceLabel(text string) string {
	var out strings.Builder
	for _, r := range strings.ToLower(text) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			out.WriteRune(r)
		} else if out.Len() > 0 && !strings.HasSuffix(out.String(), "-") {
			out.WriteByte('-')
		}
	}
	label := strings.Trim(out.String(), "-")
	if len(label) > 63 {
		label = strings.TrimRight(label[:63], "-")
	}
	return label
}

// defaultServiceName is the name published without --name (CONTRACT §6): the first name the neighbour
// announced, else host-<last octet> or net-<a>-<b>-<c>-<d>-<length>. An all-digit label means a port, so it
// never stands alone.
func defaultServiceName(t serviceTarget, hints []string) string {
	for _, hint := range hints {
		label, _, _ := strings.Cut(strings.TrimSuffix(hint, "."), ".")
		if label = serviceLabel(label); label != "" && !allDigits(label) {
			return label
		}
	}
	if t.kind == api.ServiceKindSubnet {
		addr, length, _ := strings.Cut(t.target, "/")
		return serviceLabel("net-" + addr + "-" + length)
	}
	if addr, err := netip.ParseAddr(t.target); err == nil {
		bytes := addr.AsSlice()
		return "host-" + strconv.Itoa(int(bytes[len(bytes)-1]))
	}
	if label := serviceLabel(strings.SplitN(t.target, ".", 2)[0]); label != "" && !allDigits(label) {
		return label
	}
	return "host"
}

func allDigits(s string) bool { return strings.Trim(s, "0123456789") == "" }
