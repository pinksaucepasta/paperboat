// Package sshnames is the list of endings a machine's SSH name works under: `ssh user@homelab.<ending>` means the same
// machine for every one of them. The server publishes the list from its configuration and the clients put it in the
// managed OpenSSH configuration, so both refuse the same unsafe lists: whoever chooses an ending decides which names
// get the managed key and Paperboat's host trust on every computer.
package sshnames

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// MaxEndings bounds the list: each ending is one more name per machine in the OpenSSH configuration and known hosts.
const MaxEndings = 8

// ErrInvalid is a list of endings that must not reach an OpenSSH configuration.
var ErrInvalid = errors.New("SSH name endings are invalid")

// privateNames are single labels that networks already use for their own hosts or that are reserved (RFC 6761, RFC 6762,
// RFC 9476, ICANN's private-use and name-collision labels): taking `*.<label>` would take over the user's own SSH hosts.
var privateNames = []string{"alt", "corp", "example", "home", "internal", "intranet", "invalid", "lan", "local", "localdomain", "localhost", "mail", "onion", "private", "test"}

// Endings is a checked list. The canonical ending is the machine's identity inside Paperboat (host keys, certificates,
// routes): every accepted name is turned into it where it enters. The zero value accepts no name.
type Endings struct {
	canonical string
	all       []string
	// The machines' other domains, in the order they are shown: before the endings above, and after them.
	first, rest []Domain
}

// Domain is a domain machine names work under beside the server's own: the workspace's or one the server's admin added. Only
// Machines are Paperboat's there and every other name is somebody's website, so it never stands in a wildcard rule.
type Domain struct {
	Name     string   `json:"name"`
	Machines []string `json:"machines,omitempty"`
}

// has reports whether name, or the machine a service name is under, works under the domain.
func (d Domain) has(name string) bool {
	return slices.Contains(d.Machines, strings.ToLower(name[strings.LastIndexByte(name, '.')+1:]))
}

// New checks endings, in the order they are preferred (the first is the one shown). canonical must be one of them.
func New(canonical string, endings []string) (Endings, error) {
	if len(endings) == 0 || len(endings) > MaxEndings {
		return Endings{}, fmt.Errorf("%w: between 1 and %d endings are needed", ErrInvalid, MaxEndings)
	}
	if !strings.Contains(canonical, ".") || !slices.Contains(endings, canonical) {
		return Endings{}, fmt.Errorf("%w: the local access domain must be a DNS domain and one of them", ErrInvalid)
	}
	for i, ending := range endings {
		if reason := unsafe(ending); reason != "" {
			return Endings{}, fmt.Errorf("%w: %q %s", ErrInvalid, ending, reason)
		}
		for j, other := range endings {
			// `Host *.<ending> !*.*.<ending>` tells a machine from a service by counting labels, so no ending may hold another.
			if i != j && Overlap(ending, other) {
				return Endings{}, fmt.Errorf("%w: %q is the same as, above or below %q", ErrInvalid, ending, other)
			}
		}
	}
	return Endings{canonical: canonical, all: slices.Clone(endings)}, nil
}

// Overlap reports whether two domains are the same or one is under the other.
func Overlap(a, b string) bool {
	return a == b || strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a)
}

// unsafe says why ending cannot be one, or "".
func unsafe(ending string) string {
	if len(ending) > 253 {
		return "is too long"
	}
	labels := strings.Split(ending, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return "is not a lowercase DNS name"
		}
	}
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return "ends like an IP address"
	}
	if slices.Contains(privateNames, ending) {
		return "is used by private networks"
	}
	// A listed suffix (com, co.uk, github.io) holds other people's hosts. An unlisted single label is its own suffix by the
	// list's default rule, and not listed.
	if suffix, icann := publicsuffix.PublicSuffix(ending); suffix == ending && (icann || len(labels) > 1) {
		return "is a public suffix"
	}
	return ""
}

// Canonical is the ending that is the identity inside Paperboat, "" for the zero value.
func (e Endings) Canonical() string { return e.canonical }

