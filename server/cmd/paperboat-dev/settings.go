package main

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

const (
	localDomain = "localhost"

	serverAddress   = "127.0.0.1:8080"
	consoleAddress  = "127.0.0.1:3100"
	adminAddress    = "127.0.0.1:3200"
	databaseAddress = "127.0.0.1:5442"

	certificatesEnv   = "PAPERBOAT_DEV_CERTIFICATES" // from up to its server: the directory of the certificates
	publicCertificate = "public.pem"                 // the server's own names, when a public issuer makes them
	dnsKeyEnv         = "PAPERBOAT_CERTIFICATES_DNS_SETTINGS"
	dnsCompanyEnv     = "PAPERBOAT_CERTIFICATES_DNS_PROVIDER"
)

// settings are what one `make dev` or `make start` runs with.
type settings struct {
	root, dir string
	built     bool       // make start: built pages, nothing is watched
	domain    string     // localDomain, or the developer's own
	database  string     // the PostgreSQL they gave; empty: one in Docker
	address   netip.Addr // where the server and the machines reach the node
	behind    netip.Addr // this computer's own address, when address is a public one that leads to it (a cloud's NAT); else none
	lowPorts  bool       // this user may open ports 80 and 443
	docker    bool       // Docker answers; without it, no file storage and no error tracker
}

func (s *settings) local() bool              { return s.domain == localDomain }
func (s *settings) name(part string) string  { return part + "." + s.domain }
func (s *settings) certificates() string     { return filepath.Join(s.dir, "certificates") }
func (s *settings) publicCertificates() bool { return !s.local() && os.Getenv(dnsKeyEnv) != "" }
func (s *settings) api() string              { return "https://" + s.name("api") }

// public reports whether the internet reaches this Paperboat.
func (s *settings) public() bool { return publicAddress(s.address) }

func (s *settings) console() string {
	if s.local() {
		return "http://" + s.name("app") + ":3100"
	}
	return "https://" + s.name("app")
}

func (s *settings) admin() string {
	if s.local() {
		return "http://" + s.name("admin") + ":3200"
	}
	return "https://" + s.name("admin")
}

func databaseConfig(dsn string) config.Database { return config.Database{Driver: "postgres", DSN: dsn} }

// load finds out what this computer has and refuses, with what to do, before anything is started.
func load(ctx context.Context, root, dir string) (*settings, error) {
	s := &settings{root: root, dir: dir, domain: cmp.Or(strings.ToLower(os.Getenv("PAPERBOAT_DEV_DOMAIN")), localDomain), database: os.Getenv("PAPERBOAT_DEV_DATABASE")}
	if !s.local() && !config.ValidBaseDomain(s.domain) {
		return nil, fmt.Errorf("PAPERBOAT_DEV_DOMAIN: %q is not a domain", s.domain)
	}
	if a, err := readAccounts(dir); err == nil && (a.Domain != s.domain || a.Database != s.database) {
		return nil, fmt.Errorf("the data in %s is of the domain %s and of another PAPERBOAT_DEV_DOMAIN or PAPERBOAT_DEV_DATABASE than now: set them as they were, or start over with make dev-reset", dir, a.Domain)
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return nil, errors.New("Paperboat runs here on Linux and macOS; on Windows, run it inside WSL2")
	}
	s.lowPorts = runtime.GOOS == "darwin" || os.Geteuid() == 0 || lowestPort() <= 80
	var missing []string
	for tool, where := range map[string]string{"go": "https://go.dev/dl", "bun": "https://bun.sh"} {
		if _, err := exec.LookPath(tool); err != nil {
			missing = append(missing, tool+" is missing: install it from "+where)
		}
	}
	out, err := exec.CommandContext(ctx, "docker", "version", "--format", "{{.Server.Version}}").CombinedOutput()
	if s.docker = err == nil; !s.docker && (s.database == "" || !s.lowPorts) {
		missing = append(missing, "Docker does not answer: install and start it, and let this user use it ("+strings.TrimSpace(cmp.Or(string(out), err.Error()))+")")
	}
	if missing != nil {
		slices.Sort(missing)
		return nil, errors.New(strings.Join(missing, "\n"))
	}
	removeContainers(ctx, dir) // of a run that was killed
	if err := closeWay(ctx, dir); err != nil {
		return nil, err
	}
	if err := s.findAddress(ctx); err != nil {
		return nil, err
	}
	return s, s.checkPorts()
}

