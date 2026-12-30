package workspacedomain

import (
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/miekg/dns"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
	"github.com/pinksaucepasta/paperboat/shared/certrenewal"
	"github.com/pinksaucepasta/paperboat/shared/dnsrecords"
	"golang.org/x/sync/errgroup"
)

const (
	dnsRetryMin      = 30 * time.Second
	dnsRetryMax      = 30 * time.Minute
	dnsVerifiedEvery = time.Hour
	dnsPrivateEvery  = 5 * time.Minute // while a verified private domain's names do not answer yet
	// A domain that stays unproven is checked at the slowest pace until the user asks again (Check).
	dnsFailedAfter = 8
	// checkTimeout bounds all lookups of one check of a domain, and checksAtOnce how many domains are checked side by side.
	checkTimeout = 10 * time.Second
	checksAtOnce = 8
)

// DNSLookup returns name's answers of type qtype: the CNAME target (not followed) for dns.TypeCNAME, the
// addresses (CNAMEs followed by the resolver) for A and AAAA; lowercase, no trailing dot, none when absent.
type DNSLookup func(ctx context.Context, name string, qtype uint16) ([]string, error)

// NamesIssuer orders one certificate for several names (tunnelcert.ACMEIssuer).
type NamesIssuer interface {
	IssueDNS01Names(context.Context, tunnelcert.Domain, []string) (tunnelcert.CertificateBundle, error)
}

type WorkerConfig struct {
	Lookup             DNSLookup   // nil: the system resolvers
	Authoritative      DNSLookup   // root names; nil: Lookup when given, else the domain's own name servers
	Issuer             NamesIssuer // nil: certificates are not issued (http-01 deployments cannot issue wildcards)
	CAA                tunnelcert.CAAInspector
	Keys               tunnelcert.MasterKeySource
	MasterKeyReference string
	IssuerName         string
	OwnerID            string
	Renewals           *certrenewal.Schedule // nil: the shared fallback only
	LockTTL            time.Duration
	MaxLifetime        time.Duration
	Mail               config.TransactionalMail // zero: no mail server, nothing is mailed
}

// Worker checks workspace domains' verification CNAMEs and issues their wildcard certificates. It also
// serves those certificates to the hostnames under each domain (tunnelcert.WorkspaceCertificateSource).
type Worker struct {
	db    *db.DB
	cfg   Config
	wc    WorkerConfig
	locks *tunnelcert.SQLIssuanceLock
	now   func() time.Time
}

func NewWorker(database *db.DB, cfg Config, wc WorkerConfig) (*Worker, error) {
	locks, err := tunnelcert.NewSQLIssuanceLock(database)
	if err != nil {
		return nil, err
	}
	if wc.Authoritative == nil {
		wc.Authoritative = wc.Lookup // a caller's resolver answers for both
	}
	if wc.Lookup == nil {
		wc.Lookup = SystemDNS
	}
	if wc.Authoritative == nil {
		wc.Authoritative = OwnServersDNS
	}
	if wc.LockTTL <= 0 {
		wc.LockTTL = 10 * time.Minute
	}
	if wc.IssuerName == "" {
		wc.IssuerName = "letsencrypt"
	}
	return &Worker{db: database, cfg: cfg, wc: wc, locks: locks, now: func() time.Time { return time.Now().UTC() }}, nil
}

// CheckDNS is one pass of the due DNS checks, a few side by side: a name server that does not answer holds up its own domain only.
func (w *Worker) CheckDNS(ctx context.Context, limit int) error {
	now := w.now()
	rows, err := w.db.Queries().ListDueWorkspaceDomainDNS(ctx, dbsqlc.ListDueWorkspaceDomainDNSParams{Now: now, RowLimit: int32(limit)})
	if err != nil {
		return err
	}
	var group errgroup.Group
	group.SetLimit(checksAtOnce)
	for _, row := range rows {
		group.Go(func() error {
			if err := w.checkDNS(ctx, row, now); err != nil {
				workers.IterationFailure(ctx, "workspace_domain_dns", "dns_check_failed", err)
			}
			return nil
		})
	}
	return group.Wait()
}

