//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/privatedomain"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// The computer's root carries no name limit, so these rules are the limit: a certificate is signed only under the local access
// domain, or under a private domain this OS user's daemon asked for and the guard proved itself (privatedomain.Check).
const (
	// MaxPrivateDomains bounds the private domains one OS user's daemon holds.
	MaxPrivateDomains = 8
	// maxPrivateNames bounds the machine names kept as proven for one OS user; above it they are proven again.
	maxPrivateNames = 4 * maxCachedCertificates

	privateNameRetry = 10 * time.Second // a machine name's next check: a browser is waiting for it
)

// States of a private domain in RuntimeStatus.PrivateDomains.
const (
	PrivateDomainReady    = privatedomain.Ready
	PrivateDomainChecking = privatedomain.Checking
	PrivateDomainRefused  = privatedomain.Refused
	PrivateDomainBlocked  = privatedomain.Blocked
)

type privateProof = privatedomain.Proof

// privateDomains holds every OS user's private domains. Each user proves its own: nothing is shared between them.
type privateDomains struct {
	mu       sync.Mutex
	held     map[string]map[string]*privateProof // OS user, domain
	names    map[string]map[string]*privateProof // OS user, <machine>.<domain>; not kept across a restart
	checking map[string]bool                     // OS user
}

// provePrivateDomain and provePrivateName are the checks; tests replace them.
var (
	provePrivateDomain = checkPrivateDomain
	provePrivateName   = checkPrivateName
)

func checkPrivateDomain(ctx context.Context, controlURL, domain string) (bool, error) {
	return privatedomain.Check(ctx, serverKnowsName(controlURL), domain)
}

// checkPrivateName reports whether name leads to this computer in public DNS, as our server sees it, and on this network.
// Only our server and the computer's own resolver learn the name.
func checkPrivateName(ctx context.Context, controlURL, name string) (bool, error) {
	return privatedomain.AllAgree(ctx, []func(context.Context) (bool, error){
		func(ctx context.Context) (bool, error) { return serverKnowsName(controlURL)(ctx, name) },
		func(ctx context.Context) (bool, error) { return splitdns.NameLeadsHere(ctx, net.DefaultResolver, name) },
	})
}

func serverKnowsName(controlURL string) privatedomain.ServerKnows {
	return func(ctx context.Context, name string) (bool, error) {
		serverURL, err := config.NormalizeServerURL(controlURL)
		if err != nil {
			return false, err
		}
		return api.New(serverURL, config.Credential{}, &http.Client{Timeout: privatedomain.CheckTimeout}).CheckPrivateName(ctx, name)
	}
}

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
		if proof.Due(time.Now(), privatedomain.Retry) {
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
				before := proof.State()
				proof.Record(proven, err, time.Now(), privatedomain.Grace)
				if after := proof.State(); after != before {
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
		states[domain] = proof.State()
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
	due := proof.Due(time.Now(), privateNameRetry)
	p.mu.Unlock()
	if due {
		proven, err := provePrivateName(ctx, g.cfg.ControlURL, name)
		p.mu.Lock()
		proof.Record(proven, err, time.Now(), 0) // the name has a record of its own now: at once
		p.mu.Unlock()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case !proof.Verified.IsZero():
		return nil
	case proof.State() == PrivateDomainBlocked:
		return errPrivateNameUnchecked
	}
	return errPrivateNameElsewhere
}