// lowestPort is the first port a normal user may open on Linux.
func lowestPort() int {
	port := 1024
	lines("/proc/sys/net/ipv4/ip_unprivileged_port_start", func(line string) {
		if n, err := strconv.Atoi(strings.TrimSpace(line)); err == nil {
			port = n
		}
	})
	return port
}

// findAddress chooses the node's address. The server verifies it from this computer and containers connect to it, so a loopback
// address does not do.
func (s *settings) findAddress(ctx context.Context) error {
	if !s.local() {
		found, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", s.name("api"))
		for _, address := range found {
			if ownAddress(address.Unmap()) && !address.IsLoopback() {
				s.address = address.Unmap()
				return nil
			}
		}
		if own := outgoingAddress(); err == nil && runtime.GOOS == "linux" && own.IsPrivate() {
			for _, address := range found {
				if address = address.Unmap(); publicAddress(address) {
					if err := s.leadsElsewhere(ctx, address, own); err != nil {
						return err
					}
					s.address, s.behind = address, own
					return nil
				}
			}
		}
		return fmt.Errorf("%s does not lead to this computer (found %v, %v). Make the DNS record  *.%s  A  %s", s.name("api"), found, err, s.domain, networkAddress())
	}
	// On Linux Docker's own bridge stays the same in every network, and other computers have no way to it.
	if runtime.GOOS == "linux" {
		if out, err := exec.CommandContext(ctx, "docker", "network", "inspect", "bridge", "--format", "{{range .IPAM.Config}}{{.Gateway}}\n{{end}}").Output(); err == nil {
			if s.address = ownBridge(string(out)); s.address.IsValid() {
				return nil
			}
		}
	}
	if s.address = networkAddress(); !s.address.IsValid() {
		return errors.New("this computer has no private IPv4 address for the node: start Docker (Linux) or connect to a network")
	}
	return nil
}

// ownBridge is the first of the gateways, one a line, that is a private IPv4 address of this computer.
func ownBridge(gateways string) netip.Addr {
	for line := range strings.Lines(gateways) {
		if address, err := netip.ParseAddr(strings.TrimSpace(line)); err == nil && address.Is4() && address.IsPrivate() && ownAddress(address) {
			return address
		}
	}
	return netip.Addr{}
}

// networkAddress is the private IPv4 address this computer reaches the network with, else any it has.
func networkAddress() netip.Addr {
	if out := outgoingAddress(); out.IsPrivate() {
		return out
	}
	addresses, _ := net.InterfaceAddrs()
	for _, a := range addresses {
		if prefix, err := netip.ParsePrefix(a.String()); err == nil && prefix.Addr().Is4() && prefix.Addr().IsPrivate() {
			return prefix.Addr()
		}
	}
	return netip.Addr{}
}

// outgoingAddress is the IPv4 address this computer reaches the internet with.
func outgoingAddress() netip.Addr {
	// Connecting a UDP socket sends nothing; it only picks the way out (192.0.2.1 is an address nobody has).
	conn, err := net.Dial("udp4", "192.0.2.1:9")
	if err != nil {
		return netip.Addr{}
	}
	defer conn.Close()
	out, _ := netip.ParseAddrPort(conn.LocalAddr().String())
	return out.Addr()
}

// ownAddress reports whether address is one of this computer's.
func ownAddress(address netip.Addr) bool {
	addresses, _ := net.InterfaceAddrs()
	for _, a := range addresses {
		if prefix, err := netip.ParsePrefix(a.String()); err == nil && prefix.Addr().Unmap() == address {
			return true
		}
	}
	return false
}

// nodeListen is the address the node's ports are opened on. macOS lets a normal user open 80 and 443 only on every address at
// once, and there an installed pb keeps its own beside that; on Linux it would not, so the node takes exactly its address.
func (s *settings) nodeListen() string {
	if runtime.GOOS == "darwin" {
		return ""
	}
	if s.behind.IsValid() {
		return s.behind.String()
	}
	return s.address.String()
}

