// Package publicdial connects to destinations a customer names, and only on the public internet: never this server's
// network (no SSRF into the platform).
package publicdial

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
)

// ErrPrivateAddress means a destination may only be a public internet address.
var ErrPrivateAddress = errors.New("the destination must be a public internet address")

// Dialer refuses, at connect time, any address that is not a public unicast address, so a
// DNS answer cannot steer a connection into private networks.
func Dialer(timeout time.Duration) *net.Dialer {
	return &net.Dialer{Timeout: timeout, Control: func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		if !PublicIP(net.ParseIP(host)) {
			return ErrPrivateAddress
		}
		return nil
	}}
}

// Client connects through Dialer and follows no redirect.
func Client(timeout time.Duration) *http.Client {
	transport := &http.Transport{DialContext: Dialer(10 * time.Second).DialContext, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: timeout, MaxIdleConnsPerHost: 2}
	return &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// PublicIP reports whether ip is a public unicast address.
func PublicIP(ip net.IP) bool {
	address, ok := netip.AddrFromSlice(ip)
	_, refused := lanaddr.PublicOnly(address)
	return ok && !refused
}
