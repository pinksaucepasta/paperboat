// Copyright (c) 2022-2026 NetBird GmbH & AUTHORS
// SPDX-License-Identifier: BSD-3-Clause (see LICENSE in this directory)
//
// Ported from github.com/netbirdio/netbird client/anonymize/anonymize.go at 8397bed4afff8b2e554f8d6ccc5d5f6684972967.
// Changed: the one domain kept readable is configuration (the build's API address, see NewRedactor). Only the default
// level is ported: nothing selected the strict level, so it, AnonymizeUDPAddr and AnonymizeRoute are left out.
package anonymize

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

const anonTLD = ".domain"

var (
	macColonRegex = lazyre.New(`\b[0-9a-fA-F]{2}(?::[0-9a-fA-F]{2}){5}\b`)
	macDashRegex  = lazyre.New(`\b[0-9a-fA-F]{2}(?:-[0-9a-fA-F]{2}){5}\b`)
)

type Anonymizer struct {
	ipAnonymizer     map[netip.Addr]netip.Addr
	domainAnonymizer map[string]string
	// domainOrder caches the keys of domainAnonymizer sorted longest-first
	// for AnonymizeString; it is rebuilt when the map gains entries.
	domainOrder     []string
	macAnonymizer   map[string]string
	macCounter      uint32
	currentAnonIPv4 netip.Addr
	currentAnonIPv6 netip.Addr
	startAnonIPv4   netip.Addr
	startAnonIPv6   netip.Addr

	// keptDomain and the names under it stay readable; empty keeps none.
	keptDomain string

	domainKeyRegex *regexp.Regexp
}

func DefaultAddresses() (netip.Addr, netip.Addr) {
	// 198.51.100.0 (RFC 5737 TEST-NET-2), 2001:db8:ffff:: (RFC 3849 documentation, last /48)
	// The old start 100:: (discard, RFC 6666) is now used for fake IPs on Android.
	return netip.AddrFrom4([4]byte{198, 51, 100, 0}), netip.MustParseAddr("2001:db8:ffff::")
}

func NewAnonymizer(startIPv4, startIPv6 netip.Addr) *Anonymizer {
	return &Anonymizer{
		ipAnonymizer:     map[netip.Addr]netip.Addr{},
		domainAnonymizer: map[string]string{},
		macAnonymizer:    map[string]string{},
		currentAnonIPv4:  startIPv4,
		currentAnonIPv6:  startIPv6,
		startAnonIPv4:    startIPv4,
		startAnonIPv6:    startIPv6,
		domainKeyRegex:   regexp.MustCompile(`\bdomain=([^\s,:"]+)`),
	}
}

func (a *Anonymizer) AnonymizeIP(ip netip.Addr) netip.Addr {
	// Normalize 4-in-6 addresses so ::ffff:192.168.1.1 classifies and maps
	// like 192.168.1.1.
	ip = ip.Unmap()

	if ip.IsLoopback() ||
		ip.IsUnspecified() ||
		ip.IsMulticast() ||
		isWellKnown(ip) ||
		a.isInAnonymizedRange(ip) {

		return ip
	}

	if isInternal(ip) {
		return ip
	}

	if _, ok := a.ipAnonymizer[ip]; !ok {
		a.ipAnonymizer[ip] = a.nextAnonIP(ip)
	}
	return a.ipAnonymizer[ip]
}

func (a *Anonymizer) nextAnonIP(ip netip.Addr) netip.Addr {
	if ip.Is4() {
		anon := a.currentAnonIPv4
		a.currentAnonIPv4 = a.currentAnonIPv4.Next()
		return anon
	}
	anon := a.currentAnonIPv6
	a.currentAnonIPv6 = a.currentAnonIPv6.Next()
	return anon
}

// AnonymizeMAC replaces a MAC address with a consistent placeholder from the
// locally administered range starting at 02:00:00:00:00:01. Broadcast, multicast, all-zero, and already assigned
// placeholder addresses are preserved. The colon and dash spellings of the
// same address share one placeholder; the output keeps the input's separator.
func (a *Anonymizer) AnonymizeMAC(mac string) string {
	hw, err := net.ParseMAC(mac)
	if err != nil || len(hw) != 6 {
		return mac
	}

	if isWellKnownMAC(hw) || a.isAnonymizedMAC(hw) {
		return mac
	}

	key := hw.String()
	anon, ok := a.macAnonymizer[key]
	if !ok {
		a.macCounter++
		anon = fmt.Sprintf("02:00:00:%02x:%02x:%02x", byte(a.macCounter>>16), byte(a.macCounter>>8), byte(a.macCounter))
		a.macAnonymizer[key] = anon
	}

	if strings.Contains(mac, "-") {
		anon = strings.ReplaceAll(anon, ":", "-")
	}
	return anon
}

