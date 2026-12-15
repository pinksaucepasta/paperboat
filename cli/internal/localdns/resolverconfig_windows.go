package localdns

import (
	"context"
	"net/netip"
)

// Placeholder until the windows lane lands the NRPT rule here (it replaces this whole file): until then the guard
// serves DNS but no resolver sends the domain to it, and names fall back to the public wildcard.
type windowsResolver struct{}

func NewResolverConfig(string) ResolverConfig { return windowsResolver{} }

func (windowsResolver) Apply(context.Context, string, netip.Addr) error {
	return ErrResolverUnsupported
}
func (windowsResolver) Remove(context.Context) error { return nil }
