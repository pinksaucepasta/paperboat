//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// The computer's root carries no name limit, so these rules are the limit: a certificate is signed only under the local access
// domain, or under a private domain this OS user's daemon asked for and the guard proved itself (private_check.go).
const (
	// MaxPrivateDomains bounds the private domains one OS user's daemon holds.
	MaxPrivateDomains = 8
	// maxPrivateNames bounds the machine names kept as proven for one OS user; above it they are proven again.
	maxPrivateNames = 4 * maxCachedCertificates

	privateRecheck   = 12 * time.Hour   // how long a proof stands before it is made again
	privateRetry     = 5 * time.Minute  // a domain's next check after a refusal, or when no answer came
	privateNameRetry = 10 * time.Second // a machine name's: a browser is waiting for it
	privateGrace     = 24 * time.Hour   // a proven domain is dropped by two refusals this far apart
)

// States of a private domain in RuntimeStatus.PrivateDomains.
const (
	PrivateDomainReady    = "ready"
	PrivateDomainChecking = "checking"
	PrivateDomainRefused  = "refused" // DNS or the server says it is not this workspace's private domain
	PrivateDomainBlocked  = "blocked" // the public DNS resolvers or the server could not be asked from this network
)

// privateProof is what the guard learned about one private domain or one machine name under it.
type privateProof struct {
	Verified time.Time `json:"verified,omitzero"` // the last time every check agreed; zero: not to be used
	Refused  time.Time `json:"refused,omitzero"`  // the first refusal since Verified
	checked  time.Time
	blocked  bool
}

func (p *privateProof) due(now time.Time, retry time.Duration) bool {
	if p.checked.IsZero() {
		return now.Sub(p.Verified) >= privateRecheck
	}
	if p.Verified.IsZero() || p.blocked {
		return now.Sub(p.checked) >= retry
	}
	return now.Sub(p.checked) >= privateRecheck
}

// record applies one check. No answer (err) proves nothing and keeps the last one; a refusal ends a proof after grace.
func (p *privateProof) record(proven bool, err error, now time.Time, grace time.Duration) {
	p.checked, p.blocked = now, err != nil
	switch {
	case err != nil:
	case proven:
		p.Verified, p.Refused = now, time.Time{}
	case grace > 0 && !p.Verified.IsZero() && p.Refused.IsZero():
		p.Refused = now
	case now.Sub(p.Refused) >= grace:
		p.Verified, p.Refused = time.Time{}, time.Time{}
	}
}

func (p *privateProof) state() string {
	switch {
	case !p.Verified.IsZero():
		return PrivateDomainReady
	case p.blocked:
		return PrivateDomainBlocked
	case p.checked.IsZero():
		return PrivateDomainChecking
	}
	return PrivateDomainRefused
}

// privateDomains holds every OS user's private domains. Each user proves its own: nothing is shared between them.
type privateDomains struct {
	mu       sync.Mutex
	held     map[string]map[string]*privateProof // OS user, domain
	names    map[string]map[string]*privateProof // OS user, <machine>.<domain>; not kept across a restart
	checking map[string]bool                     // OS user
}

// provePrivateDomain and provePrivateName are the checks of private_check.go; tests replace them.
var (
	provePrivateDomain = checkPrivateDomain
	provePrivateName   = checkPrivateName
)

// setPrivateDomains replaces the private domains of uid and proves the new ones in the background: RuntimeStatus says how it went.
func (g *guardServer) setPrivateDomains(ctx context.Context, uid string, domains []string) error {
	if len(domains) > MaxPrivateDomains {
		return errors.New("too many private domains")
	}
	local, err := localBrowserDomain(g.cfg.StateDir)
	if err != nil {
		return err
	}
	for i, domain := range domains {
		if clean, err := splitdns.NormalizeBrowserDomain(domain); err != nil || clean != domain {
			return errors.New("invalid private domain")
		}
		for _, other := range append([]string{local}, domains[:i]...) {
			if domain == other || strings.HasSuffix(domain, "."+other) || strings.HasSuffix(other, "."+domain) {
				return errors.New("private domain overlaps another local domain")
			}
		}
	}
	p := &g.private
	p.mu.Lock()
	previous := p.held[uid]
	held := make(map[string]*privateProof, len(domains))
	for _, domain := range domains {
		if held[domain] = previous[domain]; held[domain] == nil {
			held[domain] = &privateProof{}
		}
	}
	changed := !maps.EqualFunc(previous, held, func(a, b *privateProof) bool { return a == b })
	if changed {
		if p.held == nil {
			p.held = map[string]map[string]*privateProof{}
		}
		if p.held[uid] = held; len(held) == 0 {
			delete(p.held, uid)
		}
		if err = g.storePrivateDomainsLocked(); err != nil {
			if p.held[uid] = previous; len(previous) == 0 {
				delete(p.held, uid)
			}
		} else {
			delete(p.names, uid) // proven for the old list
		}
	}
	p.mu.Unlock()
	if err != nil {
		return err
	}
	g.refreshPrivateDomains(ctx, uid)
	return nil
}

