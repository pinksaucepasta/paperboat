//go:build !linux && !darwin && !windows

package localdns

import (
	"context"
	"net/netip"
)

type unsupportedResolver struct{}

// NewResolverConfig has nothing to configure on this platform.
func NewResolverConfig(string) ResolverConfig { return unsupportedResolver{} }

func (unsupportedResolver) Apply(context.Context, string, netip.Addr) error {
	return ErrResolverUnsupported
}
func (unsupportedResolver) Remove(context.Context) error { return nil }