type port struct {
	network, host string
	number        int
	use           string
}

// ports are all that `up` opens. The ports of public TCP and UDP tunnels come on top (checkDatabase).
func (s *settings) ports() []port {
	node, loopback := s.nodeListen(), "127.0.0.1"
	list := []port{{"tcp", loopback, 8080, "server"}, {"tcp", loopback, 3100, "console"}, {"tcp", loopback, 3200, "admin panel"},
		{"tcp", loopback, edgeports.LocalHTTPS, "server's https"},
		{"tcp", loopback, edgeports.RelayTunnel, "relay"}, {"tcp", loopback, edgeports.EdgeHealth, "edge"}, {"tcp", loopback, edgeports.EdgePrivateHTTPS, "edge"},
		{"tcp", node, 80, "edge"}, {"tcp", node, 443, "edge"}, {"udp", node, 443, "edge"}, {"tcp", node, edgeports.CarrierTCP, "edge"}, {"udp", node, edgeports.CarrierQUIC, "edge"},
		{"tcp", node, edgeports.RelayWSS, "relay"}, {"udp", node, edgeports.RelayWSS, "relay"}, {"udp", node, edgeports.RelayQUIC, "relay"}, {"tcp", node, edgeports.Claim, "node"}}
	if node != "" {
		list = append(list, port{"tcp", loopback, 80, "edge"}, port{"tcp", loopback, 443, "edge"})
	}
	if s.database == "" {
		list = append(list, port{"tcp", loopback, 5442, "database"})
	}
	if s.docker {
		list = append(list, port{"tcp", loopback, 3900, "file storage"}, port{"tcp", loopback, 3901, "file storage"}, port{"tcp", loopback, 3910, "error tracker"})
	}
	return list
}

func (s *settings) checkPorts() error { return refuseTaken(s.ports()) }

func refuseTaken(ports []port) error {
	var taken []string
	for _, p := range ports {
		if p.taken() {
			taken = append(taken, fmt.Sprintf("%s port %d on %s is taken; the %s needs it", strings.ToUpper(p.network), p.number, cmp.Or(p.host, "this computer"), p.use))
		}
	}
	if taken == nil {
		return nil
	}
	return errors.New(strings.Join(append(taken, "Stop the program that has it (find it with: lsof -nP -i :PORT), then try again."), "\n"))
}

func (p port) taken() bool {
	address := net.JoinHostPort(p.host, strconv.Itoa(p.number))
	var err error
	if p.network == "udp" {
		var conn net.PacketConn
		if conn, err = net.ListenPacket("udp", address); err == nil {
			_ = conn.Close()
		}
	} else {
		var listener net.Listener
		if listener, err = net.Listen("tcp", address); err == nil {
			_ = listener.Close()
		}
	}
	if errors.Is(err, syscall.EACCES) { // Linux: this user may not open it, the node's container may
		return listed("/proc/net/", p)
	}
	return err != nil
}

// listed looks p up in the kernel's lists of open sockets (proc_net_tcp(5)) in directory.
func listed(directory string, p port) bool {
	found := false
	for _, file := range []string{p.network, p.network + "6"} {
		lines(directory+file, func(line string) {
			fields := strings.Fields(line)
			if len(fields) < 4 || p.network == "tcp" && fields[3] != "0A" { // 0A: listening
				return
			}
			host, number, _ := strings.Cut(fields[1], ":")
			if n, err := strconv.ParseUint(number, 16, 16); err != nil || int(n) != p.number {
				return
			}
			address, ok := kernelAddress(host)
			found = found || ok && (address.IsUnspecified() || address.Unmap().String() == p.host)
		})
	}
	return found
}

// kernelAddress reads an address as the kernel prints it: 32-bit words in this computer's byte order, little-endian on every
// platform Paperboat runs on.
func kernelAddress(text string) (netip.Addr, bool) {
	raw, err := hex.DecodeString(text)
	if err != nil || len(raw)%4 != 0 {
		return netip.Addr{}, false
	}
	for word := range slices.Chunk(raw, 4) {
		slices.Reverse(word)
	}
	return netip.AddrFromSlice(raw)
}
