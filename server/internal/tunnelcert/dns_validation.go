package tunnelcert

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
)

// DNSSecretSource resolves a write-only provider credential by reference.
// The returned bytes are used for one request and must not be persisted by an
// implementation or included in an error.
type DNSSecretSource interface {
	Resolve(context.Context, string) ([]byte, error)
}

// AddressRecord is the complete identity of an address record this server made.
// ProviderID is empty before creation and required for deletion.
type AddressRecord struct {
	ProviderID string
	Hostname   string
	Address    string
	Owner      string
	Generation uint64
	// Private allows an address of a private network, for a machine an admin added.
	Private bool `json:"-"`
}

func validAddressIdentity(hostname, owner string, generation uint64) (string, error) {
	host, _, err := normalizeHostname(hostname)
	if err != nil || !validMetadata(owner, 128) || generation == 0 || strings.ContainsAny(owner, "=\r\n\x00") {
		return "", fmt.Errorf("%w: address record identity is invalid", ErrInvalid)
	}
	return host, nil
}

func validateAddressRecord(record AddressRecord, requireID bool) (string, netip.Addr, error) {
	host, err := validAddressIdentity(record.Hostname, record.Owner, record.Generation)
	ip, parseErr := netip.ParseAddr(record.Address)
	if err != nil || parseErr != nil || !allowedAddress(ip, record.Private) || requireID && !validProviderID(record.ProviderID) || !requireID && record.ProviderID != "" {
		return "", netip.Addr{}, fmt.Errorf("%w: address record is invalid", ErrInvalid)
	}
	return host, ip.Unmap(), nil
}

var nonPublicAddressPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"), netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"), netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/32"), netip.MustParsePrefix("2001:2::/48"), netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2001:10::/28"), netip.MustParsePrefix("2001:20::/28"), netip.MustParsePrefix("fc00::/7"), netip.MustParsePrefix("fe80::/10"), netip.MustParsePrefix("ff00::/8"),
}

// LocalGateway is every computer's own Paperboat (cli/internal/splitdns.BrowserGatewayIP), where local-access names lead.
var LocalGateway = netip.MustParseAddr("127.100.0.1")

// allowedAddress is a public address, or, where private is set, one of a private network or LocalGateway.
func allowedAddress(ip netip.Addr, private bool) bool {
	return publicAddress(ip) || private && (PrivateAddress(ip) || ip == LocalGateway)
}

// PrivateAddress is an address of a private network. Loopback, link-local and cloud metadata addresses are never one.
func PrivateAddress(ip netip.Addr) bool {
	_, refused := lanaddr.Blocked(ip)
	ip = ip.Unmap()
	return !refused && (ip.IsPrivate() || carrierNAT.Contains(ip))
}

// carrierNAT is also what overlay networks such as Tailscale use.
var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

func publicAddress(ip netip.Addr) bool {
	if _, refused := lanaddr.PublicOnly(ip); refused || !ip.IsGlobalUnicast() {
		return false
	}
	ip = ip.Unmap()
	for _, prefix := range nonPublicAddressPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func validDNS01Record(record DNS01Record) bool {
	if !validMetadata(record.Domain, 253) || !validMetadata(record.Name, 253) || record.Value == "" || len(record.Value) > maxACMEDNSRecordValueLength || record.TTL < 30*time.Second || record.TTL > 24*time.Hour {
		return false
	}
	host, wildcard, err := normalizeHostname(record.Domain)
	if err != nil {
		return false
	}
	authorizationName := record.AuthorizationName
	if authorizationName == "" {
		authorizationName = "_acme-challenge." + strings.TrimPrefix(host, "*.")
	}
	want := "_acme-challenge." + strings.TrimPrefix(host, "*.")
	if !strings.EqualFold(strings.TrimSuffix(authorizationName, "."), want) {
		return false
	}
	targetName := record.TargetName
	if targetName == "" {
		targetName = record.Name
	}
	if !strings.EqualFold(strings.TrimSuffix(targetName, "."), strings.TrimSuffix(record.Name, ".")) {
		return false
	}
	if wildcard && strings.HasPrefix(targetName, "*.") {
		return false
	}
	return strings.TrimSpace(record.Value) == record.Value && !strings.ContainsAny(record.Value, "\r\n\x00")
}

func validProviderID(value string) bool {
	if len(value) < 1 || len(value) > 128 || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\r\n\x00") {
		return false
	}
	for _, char := range value {
		if !(char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || char == '-' || char == '_') {
			return false
		}
	}
	return true
}

func clearBytes(value []byte) {
	for index := range value {
		value[index] = 0
	}
}