// isAnonymizedMAC reports whether hw is a placeholder this anonymizer already
// handed out, so a second pass over anonymized output leaves it unchanged.
func (a *Anonymizer) isAnonymizedMAC(hw net.HardwareAddr) bool {
	if hw[0] != 0x02 || hw[1] != 0 || hw[2] != 0 {
		return false
	}
	value := uint32(hw[3])<<16 | uint32(hw[4])<<8 | uint32(hw[5])
	return value <= a.macCounter
}

// isInAnonymizedRange checks if an IP is within the range of already assigned anonymized IPs
func (a *Anonymizer) isInAnonymizedRange(ip netip.Addr) bool {
	if ip.Is4() {
		return inPoolRange(ip, a.startAnonIPv4, a.currentAnonIPv4)
	}
	return inPoolRange(ip, a.startAnonIPv6, a.currentAnonIPv6)
}

func (a *Anonymizer) AnonymizeIPString(ip string) string {
	// Handle CIDR notation (e.g. "2001:db8::/32")
	if prefix, err := netip.ParsePrefix(ip); err == nil {
		return a.AnonymizeIP(prefix.Addr()).String() + "/" + strconv.Itoa(prefix.Bits())
	}

	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}

	return a.AnonymizeIP(addr).String()
}

func (a *Anonymizer) AnonymizeDomain(domain string) string {
	baseDomain := domain
	hasDot := strings.HasSuffix(domain, ".")
	if hasDot {
		baseDomain = domain[:len(domain)-1]
	}

	if strings.HasSuffix(baseDomain, anonTLD) {
		return domain
	}

	// A reverse zone names an address prefix, so it follows the address rules,
	// which also keeps its digit labels intact.
	if zone, ok := a.anonymizeReverseZone(baseDomain); ok {
		return withTrailingDot(zone, hasDot)
	}

	if a.isKeptDomain(baseDomain) {
		return domain
	}

	parts := strings.Split(baseDomain, ".")
	if len(parts) < 2 {
		return domain
	}

	baseForLookup := parts[len(parts)-2] + "." + parts[len(parts)-1]

	anonymized, ok := a.domainAnonymizer[baseForLookup]
	if !ok {
		anonymizedBase := "anon-" + generateRandomString(5) + anonTLD
		a.domainAnonymizer[baseForLookup] = anonymizedBase
		anonymized = anonymizedBase
	}

	return withTrailingDot(strings.Replace(baseDomain, baseForLookup, anonymized, 1), hasDot)
}

func (a *Anonymizer) AnonymizeURI(uri string) string {
	u, err := url.Parse(uri)
	if err != nil {
		return uri
	}

	var anonymizedHost string
	if u.Opaque != "" {
		host, port, err := net.SplitHostPort(u.Opaque)
		if err == nil {
			anonymizedHost = net.JoinHostPort(a.AnonymizeDomain(host), port)
		} else {
			anonymizedHost = a.AnonymizeDomain(u.Opaque)
		}
		u.Opaque = anonymizedHost
	} else if u.Host != "" {
		host, port, err := net.SplitHostPort(u.Host)
		if err == nil {
			anonymizedHost = net.JoinHostPort(a.AnonymizeDomain(host), port)
		} else {
			anonymizedHost = a.AnonymizeDomain(u.Host)
		}
		u.Host = anonymizedHost
	}
	return u.String()
}

func (a *Anonymizer) AnonymizeString(str string) string {
	ipv4Regex := regexp.MustCompile(`\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b`)
	ipv6Regex := regexp.MustCompile(`\b([0-9a-fA-F:]+:+[0-9a-fA-F]{0,4})(?:%[0-9a-zA-Z]+)?(?:\/[0-9]{1,3})?(?::[0-9]{1,5})?\b`)

	// Reverse zones go first and are then held out of the passes below: their
	// labels are digits, which the address patterns would otherwise consume.
	str, restoreZones := a.replaceReverseZones(str)

	str = ipv4Regex.ReplaceAllStringFunc(str, a.AnonymizeIPString)
	str = ipv6Regex.ReplaceAllStringFunc(str, a.AnonymizeIPString)

	for _, domain := range a.sortedDomains() {
		str = strings.ReplaceAll(str, domain, a.domainAnonymizer[domain])
	}

	str = a.AnonymizeSchemeURI(str)
	str = a.AnonymizeDNSLogLine(str)

	// MAC handling runs after the IP passes so preserved IPv6 addresses are
	// already out of the way; the separator guard skips matches embedded in a
	// longer colon- or dash-separated sequence (such as an IPv6 tail).
	str = a.anonymizeMACsInString(str, macColonRegex, ':')
	str = a.anonymizeMACsInString(str, macDashRegex, '-')

	return restoreZones(str)
}

// sortedDomains returns the domain mappings longest-first, so a longer mapping
// is applied before a shorter one it contains. The order is rebuilt only when domainAnonymizer has grown.
func (a *Anonymizer) sortedDomains() []string {
	if len(a.domainOrder) == len(a.domainAnonymizer) {
		return a.domainOrder
	}

	a.domainOrder = a.domainOrder[:0]
	for domain := range a.domainAnonymizer {
		a.domainOrder = append(a.domainOrder, domain)
	}
	slices.SortFunc(a.domainOrder, func(x, y string) int {
		if d := len(y) - len(x); d != 0 {
			return d
		}
		return strings.Compare(x, y)
	})
	return a.domainOrder
}