// IssueCertificates is one pass of the due certificates. It runs apart from CheckDNS, whose lookups can be slow.
func (w *Worker) IssueCertificates(ctx context.Context, limit int) error {
	if w.wc.Issuer == nil {
		return nil
	}
	now := w.now()
	if sweeper, ok := w.wc.Issuer.(interface{ SweepStaleChallenges(context.Context) error }); ok {
		if err := sweeper.SweepStaleChallenges(ctx); err != nil {
			slog.WarnContext(ctx, "stale ACME challenge records were not all removed; retrying at the next sweep", "error", err)
		}
	}
	if err := w.planRenewals(ctx, now, limit); err != nil {
		return err
	}
	due, err := w.db.Queries().ListDueWorkspaceDomainCertificates(ctx, dbsqlc.ListDueWorkspaceDomainCertificatesParams{
		Now: sql.NullTime{Time: now, Valid: true}, RowLimit: int32(limit)})
	if err != nil {
		return err
	}
	for _, row := range due {
		if err := w.issue(ctx, row); errors.Is(err, ErrNotVerified) {
			continue // lost authority, not an issuer failure: no backoff once it is verified again
		} else if err != nil {
			code := certificateFailureCode(err)
			retry := now.Add(certrenewal.RetryDelay(int(row.CertificateAttempts) + 1))
			if markErr := w.db.Queries().MarkWorkspaceDomainCertificateFailure(ctx, dbsqlc.MarkWorkspaceDomainCertificateFailureParams{
				ID: row.ID, FailureCode: sql.NullString{String: code, Valid: true}, RetryAt: sql.NullTime{Time: retry, Valid: true}, Now: w.now()}); markErr != nil {
				return errors.Join(err, markErr)
			}
			workers.IterationFailure(ctx, "workspace_domain_certificate", code, err)
			// An order that outlived its lock may fail after another server renewed: then there is nothing to tell.
			ends, endsErr := w.db.Queries().GetWorkspaceDomainCertificateExpiry(ctx, row.ID)
			if endsErr == nil && ends.Time.Equal(row.CertificateExpiresAt.Time) {
				endsErr = w.tellRenewalFailed(ctx, row, code)
			}
			if endsErr != nil {
				workers.IterationFailure(ctx, "workspace_domain_certificate", "renewal_mail", endsErr)
			}
		}
	}
	return nil
}

// planRenewals asks the CA when the certificates whose last answer is old should be renewed.
func (w *Worker) planRenewals(ctx context.Context, now time.Time, limit int) error {
	rows, err := w.db.Queries().ListWorkspaceDomainsToPlanRenewal(ctx, dbsqlc.ListWorkspaceDomainsToPlanRenewalParams{
		Now: sql.NullTime{Time: now, Valid: true}, RowLimit: int32(limit)})
	if err != nil {
		return err
	}
	for _, row := range rows {
		params := dbsqlc.SetWorkspaceDomainRenewalPlanParams{ID: row.ID, CertificateFingerprint: row.CertificateFingerprint,
			CheckAt: sql.NullTime{Time: now.Add(time.Hour), Valid: true}}
		leaf, err := w.leaf(ctx, row)
		if err != nil { // a certificate that cannot be opened can only be replaced
			workers.IterationFailure(ctx, "workspace_domain_certificate", "certificate_unreadable", err)
			params.RenewalAt = sql.NullTime{Time: now, Valid: true}
		} else {
			plan := w.wc.Renewals.Plan(ctx, leaf, now)
			params.CheckAt.Time = plan.CheckAt
			if plan.FromCA || !row.CertificateRenewalAt.Valid {
				params.RenewalAt = sql.NullTime{Time: plan.RenewAt, Valid: true}
			}
		}
		if err := w.db.Queries().SetWorkspaceDomainRenewalPlan(ctx, params); err != nil {
			return err
		}
	}
	return nil
}

// leaf is the domain's stored certificate.
func (w *Worker) leaf(ctx context.Context, row dbsqlc.WorkspaceDomain) (*x509.Certificate, error) {
	bundle, err := tunnelcert.OpenParts(ctx, w.wc.Keys, row.MasterKeyReference.String, row.CertificateCiphertext, row.PrivateKeyCiphertext)
	if err != nil {
		return nil, err
	}
	clear(bundle.PrivateKeyPEM)
	return certrenewal.Leaf(bundle.CertificatePEM)
}

