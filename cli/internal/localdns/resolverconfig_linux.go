//go:build linux

package localdns

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

const (
	resolvedDropIn  = "/etc/systemd/resolved.conf.d/paperboat.conf"
	dropInHeader    = "# Written by the Paperboat machine guard for its local DNS; pb uninstall removes it.\n"
	resolvedUnit    = "systemd-resolved.service"
	resolvedStub    = "127.0.0.53"
	systemctlLimit  = 30 * time.Second
	maxResolverFile = 64 << 10
)

// resolvedConfig routes only the Paperboat domain to the guard's DNS server with a systemd-resolved drop-in
// (`Domains=~<domain>` makes it a route-only domain). The drop-in is the guard's own file, known by its header:
// Apply refuses to replace one it did not write, so Remove deleting it restores the system exactly, with or
// without the state directory. The journal marks a reload still owed to resolved: written before the drop-in
// changes, removed after resolved reloaded, so a guard that crashed in between reloads on its next Apply or Remove.
// Prior art: tailscale/net/dns/manager_linux.go (resolvedIsActuallyResolver: only the stub in resolv.conf, or nss
// "resolve" ahead of "dns"); teleport/lib/vnet/osconfig_linux.go (split DNS through systemd-resolved).
type resolvedConfig struct {
	journal, dropIn, resolvConf, nsswitch string
	systemctl                             func(ctx context.Context, args ...string) error
}

func NewResolverConfig(stateDir string) ResolverConfig {
	return &resolvedConfig{
		journal:    filepath.Join(stateDir, "resolved-reload.journal"),
		dropIn:     resolvedDropIn,
		resolvConf: "/etc/resolv.conf",
		nsswitch:   "/etc/nsswitch.conf",
		systemctl:  runSystemctl,
	}
}

func (c *resolvedConfig) Apply(ctx context.Context, domain string, server netip.Addr) error {
	if !validDomain(domain) {
		return fmt.Errorf("configure split DNS: invalid domain %q", domain)
	}
	// Only the guard's own server: never resolved's stubs (127.0.0.53/54), which would loop, nor a remote one.
	if server != machineloopback.LocalDNS.Addr() {
		return fmt.Errorf("configure split DNS: server %s is not the local DNS address %s", server, machineloopback.LocalDNS.Addr())
	}
	if err := c.resolvedInUse(ctx); err != nil {
		return err
	}
	content := []byte(fmt.Sprintf("%s[Resolve]\nDNS=%s\nDomains=~%s\n", dropInHeader, server, domain))
	current, ours, err := c.readDropIn()
	if err != nil {
		return fmt.Errorf("configure split DNS: %w", err)
	}
	if current != nil && !ours {
		return fmt.Errorf("configure split DNS: %s exists and was not written by Paperboat; move it away and retry", c.dropIn)
	}
	if bytes.Equal(current, content) && !c.reloadOwed() {
		return nil
	}
	if err := writeFileAtomic(c.journal, []byte(domain+"\n"), 0o600); err != nil {
		return fmt.Errorf("configure split DNS: journal: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(c.dropIn), 0o755); err != nil {
		return fmt.Errorf("configure split DNS: %w", err)
	}
	if err := writeFileAtomic(c.dropIn, content, 0o644); err != nil {
		return fmt.Errorf("configure split DNS: write %s: %w", c.dropIn, err)
	}
	return c.reload(ctx)
}

func (c *resolvedConfig) Remove(ctx context.Context) error {
	current, ours, err := c.readDropIn()
	if err != nil {
		return fmt.Errorf("remove split DNS: %w", err)
	}
	entries, _ := os.ReadDir(filepath.Dir(c.dropIn))
	for _, entry := range entries { // left by a crash inside writeFileAtomic; resolved reads only *.conf
		if atomicfile.IsTemporaryFor(filepath.Base(c.dropIn), entry.Name()) {
			_ = os.Remove(filepath.Join(filepath.Dir(c.dropIn), entry.Name()))
		}
	}
	if !ours && !c.reloadOwed() {
		return nil
	}
	if ours {
		if err := writeFileAtomic(c.journal, current, 0o600); err != nil {
			return fmt.Errorf("remove split DNS: journal: %w", err)
		}
		if err := os.Remove(c.dropIn); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove split DNS: %w", err)
		}
	}
	return c.reload(ctx)
}

