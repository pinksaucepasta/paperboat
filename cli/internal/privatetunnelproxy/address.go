package privatetunnelproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

// The proxy keeps its port across restarts, because people put its SOCKS5 address in other apps. Ports are taken from
// a small range below every system's ephemeral ports, next to the machine guard's PAC port on the Mac (17391); each OS user's
// proxy gets its own.
const (
	firstAccessPort = 17392
	accessPorts     = 16
	// accessPortWait is how long a new hostd waits for the one it replaces to give the port up (StopAccepting).
	accessPortWait = 10 * time.Second
)

// AddressPath is where the proxy of a runtime state root records its address, for `pb exit status`.
func AddressPath(stateRoot string) string {
	return filepath.Join(stateRoot, "private-access", "proxy-address")
}

func listenAccess(ctx context.Context, port uint16, addressFile string) (net.Listener, error) {
	listen := func(port uint16) (net.Listener, error) {
		return net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
	}
	if port != 0 || addressFile == "" {
		return listen(port)
	}
	listener := func() net.Listener {
		if known, err := readAccessAddress(addressFile); err == nil {
			for deadline := time.Now().Add(accessPortWait); ; {
				if listener, err := listen(known.Port()); err == nil {
					return listener
				}
				if ctx.Err() != nil || time.Now().After(deadline) {
					break
				}
				select {
				case <-ctx.Done():
				case <-time.After(100 * time.Millisecond):
				}
			}
		}
		for port := range uint16(accessPorts) {
			if listener, err := listen(firstAccessPort + port); err == nil {
				return listener
			}
		}
		return nil
	}()
	if listener == nil {
		var err error
		if listener, err = listen(0); err != nil {
			return nil, err
		}
	}
	if err := atomicfile.Write(addressFile, []byte(listener.Addr().String()+"\n"), atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1, Volatile: true}); err != nil {
		return nil, errors.Join(fmt.Errorf("record the local proxy's address: %w", err), listener.Close())
	}
	return listener, nil
}

// exitRulePath is where the proxy keeps the exit node's PAC rule beside its address: a proxy that starts before the
// daemon answers then sends browsers to itself, where they are refused, instead of letting them go direct.
func exitRulePath(addressFile string) string {
	if addressFile == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(addressFile), "exit-rule")
}

func saveExitRule(path, rule string) error {
	if path == "" {
		return nil
	}
	if rule == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("forget the exit node's browser rule: %w", err)
		}
		return nil
	}
	if err := atomicfile.Write(path, []byte(rule), atomicfile.CurrentOwnerOptions(0o600)); err != nil {
		return fmt.Errorf("keep the exit node's browser rule: %w", err)
	}
	return nil
}

// everythingToProxy is the exit rule when the real one cannot be read or does not fit: every host goes to the proxy, which
// refuses what the exit node may not carry. Never direct.
const everythingToProxy = "  return proxy;\n"

// readExitRule is the kept rule, "" when none was kept.
func readExitRule(path string) string {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		return everythingToProxy
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maximumLANPACBytes+1))
	if err != nil || len(data) > maximumLANPACBytes {
		return everythingToProxy
	}
	return string(data)
}

func readAccessAddress(path string) (netip.AddrPort, error) {
	file, err := os.Open(path)
	if err != nil {
		return netip.AddrPort{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 64))
	if err != nil {
		return netip.AddrPort{}, err
	}
	address, err := netip.ParseAddrPort(strings.TrimSpace(string(data)))
	if err != nil || address.Addr() != netip.AddrFrom4([4]byte{127, 0, 0, 1}) || address.Port() == 0 {
		return netip.AddrPort{}, ErrAccessProxyInvalid
	}
	return address, nil
}

// SOCKSAddress is the address of this OS user's running proxy, "" when none answers SOCKS5 there for this user.
func SOCKSAddress(ctx context.Context, addressFile string) string {
	address, err := readAccessAddress(addressFile)
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", address.String())
	if err != nil {
		return ""
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	answer := make([]byte, 2)
	if conn.SetDeadline(deadline) != nil {
		return ""
	}
	if _, err := conn.Write([]byte{socksVersion, 1, socksNoAuth}); err != nil {
		return ""
	}
	if _, err := io.ReadFull(conn, answer); err != nil || answer[0] != socksVersion || answer[1] != socksNoAuth {
		return ""
	}
	return address.String()
}
