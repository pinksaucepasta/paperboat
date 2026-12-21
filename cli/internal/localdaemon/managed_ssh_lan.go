package localdaemon

import (
	"net/netip"

	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
)

// managedSSHMaxLANPrefixes bounds the subnets the fragment routes; managedssh refuses a longer list.
const managedSSHMaxLANPrefixes = 64

// managedSSHLANPrefixes is the fragment's subnet list: valid published prefixes only (IPv4 /16+, IPv6 /48+, as the
// server stores them), canonical, sorted, without repeats. shortcut: past 64 subnets the rest are left out of the
// fragment (`pb ssh <ip>` still reaches them); raise the bound if an account ever publishes that many.
func managedSSHLANPrefixes(source func() []string) []netip.Prefix {
	if source == nil {
		return nil
	}
	var valid []netip.Prefix
	for _, subnet := range source() {
		prefix, err := netip.ParsePrefix(subnet) // exactly one prefix per entry
		if err != nil {
			continue
		}
		if routable, err := managedssh.ParseLANPrefixes(prefix.String()); err == nil && prefix == routable[0] {
			valid = append(valid, routable...)
		}
	}
	sorted := managedssh.SortLANPrefixes(valid)
	return sorted[:min(len(sorted), managedSSHMaxLANPrefixes)]
}
