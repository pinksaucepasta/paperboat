package workspacedomain

import (
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"slices"
	"strings"
	"time"

	"github.com/miekg/dns"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// What a workspace domain is for, chosen when it is added and never changed.
const (
	PurposeTunnels = "tunnels" // public names of tunnels, through our edges
	PurposePrivate = "private" // private access: homelab.<domain>, answered by the workspace's own computers and phones
)

// privateRouting is the purpose of the one record a private domain's names need.
const privateRouting = "private_access"

// PrivateAddress is where every computer's own Paperboat answers private names (cli splitdns.BrowserGatewayIP). Public DNS
// only says that; no server or edge is behind it.
const PrivateAddress = "127.100.0.1"

// maxInstallationDomains is how many private domains the installation can have: with a workspace's own they are as many as a
// computer's machine guard takes (cli/internal/machineguard MaxPrivateDomains).
const maxInstallationDomains = 7

// SetDefault makes the installation's domain id the one shown to workspaces without one of their own, once it is ready; "" the
// server's own.
func (s *Service) SetDefault(ctx context.Context, actor, id string) error {
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		q := tx.Queries()
		held, err := q.ListWorkspaceDomains(ctx, dbsqlc.ListWorkspaceDomainsParams{RowLimit: maxInstallationDomains})
		if err != nil {
			return err
		}
		was := slices.IndexFunc(held, func(row dbsqlc.WorkspaceDomain) bool { return row.IsDefault })
		next := slices.IndexFunc(held, func(row dbsqlc.WorkspaceDomain) bool { return row.ID == id })
		switch {
		case id != "" && next < 0:
			return ErrNotFound
		case was == next:
			return nil
		}
		if was >= 0 {
			if err := q.SetDefaultPrivateDomain(ctx, dbsqlc.SetDefaultPrivateDomainParams{ID: held[was].ID, IsDefault: false, Now: s.now()}); err != nil {
				return err
			}
		}
		if next >= 0 {
			if err := q.SetDefaultPrivateDomain(ctx, dbsqlc.SetDefaultPrivateDomainParams{ID: id, IsDefault: true, Now: s.now()}); err != nil {
				return err
			}
		} else {
			id = s.cfg.LocalDomain // no row names it
		}
		return s.changed(ctx, tx, actor, "default_changed", id, nil)
	})
}

// PrivateExistsError names the workspace's private domain when a second one is added.
type PrivateExistsError struct{ Hostname string }

func (e *PrivateExistsError) Error() string { return ErrPrivateExists.Error() }
func (e *PrivateExistsError) Unwrap() error { return ErrPrivateExists }

// checkPrivate refuses a domain that could not stand next to the names every machine already has.
func (s *Service) checkPrivate(hostname string) error {
	if s.cfg.LocalDomain == "" {
		return ErrUnavailable
	}
	if _, err := sshnames.New(s.cfg.LocalDomain, append(slices.Clone(s.cfg.SSHEndings), hostname)); err != nil {
		return fmt.Errorf("%w: %w", ErrReserved, err)
	}
	return nil
}

// verificationName is where the ownership CNAME goes. A private domain's is not _acme-challenge: that one would let us order a
// public certificate for its names.
func verificationName(row dbsqlc.WorkspaceDomain) string {
	if row.Purpose == PurposePrivate {
		return "_paperboat." + row.Hostname
	}
	return "_acme-challenge." + row.Hostname
}

// privateRecords are the ownership CNAME and one wildcard. There is none for the domain itself, so a website there stays.
func (s *Service) privateRecords(row dbsqlc.WorkspaceDomain) ([]Record, error) {
	challenge, err := tunnelcert.WorkspaceChallengeTarget(row.ChallengeReference, row.Hostname, s.cfg.ChallengeZone)
	if err != nil {
		return nil, err
	}
	return []Record{
		{Name: verificationName(row), Type: "CNAME", Value: challenge, Purpose: "verification", Required: true},
		{Name: "*." + row.Hostname, Type: "A", Value: PrivateAddress, Purpose: privateRouting, Required: true},
	}, nil
}

// privateReady is whether public DNS sends row's names to a computer's own Paperboat. A lookup that failed proves nothing and
// keeps the last answer: names on every computer of the workspace follow it.
func privateReady(row dbsqlc.WorkspaceDomain, records []Record) bool {
	for _, r := range records {
		if r.Purpose == privateRouting {
			return r.Status == RecordVerified || r.Status == RecordPending && row.PrivateReady
		}
	}
	return false
}

// Bounds of CheckPrivateName, which anybody may ask and which waits for the DNS servers of somebody else's domain. A domain's
// checks share one lane with few others, so servers that never answer hold up only that lane.
const (
	nameCheckTimeout = 3 * time.Second // below the machine guard's own (cli/internal/machineguard privateCheckTimeout)
	nameCheckLanes   = 64
	nameCheckLane    = 8 // at once
)

func newNameCheckLanes() []chan struct{} {
	lanes := make([]chan struct{}, nameCheckLanes)
	for i := range lanes {
		lanes[i] = make(chan struct{}, nameCheckLane)
	}
	return lanes
}

// CheckPrivateName reports whether name is one label under a private domain verified here that public DNS answers with
// PrivateAddress and nothing else: what a computer's machine guard asks before it signs a certificate for the name. Any other name
// is not looked up, so this is no open resolver. A record of the name's own (www.<domain>) stands in for the wildcard: false.
func (s *Service) CheckPrivateName(ctx context.Context, name string) (bool, error) {
	label, domain, _ := strings.Cut(name, ".")
	if !labelPattern.MatchString(label) || len(name) > 253 {
		return false, nil
	}
	verified, err := s.db.Queries().VerifiedPrivateDomainExists(ctx, domain)
	if err != nil || !verified {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, nameCheckTimeout)
	defer cancel()
	lane := s.nameChecks[maphash.String(s.laneSeed, domain)%uint64(len(s.nameChecks))]
	select {
	case lane <- struct{}{}:
		defer func() { <-lane }()
	case <-ctx.Done():
		return false, errors.New("too many private names are being checked")
	}
	want := map[uint16][]string{dns.TypeA: {PrivateAddress}, dns.TypeAAAA: nil, dns.TypeCNAME: nil}
	for qtype, values := range want {
		got, err := s.lookup(ctx, name, qtype)
		if err != nil {
			return false, err
		}
		if !slices.Equal(got, values) {
			return false, nil
		}
	}
	return true, nil
}
