//go:build !linux && !darwin && !windows

package machineguard

import (
	"context"
	"net"
	"net/netip"
)

type Client struct{}

func Connect(context.Context, string) (*Client, error) { return nil, ErrUnsupported }
func (*Client) Acquire(context.Context, string, netip.Addr, int) (net.Listener, error) {
	return nil, ErrUnsupported
}
func (*Client) AcquireMachine(context.Context, string, string, string, netip.Addr, int) (net.Listener, netip.Addr, error) {
	return nil, netip.Addr{}, ErrUnsupported
}
func (*Client) AcquireService(context.Context, string, string, string, netip.Addr, int) (net.Listener, netip.Addr, error) {
	return nil, netip.Addr{}, ErrUnsupported
}
func (*Client) ReplaceServiceClaims(context.Context, string, []string) error { return ErrUnsupported }
func (*Client) ApplyPolicy(context.Context) error                            { return ErrUnsupported }
func (*Client) ReplaceClaims(context.Context, string, []string) error        { return ErrUnsupported }
func (*Client) ReplaceNames(context.Context, map[string]netip.Addr) error    { return ErrUnsupported }
func (*Client) Status(context.Context) (RuntimeStatus, error)                { return RuntimeStatus{}, ErrUnsupported }
func (*Client) Close() error                                                 { return nil }
func Serve(context.Context, Config) error                                    { return ErrUnsupported }
func Install(context.Context, string, string, map[string]string) (*Undo, error) {
	return nil, ErrUnsupported
}

const defaultSocket = ""
const DefaultStateDir = ""

func (*Client) ReplaceAliases(context.Context, map[string]string) error { return ErrUnsupported }

func (*Client) Certificate(context.Context, string) (CertificateBundle, error) {
	return CertificateBundle{}, ErrUnsupported
}

func InstallBrowserDomain(context.Context, string, string, string) ([][]byte, error) {
	return nil, ErrUnsupported
}
func FailClosed(context.Context) error { return nil }
func NotifyReady() error               { return nil }