// storePrivateDomainsLocked keeps the proofs across a restart, so a network that blocks the check does not take the names away.
func (g *guardServer) storePrivateDomainsLocked() error {
	if g.cfg.StateDir == "" {
		return nil // an in-memory test guard
	}
	domains, err := loadBrowserDomains(g.cfg.StateDir)
	if err != nil {
		return err
	}
	domains.Private = g.private.held
	return writeBrowserDomains(g.cfg.StateDir, domains)
}

// refreshPrivateDomains checks uid's due domains in the background, one check at a time per OS user. ctx is the guard's own.
func (g *guardServer) refreshPrivateDomains(ctx context.Context, uid string) {
	p := &g.private
	p.mu.Lock()
	defer p.mu.Unlock()
	var due []string
	for domain, proof := range p.held[uid] {
		if proof.due(time.Now(), privateRetry) {
			due = append(due, domain)
		}
	}
	if len(due) == 0 || p.checking[uid] {
		return
	}
	if p.checking == nil {
		p.checking = map[string]bool{}
	}
	p.checking[uid] = true
	go func() {
		defer safego.Report()
		defer func() {
			p.mu.Lock()
			delete(p.checking, uid)
			p.mu.Unlock()
		}()
		for _, domain := range due {
			proven, err := provePrivateDomain(ctx, g.cfg.ControlURL, domain)
			if ctx.Err() != nil {
				return
			}
			p.mu.Lock()
			if proof := p.held[uid][domain]; proof != nil {
				before := proof.state()
				proof.record(proven, err, time.Now(), privateGrace)
				if after := proof.state(); after != before {
					slog.Info("private domain checked", "user", uid, "domain", domain, "state", after, "error", err)
				}
				if err == nil {
					if err := g.storePrivateDomainsLocked(); err != nil {
						slog.Warn("private domain check could not be stored", "error", err)
					}
				}
			}
			p.mu.Unlock()
		}
	}()
}

func (p *privateDomains) states(uid string) map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	states := make(map[string]string, len(p.held[uid]))
	for domain, proof := range p.held[uid] {
		states[domain] = proof.state()
	}
	return states
}

// covering is the proven private domain of uid that hostname is under, or "".
func (p *privateDomains) covering(uid, hostname string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	for domain, proof := range p.held[uid] {
		if strings.HasSuffix(hostname, "."+domain) && !proof.Verified.IsZero() {
			return domain
		}
	}
	return ""
}

var (
	errPrivateNameElsewhere = errors.New("this name has a DNS record of its own that does not point to this computer")
	errPrivateNameUnchecked = errors.New("the DNS record of this name could not be checked")
)

// proveName admits <machine>.<domain> once DNS sends it to this computer and not to a website of the same name.
func (g *guardServer) proveName(ctx context.Context, uid, name string) error {
	p := &g.private
	p.mu.Lock()
	proof := p.names[uid][name]
	if proof == nil {
		if p.names == nil {
			p.names = map[string]map[string]*privateProof{}
		}
		if names := p.names[uid]; names == nil || len(names) >= maxPrivateNames {
			p.names[uid] = map[string]*privateProof{}
		}
		proof = &privateProof{}
		p.names[uid][name] = proof
	}
	due := proof.due(time.Now(), privateNameRetry)
	p.mu.Unlock()
	if due {
		proven, err := provePrivateName(ctx, g.cfg.ControlURL, name)
		p.mu.Lock()
		proof.record(proven, err, time.Now(), 0) // the name has a record of its own now: at once
		p.mu.Unlock()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case !proof.Verified.IsZero():
		return nil
	case proof.blocked:
		return errPrivateNameUnchecked
	}
	return errPrivateNameElsewhere
}
