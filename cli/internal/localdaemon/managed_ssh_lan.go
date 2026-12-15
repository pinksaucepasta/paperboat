package localdaemon

import (
	"net/netip"

	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
)

// managedSSHMaxLANPrefixes bounds the subnets the fragment routes; managedssh refuses a longer list.
const managedSSHMaxLANPrefixes = 64

// managedSSHLANPrefixes is the fragment's subnet list: valid published prefixes only (IPv4 /16+, IPv6 /48+, as the
// server stores them), canonical, sorted, without repeats. shortcut: past 64 subnets the rest are left out of the
// fragment (`pb ssh --via` still reaches them); raise the bound if an account ever publishes that many.
func managedSSHLANPrefixes(source func() []netip.Prefix) []netip.Prefix {
	if source == nil {
		return nil
	}
	var valid []netip.Prefix
	for _, prefix := range source() {
		if routable, err := managedssh.ParseLANPrefixes(prefix.String()); err == nil {
			valid = append(valid, routable...)
		}
	}
	sorted := managedssh.SortLANPrefixes(valid)
	return sorted[:min(len(sorted), managedSSHMaxLANPrefixes)]
}
