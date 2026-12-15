package localdns

import (
	"context"
	"net/netip"
)

// Placeholder until the darwin lane lands /etc/resolver/<domain> and the lo0 alias here (it replaces this whole file): until then the guard
// serves DNS but no resolver sends the domain to it, and names fall back to the public wildcard.
type darwinResolver struct{}

func NewResolverConfig(string) ResolverConfig { return darwinResolver{} }

func (darwinResolver) Apply(context.Context, string, netip.Addr) error { return ErrResolverUnsupported }
func (darwinResolver) Remove(context.Context) error                    { return nil }
