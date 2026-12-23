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
	// own is the workspace's own domain, and machines the names it is an ending for. Other names under it are not Paperboat's,
	// so it never stands in a wildcard rule.
	own      string
	machines []string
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
			if i != j && (ending == other || strings.HasSuffix(ending, "."+other)) {
				return Endings{}, fmt.Errorf("%w: %q is the same as or below %q", ErrInvalid, ending, other)
			}
		}
	}
	return Endings{canonical: canonical, all: slices.Clone(endings)}, nil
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

// WithOwn adds the workspace's own domain as the ending shown first for machines, and only for them. A domain New would refuse,
// or one that overlaps another ending, adds nothing.
func (e Endings) WithOwn(domain string, machines []string) Endings {
	if _, err := New(domain, append([]string{domain}, e.all...)); err != nil || e.canonical == "" {
		return e
	}
	e.own, e.machines = domain, slices.DeleteFunc(slices.Clone(machines), func(name string) bool {
		return strings.Contains(name, ".") || unsafe(name+"."+domain) != ""
	})
	return e
}

// Own is the workspace's own domain and the machine names it is an ending for.
func (e Endings) Own() (domain string, machines []string) { return e.own, slices.Clone(e.machines) }

// hasOwn reports whether name, or the machine a service name is under, works under the own domain.
func (e Endings) hasOwn(name string) bool {
	return e.own != "" && slices.Contains(e.machines, strings.ToLower(name[strings.LastIndexByte(name, '.')+1:]))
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
	hosts := make([]string, 0, len(e.all)+1)
	if e.hasOwn(name) {
		hosts = append(hosts, name+"."+e.own)
	}
	for _, ending := range e.all {
		hosts = append(hosts, name+"."+ending)
	}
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
	if name, ok := strings.CutSuffix(host, "."+e.own); ok && e.hasOwn(name) {
		return name, true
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

// OwnHost is host under the workspace's own domain when its machine has a name there, else host: for an address a browser opens,
// where the other endings do not hold.
func (e Endings) OwnHost(host string) string {
	if name, ok := e.Cut(host); ok && e.hasOwn(name) {
		return name + "." + e.own
	}
	return host
}

// Without leaves out the endings drop names; the canonical one always stays.
func (e Endings) Without(drop func(ending string) bool) Endings {
	e.all = slices.DeleteFunc(slices.Clone(e.all), func(ending string) bool { return ending != e.canonical && drop(ending) })
	if e.own != "" && drop(e.own) {
		e.own, e.machines = "", nil
	}
	return e
}