// anonymizeMACsInString replaces MAC addresses matched by re, skipping
// matches that directly adjoin another sep so a six-group run inside a longer
// separated sequence is left alone.
func (a *Anonymizer) anonymizeMACsInString(str string, re *lazyre.Regexp, sep byte) string {
	matches := re.FindAllStringIndex(str, -1)
	if len(matches) == 0 {
		return str
	}

	var b strings.Builder
	last := 0
	for _, m := range matches {
		if (m[0] > 0 && str[m[0]-1] == sep) || (m[1] < len(str) && str[m[1]] == sep) {
			continue
		}
		b.WriteString(str[last:m[0]])
		b.WriteString(a.AnonymizeMAC(str[m[0]:m[1]]))
		last = m[1]
	}
	b.WriteString(str[last:])
	return b.String()
}

// AnonymizeSchemeURI finds and anonymizes URIs with ws, wss, rel, rels, stun, stuns, turn, and turns schemes.
func (a *Anonymizer) AnonymizeSchemeURI(text string) string {
	re := regexp.MustCompile(`(?i)\b(wss?://|rels?://|stuns?:|turns?:|https?://)\S+\b`)

	return re.ReplaceAllStringFunc(text, a.AnonymizeURI)
}

func (a *Anonymizer) AnonymizeDNSLogLine(logEntry string) string {
	return a.domainKeyRegex.ReplaceAllStringFunc(logEntry, func(match string) string {
		parts := strings.SplitN(match, "=", 2)
		if len(parts) >= 2 {
			domain := parts[1]
			if strings.HasSuffix(domain, anonTLD) {
				return match
			}
			return "domain=" + a.AnonymizeDomain(domain)
		}
		return match
	})
}

func isWellKnown(addr netip.Addr) bool {
	wellKnown := []string{
		"8.8.8.8", "8.8.4.4", // Google DNS IPv4
		"2001:4860:4860::8888", "2001:4860:4860::8844", // Google DNS IPv6
		"1.1.1.1", "1.0.0.1", // Cloudflare DNS IPv4
		"2606:4700:4700::1111", "2606:4700:4700::1001", // Cloudflare DNS IPv6
		"9.9.9.9", "149.112.112.112", // Quad9 DNS IPv4
		"2620:fe::fe", "2620:fe::9", // Quad9 DNS IPv6

		"128.0.0.0", "8000::", // 2nd split subnet for default routes
	}

	return slices.Contains(wellKnown, addr.String())
}

// isInternal reports whether ip identifies a host only within the local
// network: IPv4 private (RFC 1918), CGNAT (RFC 6598), and link-local (v4 and
// v6). These are preserved so support can reason about the real topology. IPv6
// ULA is deliberately not internal: its random global ID uniquely fingerprints
// the network, so it is anonymized.
func isInternal(ip netip.Addr) bool {
	return (ip.Is4() && ip.IsPrivate()) ||
		ip.IsLinkLocalUnicast() ||
		isCGNAT(ip)
}

func inPoolRange(ip, start, current netip.Addr) bool {
	return ip.Compare(start) >= 0 && ip.Compare(current) <= 0
}

// isWellKnownMAC reports whether hw carries no stable host identity: all-zero
// or a group address (broadcast and multicast).
func isWellKnownMAC(hw net.HardwareAddr) bool {
	if hw[0]&1 == 1 {
		return true
	}
	for _, b := range hw {
		if b != 0 {
			return false
		}
	}
	return true
}

// isKeptDomain reports whether baseDomain is the kept domain or a name under it.
// The match is label-anchored so an unrelated domain that merely ends in the
// same characters is not preserved.
func (a *Anonymizer) isKeptDomain(baseDomain string) bool {
	return a.keptDomain != "" && (baseDomain == a.keptDomain || strings.HasSuffix(baseDomain, "."+a.keptDomain))
}

func withTrailingDot(domain string, hasDot bool) string {
	if hasDot {
		return domain + "."
	}
	return domain
}

// isCGNAT reports whether addr is in 100.64.0.0/10 (RFC 6598), the range
// NetBird assigns overlay peer addresses from.
func isCGNAT(addr netip.Addr) bool {
	cgnatRangeStart := netip.AddrFrom4([4]byte{100, 64, 0, 0})
	cgnatRange := netip.PrefixFrom(cgnatRangeStart, 10)

	return cgnatRange.Contains(addr)
}

func generateRandomString(length int) string {
	const letters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	result := make([]byte, length)
	for i := range result {
		num, err := rand.Int(rand.Reader, big.NewInt(int64(len(letters))))
		if err != nil {
			continue
		}
		result[i] = letters[num.Int64()]
	}
	return string(result)
}