// readDropIn is the drop-in's content (nil when absent) and whether Paperboat wrote it.
func (c *resolvedConfig) readDropIn() ([]byte, bool, error) {
	current, err := readSmall(c.dropIn)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", c.dropIn, err)
	}
	return current, bytes.HasPrefix(current, []byte(dropInHeader)), nil
}

func (c *resolvedConfig) reloadOwed() bool {
	_, err := os.Lstat(c.journal)
	return !errors.Is(err, os.ErrNotExist)
}

// resolvedInUse is nil only when systemd-resolved runs and glibc lookups reach it. Only a definite answer (the
// unit is not active, or there is no systemctl) is ErrResolverUnsupported; a timeout is just an error.
func (c *resolvedConfig) resolvedInUse(ctx context.Context) error {
	if err := c.systemctl(ctx, "is-active", "--quiet", resolvedUnit); err != nil {
		var exit *exec.ExitError
		timedOut := errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
		if !timedOut && (errors.As(err, &exit) || errors.Is(err, exec.ErrNotFound)) {
			return fmt.Errorf("%w: %s is not running", ErrResolverUnsupported, resolvedUnit)
		}
		return fmt.Errorf("configure split DNS: check %s: %w", resolvedUnit, err)
	}
	nss, _ := readSmall(c.nsswitch)
	if nssUsesResolve(nss) {
		return nil
	}
	resolv, err := readSmall(c.resolvConf)
	if err != nil {
		return fmt.Errorf("%w: read %s: %v", ErrResolverUnsupported, c.resolvConf, err)
	}
	return resolvConfUsesStub(resolv)
}

// try-reload-or-restart: resolved reloads its configuration since systemd 256; older ones restart. A stopped
// resolved stays stopped.
func (c *resolvedConfig) reload(ctx context.Context) error {
	if err := c.systemctl(ctx, "try-reload-or-restart", resolvedUnit); err != nil {
		return fmt.Errorf("reload %s for split DNS: %w", resolvedUnit, err)
	}
	if err := os.Remove(c.journal); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("split DNS journal: %w", err)
	}
	return nil
}

// resolvConfUsesStub: every nameserver is resolved's stub (one system lists it twice), else glibc bypasses resolved.
func resolvConfUsesStub(resolv []byte) error {
	var servers []string
	for line := range strings.SplitSeq(string(resolv), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "nameserver" {
			servers = append(servers, fields[1])
		}
	}
	if len(servers) == 0 {
		return fmt.Errorf("%w: /etc/resolv.conf names no nameserver", ErrResolverUnsupported)
	}
	for _, server := range servers {
		if server != resolvedStub {
			return fmt.Errorf("%w: /etc/resolv.conf points at %s, not %s", ErrResolverUnsupported, server, resolvedStub)
		}
	}
	return nil
}

// nssUsesResolve: the hosts line lists nss-resolve before nss-dns.
func nssUsesResolve(nss []byte) bool {
	for line := range strings.SplitSeq(string(nss), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "hosts:" {
			continue
		}
		for _, module := range fields[1:] {
			switch module {
			case "dns":
				return false
			case "resolve":
				return true
			}
		}
	}
	return false
}

// validDomain is the guard's browser domain as splitdns accepts it (a registrable DNS name, never a public suffix),
// already normalized, and not under a top-level name Paperboat never resolves: it lands in a root-owned file.
func validDomain(domain string) bool {
	normalized, err := splitdns.NormalizeBrowserDomain(domain)
	if err != nil || normalized != domain {
		return false
	}
	switch domain[strings.LastIndexByte(domain, '.')+1:] { // reverse lookups; .local/.lan are hints only
	case "arpa", "local", "localhost", "lan", "invalid":
		return false
	}
	return true
}

func readSmall(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxResolverFile+1))
	if err == nil && len(data) > maxResolverFile {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxResolverFile)
	}
	return data, err
}

func writeFileAtomic(path string, content []byte, mode os.FileMode) error {
	return atomicfile.Write(path, content, atomicfile.Options{Mode: mode, OwnerUID: -1, OwnerGID: -1})
}

func runSystemctl(ctx context.Context, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, systemctlLimit)
	defer cancel()
	output, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return nil
}
