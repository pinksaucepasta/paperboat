package lanscan

import (
	"errors"
	"net/netip"
	"os"
)

var errNoHandover = errors.New("Windows opens its LAN sockets in the program that uses them")

func OpenTCP(netip.AddrPort) (*os.File, error) { return nil, errNoHandover }
func OpenUDP(netip.AddrPort) (*os.File, error) { return nil, errNoHandover }
func OpenWake(netip.Addr) (*os.File, error)    { return nil, errNoHandover }
