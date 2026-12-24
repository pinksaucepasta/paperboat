package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/dnsrecords"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

// serverNames are the names of the server's machine at its DNS company. The server makes their records once the machine has joined
// (NodeNames in server/internal/selfhost); pbh only reads them.
type serverNames struct {
	company string // as people know it
	hosts   []string
	address netip.Addr
	list    func(ctx context.Context, name string) ([]dnsrecords.Record, error)
}

const namesTimeout = 3 * time.Minute

// openServerNames takes the company and its key as addDNS put them into extra. nil: the machine is known by a
// name of its own, so its owner makes the records.
func openServerNames(ctx context.Context, extra map[string]string, domain, address string, hosts []string) (*serverNames, error) {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return nil, nil
	}
	var fields map[string]string
	if err := json.Unmarshal([]byte(extra["PAPERBOAT_CERTIFICATES_DNS_SETTINGS"]), &fields); err != nil {
		return nil, err
	}
	account, err := dnsrecords.Open(extra["PAPERBOAT_CERTIFICATES_DNS_PROVIDER"], fields, nil)
	if err != nil {
		return nil, commandError(settingsPath + ": " + err.Error())
	}
	lookup, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	zone, _, err := dnsrecords.Zone(lookup, net.DefaultResolver.LookupNS, domain)
	if err != nil {
		return nil, withMessage("nobody answers for the DNS of "+domain+": check PAPERBOAT_DOMAIN, or register the domain first; nothing was changed", err)
	}
	return &serverNames{company: account.Company().Label, hosts: hosts, address: ip.Unmap(), list: func(ctx context.Context, name string) ([]dnsrecords.Record, error) {
		if name == domain || strings.HasSuffix(name, "."+domain) {
			return account.List(ctx, zone, name)
		}
		other, _, err := dnsrecords.Zone(ctx, net.DefaultResolver.LookupNS, name) // the console may have a name elsewhere
		if err != nil {
			return nil, err
		}
		return account.List(ctx, other, name)
	}}, nil
}

// missing are the names without a record for this machine. A name that leads elsewhere is refused: only its owner may change that.
func (n *serverNames) missing(ctx context.Context) ([]string, error) {
	var missing []string
	for _, host := range n.hosts {
		records, err := n.list(ctx, host)
		if err != nil {
			return nil, commandError(fmt.Sprintf("the records of %s could not be read: %s. Check the key of %s in %s and run pbh apply again", host, err, installation.DNSProvider, settingsPath))
		}
		here := false
		for _, r := range records {
			if !slices.Contains([]string{"A", "AAAA", "CNAME"}, r.Type) {
				continue
			}
			if r.Value != n.address.String() {
				return nil, commandError(fmt.Sprintf("%s already points to %s (%s record), not to this machine (%s). Paperboat never changes a record it did not make: delete it at %s or choose another PAPERBOAT_DOMAIN, then run pbh apply again",
					host, r.Value, r.Type, n.address, n.company))
			}
			here = true
		}
		if !here {
			missing = append(missing, host)
		}
	}
	return missing, nil
}

// wait returns once the server has made every record.
func (n *serverNames) wait(ctx context.Context) error {
	deadline := time.Now().Add(namesTimeout)
	for {
		missing, err := n.missing(ctx)
		if err != nil || len(missing) == 0 {
			return err
		}
		if time.Now().After(deadline) {
			return commandError(fmt.Sprintf("the server runs, but it made no record for %s at %s yet (pbh logs server says why)", strings.Join(missing, " and "), n.company))
		}
		pause(ctx, 3*time.Second)
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}