func (w *Worker) checkDNS(ctx context.Context, row dbsqlc.WorkspaceDomain, now time.Time) error {
	want, err := tunnelcert.WorkspaceChallengeTarget(row.ChallengeReference, row.Hostname, w.cfg.ChallengeZone)
	if err != nil {
		return err
	}
	name := verificationName(row)
	lookupCtx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	answers, lookupErr := w.wc.Lookup(lookupCtx, name, dns.TypeCNAME)
	got := ""
	if len(answers) > 0 {
		got = answers[0]
	}
	state, code, observed := "pending", "", []string{}
	switch {
	case lookupErr != nil:
		code = "dns_unavailable"
		state = row.OwnershipState // a resolver failure proves nothing either way
	case got == "":
		code = "dns_not_found"
	case got != want:
		code = "wrong_record"
		observed = []string{name + " CNAME " + got}
	default:
		state, observed = "verified", []string{name + " CNAME " + got}
	}
	if state == "pending" && row.VerificationAttempts+1 >= dnsFailedAfter {
		state = "failed"
	}
	next := now.Add(dnsVerifiedEvery)
	if state != "verified" {
		next = now.Add(dnsBackoff(row.VerificationAttempts))
	}
	ready := row.PrivateReady
	// Routing records are observed for the view only; they never change ownership state.
	// A failure here leaves the routing records pending in the view and the ownership result still applies.
	if uses, err := listUses(ctx, w.db.Queries(), []string{row.ID}); err != nil {
		workers.IterationFailure(ctx, "workspace_domain_routing", "routing_records", err)
	} else if records, err := (&Service{db: w.db, cfg: w.cfg}).Records(ctx, row, apexInUse(uses[row.ID], row.Hostname)); err != nil {
		workers.IterationFailure(ctx, "workspace_domain_routing", "routing_records", err)
	} else {
		var before []string
		_ = json.Unmarshal(row.ObservedRecords, &before)
		observed = append(observed, keepRegions(observeRouting(lookupCtx, w.wc.Lookup, w.wc.Authoritative, records), before, records)...)
		applyStatus(row, records, observed, nil) // only privateReady reads these statuses: no ANAME
		ready = privateReady(row, records)
		if row.Purpose == PurposePrivate && !ready {
			next = now.Add(min(next.Sub(now), dnsPrivateEvery))
		}
	}
	raw, err := json.Marshal(observed)
	if err != nil {
		return err
	}
	// Told before the domain is withdrawn and never holding that up: the same check run again makes the same key.
	if row.Purpose == PurposeTunnels && row.OwnershipState == "verified" && state != "verified" {
		if err := w.tellVerificationLost(ctx, row, name, want); err != nil {
			workers.IterationFailure(ctx, "workspace_domain_check", "verification_lost_mail", err)
		}
	}
	return w.db.Queries().ApplyWorkspaceDomainDNSObservation(ctx, dbsqlc.ApplyWorkspaceDomainDNSObservationParams{
		ID: row.ID, OwnershipState: state, DnsFailureCode: sql.NullString{String: code, Valid: code != ""},
		ObservedRecords: raw, PrivateReady: ready, Now: sql.NullTime{Time: now, Valid: true}, NextCheckAt: next})
}

func dnsBackoff(attempts int32) time.Duration {
	delay := dnsRetryMin
	for i := int32(0); i < attempts && delay < dnsRetryMax; i++ {
		delay *= 2
	}
	return min(delay, dnsRetryMax)
}