// WithDomains adds the domains the server lists for the workspace's machines, the one to show first at the front; the canonical
// one stands for the endings e has. A domain New would refuse, or one that overlaps another, adds nothing.
func (e Endings) WithDomains(domains []Domain) Endings {
	if e.canonical == "" {
		return e
	}
	e.first, e.rest = nil, nil
	list, taken := &e.first, slices.Clone(e.all)
	for _, domain := range domains {
		if domain.Name == e.canonical {
			list = &e.rest
			continue
		}
		if unsafe(domain.Name) != "" || slices.ContainsFunc(taken, func(other string) bool { return Overlap(domain.Name, other) }) {
			continue
		}
		taken = append(taken, domain.Name)
		*list = append(*list, Domain{domain.Name, slices.DeleteFunc(slices.Clone(domain.Machines), func(name string) bool {
			return strings.Contains(name, ".") || unsafe(name+"."+domain.Name) != ""
		})})
	}
	return e
}

// Domains is what WithDomains takes: every domain machine names work under, the one to show first at the front. The canonical
// one holds for all names, so it lists no machines.
func (e Endings) Domains() []Domain {
	if e.canonical == "" {
		return nil
	}
	return slices.Concat(e.first, []Domain{{Name: e.canonical}}, e.rest)
}

// ShownDomain is the domain to show machine names under, "" for the zero value.
func (e Endings) ShownDomain() string {
	if e.canonical == "" {
		return ""
	}
	return e.Domains()[0].Name
}

// DomainOf is the one of Domains host is under, whether a machine has that name or not, or "".
func (e Endings) DomainOf(host string) string {
	for _, domain := range e.Domains() {
		if strings.HasSuffix(host, "."+domain.Name) {
			return domain.Name
		}
	}
	return ""
}

// All is every ending that holds for all names, the shown one first.
func (e Endings) All() []string { return slices.Clone(e.all) }

// Shown is the ending to show people, "" for the zero value.
func (e Endings) Shown() string {
	if len(e.all) == 0 {
		return ""
	}
	return e.all[0]
}

// Hosts is name under every ending it has, the shown one first.
func (e Endings) Hosts(name string) []string {
	var hosts []string
	under := func(domains []Domain) {
		for _, domain := range domains {
			if domain.has(name) {
				hosts = append(hosts, name+"."+domain.Name)
			}
		}
	}
	under(e.first)
	for _, ending := range e.all {
		hosts = append(hosts, name+"."+ending)
	}
	under(e.rest)
	return hosts
}

// Cut takes a known ending off host: "nas.homelab" for nas.homelab.<any ending>. The name is lowercase.
func (e Endings) Cut(host string) (name string, ok bool) {
	host = strings.ToLower(strings.TrimSpace(host))
	for _, ending := range e.all {
		if name, ok := strings.CutSuffix(host, "."+ending); ok && name != "" {
			return name, true
		}
	}
	for _, domain := range slices.Concat(e.first, e.rest) {
		if name, ok := strings.CutSuffix(host, "."+domain.Name); ok && domain.has(name) {
			return name, true
		}
	}
	return "", false
}

// ShownHost is host with its ending replaced by the shown one, for an ssh command or hint. A host under no ending stays
// as it is.
func (e Endings) ShownHost(host string) string {
	if name, ok := e.Cut(host); ok {
		return e.Hosts(name)[0]
	}
	return host
}

// BrowserHost is host under the shown domain its machine has a name in, for an address a browser opens: the endings that are
// only for SSH do not hold there. A host under no domain shown before the canonical one stays as it is.
func (e Endings) BrowserHost(host string) string {
	if name, ok := e.Cut(host); ok {
		for _, domain := range e.first {
			if domain.has(name) {
				return name + "." + domain.Name
			}
		}
	}
	return host
}

// Without leaves out the endings drop names; the canonical one always stays.
func (e Endings) Without(drop func(ending string) bool) Endings {
	e.all = slices.DeleteFunc(slices.Clone(e.all), func(ending string) bool { return ending != e.canonical && drop(ending) })
	dropped := func(domain Domain) bool { return drop(domain.Name) }
	e.first, e.rest = slices.DeleteFunc(slices.Clone(e.first), dropped), slices.DeleteFunc(slices.Clone(e.rest), dropped)
	return e
}
