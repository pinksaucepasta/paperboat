package workspacedomain

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/miekg/dns"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// What a workspace domain is for, chosen when it is added and never changed.
const (
	PurposeTunnels = "tunnels" // public names of tunnels and previews, through our edges
	PurposePrivate = "private" // private access: homelab.<domain>, answered by the workspace's own computers and phones
)

// privateRouting is the purpose of the one record a private domain's names need.
const privateRouting = "private_access"

// PrivateAddress is where every computer's own Paperboat answers private names (cli splitdns.BrowserGatewayIP). Public DNS
// only says that; no server or edge is behind it.
const PrivateAddress = "127.100.0.1"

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

// NameCheck is what a computer's machine guard asks before it signs a certificate for a private name (cli/internal/machineguard).
type NameCheck struct {
	PrivateDomain    bool `json:"private_domain"`     // one label under a private domain verified here
	PointsToComputer bool `json:"points_to_computer"` // public DNS answers it with PrivateAddress and nothing else
}

// CheckPrivateName looks up name in public DNS only when it is under a private domain verified here, so this is no open resolver.
// A record of the name's own (www.<domain>) stands in for the wildcard and makes PointsToComputer false.
func (s *Service) CheckPrivateName(ctx context.Context, name string) (NameCheck, error) {
	label, domain, _ := strings.Cut(name, ".")
	if !labelPattern.MatchString(label) || len(name) > 253 {
		return NameCheck{}, nil
	}
	verified, err := s.db.Queries().VerifiedPrivateDomainExists(ctx, domain)
	if err != nil || !verified {
		return NameCheck{}, err
	}
	want := map[uint16][]string{dns.TypeA: {PrivateAddress}, dns.TypeAAAA: nil, dns.TypeCNAME: nil}
	for qtype, values := range want {
		got, err := s.lookup(ctx, name, qtype)
		if err != nil {
			return NameCheck{}, err
		}
		if !slices.Equal(got, values) {
			return NameCheck{PrivateDomain: true}, nil
		}
	}
	return NameCheck{PrivateDomain: true, PointsToComputer: true}, nil
}