// issue orders the domain's certificate for the domain and *.domain through the delegated _acme-challenge
// CNAME (the record that verified it), seals it with the certificate master key and stores it.
func (w *Worker) issue(ctx context.Context, row dbsqlc.WorkspaceDomain) error {
	now := w.now()
	locked, err := w.locks.Acquire(ctx, row.ID, w.wc.OwnerID, 1, now, now.Add(w.wc.LockTTL))
	if err != nil {
		return err
	}
	if !locked {
		return nil // another server instance is issuing it
	}
	defer func() { _ = w.locks.ReleaseGeneration(context.Background(), row.ID, w.wc.OwnerID, 1) }()
	if w.wc.CAA != nil {
		caa, err := w.wc.CAA.Check(ctx, row.Hostname, w.wc.IssuerName)
		if err != nil {
			return fmt.Errorf("%w: %w", tunnelcert.ErrCAAUnavailable, err)
		}
		if caa.State != "ready" && caa.State != "not_applicable" {
			return tunnelcert.ErrCAABlocked
		}
	}
	wildcard := "*." + row.Hostname
	domain := tunnelcert.Domain{ID: row.ID, AccountID: row.AccountID.String, TargetKind: tunnelcert.TargetWorkspaceDomain, Hostname: wildcard,
		ChallengeReference: row.ChallengeReference, Generation: 1, Strategy: tunnelcert.StrategyDelegatedDNS01, Issuer: w.wc.IssuerName}
	// The due list may be stale: the domain must still be verified right before the order starts (after CAA).
	// A lapse after this read can still cost a CA order, but the conditional store below keeps nothing.
	if verified, err := w.db.Queries().ListVerifiedWorkspaceDomainIDs(ctx, []string{row.ID}); err != nil {
		return err
	} else if len(verified) == 0 {
		return ErrNotVerified
	}
	if row.MasterKeyReference.Valid {
		domain.Replaces, _ = w.leaf(ctx, row) // without it the order only loses its rate-limit exemption
	}
	bundle, err := w.wc.Issuer.IssueDNS01Names(ctx, domain, []string{wildcard, row.Hostname})
	if err != nil {
		return err
	}
	defer clear(bundle.PrivateKeyPEM)
	bundle.Issuer = w.wc.IssuerName
	identity, err := bundle.Validate(wildcard, w.now(), w.wc.MaxLifetime)
	if err != nil {
		return err
	}
	if _, err := bundle.Validate(row.Hostname, w.now(), w.wc.MaxLifetime); err != nil {
		return err
	}
	leaf, err := certrenewal.Leaf(bundle.CertificatePEM)
	if err != nil {
		return err
	}
	certificate, key, err := tunnelcert.SealParts(ctx, w.wc.Keys, w.wc.MasterKeyReference, bundle)
	if err != nil {
		return err
	}
	stored, err := w.db.Queries().StoreWorkspaceDomainCertificate(ctx, dbsqlc.StoreWorkspaceDomainCertificateParams{ID: row.ID,
		MasterKeyReference: sql.NullString{String: w.wc.MasterKeyReference, Valid: true}, CertificateCiphertext: certificate, PrivateKeyCiphertext: key,
		CertificateFingerprint: identity.Fingerprint[:], CertificateExpiresAt: sql.NullTime{Time: identity.NotAfter, Valid: true},
		CertificateRenewalAt: sql.NullTime{Time: certrenewal.Fallback(leaf), Valid: true}, Now: w.now()})
	if err == nil && stored == 0 {
		return ErrNotVerified // lapsed (or removed) while the order ran: the certificate is discarded
	}
	return err
}

// WorkspaceCertificate opens a domain's current certificate for a hostname under it.
func (w *Worker) WorkspaceCertificate(ctx context.Context, accountID, id string) (tunnelcert.CertificateBundle, error) {
	var row dbsqlc.WorkspaceDomain
	err := w.db.Pool().QueryRow(ctx, `SELECT master_key_reference,certificate_ciphertext,private_key_ciphertext,certificate_expires_at,ownership_state
 FROM paperboat.workspace_domains WHERE id=$1`, id).Scan(&row.MasterKeyReference, &row.CertificateCiphertext, &row.PrivateKeyCiphertext, &row.CertificateExpiresAt, &row.OwnershipState)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (!row.MasterKeyReference.Valid || row.OwnershipState != "verified") {
		return tunnelcert.CertificateBundle{}, tunnelcert.ErrWorkspaceCertificatePending
	}
	if err != nil {
		return tunnelcert.CertificateBundle{}, err
	}
	bundle, err := tunnelcert.OpenParts(ctx, w.wc.Keys, row.MasterKeyReference.String, row.CertificateCiphertext, row.PrivateKeyCiphertext)
	if err != nil {
		return tunnelcert.CertificateBundle{}, err
	}
	bundle.Issuer, bundle.NotAfter = w.wc.IssuerName, row.CertificateExpiresAt.Time
	return bundle, nil
}

