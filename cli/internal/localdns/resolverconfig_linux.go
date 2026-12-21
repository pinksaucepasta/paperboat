package localdns

import (
	"context"
	"net/netip"
)

// Placeholder until the linux lane lands systemd-resolved here (it replaces this whole file): until then the guard
// serves DNS but no resolver sends the domain to it, and names fall back to the public wildcard.
type linuxResolver struct{}

func NewResolverConfig(string) ResolverConfig { return linuxResolver{} }

func (linuxResolver) Apply(context.Context, string, netip.Addr) error { return ErrResolverUnsupported }
func (linuxResolver) Remove(context.Context) error                    { return nil }
