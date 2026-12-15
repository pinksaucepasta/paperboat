//go:build darwin

package localdns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

// resolverHeader marks the /etc/resolver file as Paperboat's: Remove deletes or restores only a file that still
// starts with it, so a file another program wrote after ours is never touched.
const resolverHeader = "# Added by Paperboat: names under this domain go to the machine guard's DNS server\n"

// maxResolverFile bounds a resolver file read back (ours, or one that was there before ours).
const maxResolverFile = 64 << 10

// resolverFile is macOS split DNS for one domain: /etc/resolver/<domain> with "nameserver <server>" sends only that
// domain's queries there (resolver(5)); mDNSResponder watches the directory. A journal in the state directory, written
// before the file, records the domain and the file that was there before, so Remove restores it exactly, also after a
// crash.
// Prior art: tailscale net/dns/manager_darwin.go (header-marked files), teleport lib/vnet/osconfig_darwin.go
// configureDNS (one file per zone, managed-file marker).
type resolverFile struct {
	mu      sync.Mutex
	dir     string // /etc/resolver
	journal string
}

type resolverJournal struct {
	Domain string `json:"domain"`
	// Previous is the file at /etc/resolver/<domain> before Paperboat wrote it; nil when there was none.
	Previous *string `json:"previous,omitempty"`
}

// NewResolverConfig is macOS split DNS through /etc/resolver; its journal lives in stateDir.
func NewResolverConfig(stateDir string) ResolverConfig {
	return newResolverFile(stateDir, "/etc/resolver")
}

func newResolverFile(stateDir, dir string) *resolverFile {
	return &resolverFile{dir: dir, journal: filepath.Join(stateDir, "resolver.json")}
}

// Apply points domain at server. A different domain applied earlier is restored first.
func (r *resolverFile) Apply(ctx context.Context, domain string, server netip.Addr) error {
	if !validResolverDomain(domain) {
		return fmt.Errorf("configure split DNS: %q is not a DNS domain", domain)
	}
	if !server.Is4() || !server.IsLoopback() {
		return fmt.Errorf("configure split DNS: the DNS server %s is not a local IPv4 address", server)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	journal, err := r.readJournal()
	if err != nil {
		return err
	}
	if journal != nil && journal.Domain != domain {
		if err = r.restore(*journal); err != nil {
			return err
		}
		journal = nil
	}
	current, err := r.read(domain)
	if err != nil {
		return err
	}
	// A file that is not ours (the one before us, or one written over ours since) is what Remove restores.
	foreign := current != nil && !strings.HasPrefix(*current, resolverHeader)
	if journal == nil || foreign {
		journal = &resolverJournal{Domain: domain}
		if foreign {
			journal.Previous = current
		}
		if err = r.writeJournal(*journal); err != nil {
			return err
		}
	}
	if err = os.MkdirAll(r.dir, 0755); err != nil {
		return fmt.Errorf("configure split DNS: create %s: %w", r.dir, err)
	}
	path := filepath.Join(r.dir, domain)
	content := resolverHeader + "nameserver " + server.String() + "\n"
	if err = atomicfile.Write(path, []byte(content), atomicfile.CurrentOwnerOptions(0644)); err != nil {
		return fmt.Errorf("configure split DNS: write %s: %w", path, err)
	}
	return nil
}

// Remove restores what Apply changed, from the journal: the earlier file, or none. A file that no longer carries our
// header was replaced by someone else and stays.
func (r *resolverFile) Remove(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	journal, err := r.readJournal()
	if err != nil || journal == nil {
		return err
	}
	return r.restore(*journal)
}

func (r *resolverFile) restore(journal resolverJournal) error {
	path := filepath.Join(r.dir, journal.Domain)
	current, err := r.read(journal.Domain)
	if err != nil {
		return err
	}
	if current != nil && strings.HasPrefix(*current, resolverHeader) {
		if journal.Previous != nil {
			err = atomicfile.Write(path, []byte(*journal.Previous), atomicfile.CurrentOwnerOptions(0644))
		} else {
			err = os.Remove(path)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove split DNS: restore %s: %w", path, err)
		}
	}
	if err = os.Remove(r.journal); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove split DNS: delete the journal: %w", err)
	}
	return nil
}

// read returns the resolver file of domain, nil when there is none. A symlink or other non-regular file is refused,
// never followed.
func (r *resolverFile) read(domain string) (*string, error) {
	path := filepath.Join(r.dir, domain)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read split DNS file %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("read split DNS file %s: not a regular file; remove it and retry", path)
	}
	data, err := readBounded(path)
	if err != nil {
		return nil, fmt.Errorf("read split DNS file %s: %w", path, err)
	}
	content := string(data)
	return &content, nil
}

func (r *resolverFile) readJournal() (*resolverJournal, error) {
	data, err := readBounded(r.journal)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var journal resolverJournal
	if err == nil {
		err = json.Unmarshal(data, &journal)
	}
	if err == nil && !validResolverDomain(journal.Domain) {
		err = errors.New("invalid domain")
	}
	if err != nil {
		return nil, fmt.Errorf("read the split DNS journal %s: %w; delete it and /etc/resolver/<domain> if that file starts with %q", r.journal, err, strings.TrimSpace(resolverHeader))
	}
	return &journal, nil
}

func (r *resolverFile) writeJournal(journal resolverJournal) error {
	data, err := json.Marshal(journal)
	if err == nil {
		err = atomicfile.Write(r.journal, data, atomicfile.CurrentOwnerOptions(0600))
	}
	if err != nil {
		return fmt.Errorf("configure split DNS: write the journal: %w", err)
	}
	return nil
}

func readBounded(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxResolverFile+1))
	if err == nil && len(data) > maxResolverFile {
		err = fmt.Errorf("larger than %d bytes", maxResolverFile)
	}
	return data, err
}

// validResolverDomain admits a lowercase DNS name of two or more labels: it becomes a file name in /etc/resolver.
// Names under the local-only suffixes are never ours to resolve (CONTRACT §0: .local/.lan are hints only).
func validResolverDomain(domain string) bool {
	labels := strings.Split(domain, ".")
	if len(domain) > 253 || len(labels) < 2 {
		return false
	}
	switch labels[len(labels)-1] {
	case "local", "lan", "localhost", "arpa", "home", "internal":
		return false
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	return true
}