func certificateFailureCode(err error) string {
	switch {
	case errors.Is(err, tunnelcert.ErrIssuerRateLimited):
		return "issuer_rate_limited"
	case errors.Is(err, tunnelcert.ErrCAABlocked):
		return "caa_blocked"
	case errors.Is(err, tunnelcert.ErrCAAUnavailable):
		return "caa_unavailable"
	case errors.Is(err, tunnelcert.ErrDNSChallengePending):
		return "dns_challenge_pending"
	case errors.Is(err, tunnelcert.ErrDNSChallengeUnavailable):
		return "dns_challenge_unavailable"
	case errors.Is(err, tunnelcert.ErrCertificateInvalid):
		return "certificate_invalid"
	default:
		return "issuer_unavailable"
	}
}

// SystemDNS asks the resolvers in /etc/resolv.conf for name's qtype answers (see DNSLookup).
func SystemDNS(ctx context.Context, name string, qtype uint16) ([]string, error) {
	config, err := dns.ClientConfigFromFile("/etc/resolv.conf")
	if err != nil || len(config.Servers) == 0 {
		return nil, errors.New("DNS resolver configuration is unavailable")
	}
	return askDNS(ctx, config.Servers, config.Port, name, qtype)
}

// OwnServersDNS is SystemDNS put to the name servers of name's zone, as ZoneResolver asks them for the server's own names.
// Only public ones: anyone's domain may name any address.
func OwnServersDNS(ctx context.Context, name string, qtype uint16) ([]string, error) {
	_, hosts, err := dnsrecords.Zone(ctx, net.DefaultResolver.LookupNS, name)
	if err != nil {
		return nil, err
	}
	carrierNAT := netip.MustParsePrefix("100.64.0.0/10")
	var servers []string
	for _, host := range hosts[:min(len(hosts), 4)] {
		addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
		if err != nil {
			continue // another name server may do
		}
		for _, a := range addresses {
			if a = a.Unmap(); a.IsGlobalUnicast() && !a.IsPrivate() && !carrierNAT.Contains(a) {
				servers = append(servers, a.String())
			}
		}
	}
	if len(servers) == 0 {
		return nil, errors.New("the domain's name servers have no public address")
	}
	return askDNS(ctx, servers, "53", name, qtype)
}

// askDNS asks servers in turn for name's qtype answers until one answers.
func askDNS(ctx context.Context, servers []string, port, name string, qtype uint16) ([]string, error) {
	message := new(dns.Msg)
	message.SetQuestion(dns.Fqdn(name), qtype)
	client := &dns.Client{Timeout: 5 * time.Second}
	var lastErr error
	for _, server := range servers {
		reply, _, err := client.ExchangeContext(ctx, message, net.JoinHostPort(server, port))
		if err == nil && reply.Truncated { // the full answer is only over TCP
			reply, _, err = (&dns.Client{Net: "tcp", Timeout: 5 * time.Second}).ExchangeContext(ctx, message, net.JoinHostPort(server, port))
		}
		if err != nil {
			lastErr = err
			continue
		}
		if reply.Rcode != dns.RcodeSuccess && reply.Rcode != dns.RcodeNameError {
			lastErr = fmt.Errorf("DNS answered %s", dns.RcodeToString[reply.Rcode])
			continue
		}
		var out []string
		for _, answer := range reply.Answer {
			switch rr := answer.(type) {
			case *dns.CNAME:
				if qtype == dns.TypeCNAME && strings.EqualFold(strings.TrimSuffix(rr.Hdr.Name, "."), name) {
					return []string{strings.ToLower(strings.TrimSuffix(rr.Target, "."))}, nil
				}
			case *dns.A:
				if qtype == dns.TypeA {
					out = append(out, rr.A.String())
				}
			case *dns.AAAA:
				if qtype == dns.TypeAAAA {
					out = append(out, rr.AAAA.String())
				}
			case *dns.TXT:
				if qtype == dns.TypeTXT {
					out = append(out, strings.Join(rr.Txt, ""))
				}
			}
			if len(out) == maxObservedValues {
				break
			}
		}
		return out, nil
	}
	return nil, lastErr
}

var _ tunnelcert.WorkspaceCertificateSource = (*Worker)(nil)
