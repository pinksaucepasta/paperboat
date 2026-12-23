package tunnelcert

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/dnsrecords"
)

const (
	defaultPropagationPoll = 2 * time.Second
	defaultPropagationWait = 2 * time.Minute
	// lateListing is how long a company may take to list a record it confirmed; until then it is not made a second time.
	lateListing = 2 * time.Minute
	// addressCallTimeout bounds one address change at a company that needs several requests for it.
	addressCallTimeout = 20 * time.Second
	// challengeOwner owns every certificate record.
	challengeOwner = "acme_challenge"
)

type TXTResolver interface {
	LookupTXT(context.Context, string) ([]string, error)
}

type DNSRecordsConfig struct {
	Company  string            // shared/dnsrecords
	Settings map[string]string // its key
	Database *db.DB
	// Bases are the domains the server may make records in, each at or below a zone of the company. A name outside them is
	// refused before anything is sent.
	Bases       []string
	NameServers dnsrecords.NameServers
	Resolver    TXTResolver
	HTTPClient  *http.Client
	// WriteBase, when set, confines every write to TXT records at or under this name: address
	// records are refused and so is any TXT outside it. A staging server sharing a key with a
	// production zone sets it so it can never touch production records.
	WriteBase       string
	PropagationWait time.Duration
	PollInterval    time.Duration
}

// DNSRecords makes the server's own records at its DNS company and knows each of them (table dns_records). It never touches a
// record it did not make.
type DNSRecords struct {
	account         *dnsrecords.Account
	database        *db.DB
	bases           []string
	nameServers     dnsrecords.NameServers
	resolver        TXTResolver
	writeBase       string
	propagationWait time.Duration
	pollInterval    time.Duration
	perRequest      bool // the budget is taken for every request (dns_transport.go), not for every call

	mu         sync.Mutex
	zones      map[string]string // by base
	admissions map[string]AddressAdmission
	// admission replaces the zone's shared budget in tests.
	admission func(zone string) (AddressAdmission, error)
}

func NewDNSRecords(config DNSRecordsConfig) (*DNSRecords, error) {
	if config.Database == nil || config.Resolver == nil || config.NameServers == nil || len(config.Bases) == 0 {
		return nil, fmt.Errorf("%w: DNS records need a database, resolvers and domains", ErrInvalid)
	}
	bases := make([]string, 0, len(config.Bases))
	for _, base := range config.Bases {
		name, wildcard, err := normalizeHostname(base)
		if err != nil || wildcard {
			return nil, fmt.Errorf("%w: the domain %q for DNS records", ErrInvalid, base)
		}
		bases = append(bases, name)
	}
	writeBase := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(config.WriteBase), "."))
	if config.WriteBase != "" && (writeBase == "" || strings.Contains(writeBase, "*") || strings.Count(writeBase, ".") < 1) {
		return nil, fmt.Errorf("%w: DNS write base must be a DNS name", ErrInvalid)
	}
	p := &DNSRecords{database: config.Database, bases: bases, nameServers: config.NameServers, resolver: config.Resolver, writeBase: writeBase,
		propagationWait: config.PropagationWait, pollInterval: config.PollInterval, zones: map[string]string{}, admissions: map[string]AddressAdmission{}}
	if p.propagationWait <= 0 || p.propagationWait > 10*time.Minute {
		p.propagationWait = defaultPropagationWait
	}
	if p.pollInterval <= 0 || p.pollInterval > time.Minute {
		p.pollInterval = defaultPropagationPoll
	}
	p.admission = func(zone string) (AddressAdmission, error) { return NewDatabaseAddressAdmission(p.database, zone) }
	account, err := dnsrecords.Open(config.Company, config.Settings, limitedClient(config.HTTPClient))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	p.account = account
	p.perRequest = account.LimitsRequests()
	return p, nil
}

// zone finds the zone of a name, which must be under one of the server's own domains.
func (p *DNSRecords) zone(ctx context.Context, name string) (string, error) {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	base := ""
	for _, b := range p.bases {
		if (name == b || strings.HasSuffix(name, "."+b)) && len(b) > len(base) {
			base = b
		}
	}
	if base == "" {
		return "", fmt.Errorf("%w: %s is not under a domain of this server", ErrInvalid, name)
	}
	p.mu.Lock()
	zone := p.zones[base]
	p.mu.Unlock()
	if zone != "" {
		return zone, nil
	}
	zone, _, err := dnsrecords.Zone(ctx, p.nameServers, base)
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	p.zones[base] = zone
	p.mu.Unlock()
	return zone, nil
}

// remember writes the row of a record that is about to be made. waiting is true when the company confirmed the same record a
// moment ago and may not list it yet.
func (p *DNSRecords) remember(ctx context.Context, zone string, record dnsrecords.Record, owner string, generation uint64) (id string, waiting bool, err error) {
	err = p.database.Pool().QueryRow(ctx, `INSERT INTO paperboat.dns_records AS r (id,zone,name,type,value,owner_id,generation) VALUES ($1,$2,$3,$4,$5,$6,$7)
 ON CONFLICT (name,type,value) DO UPDATE SET generation=excluded.generation,created_at=now() WHERE r.owner_id=excluded.owner_id
 RETURNING id,coalesce(added_at>now()-make_interval(secs=>$8),false)`, newRecordID(), zone, record.Name, record.Type, record.Value, owner, int64(generation), lateListing.Seconds()).Scan(&id, &waiting)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, addressError(AddressPublicationConflict, "the same record is made for another owner")
	}
	return id, waiting, err
}

func newRecordID() string {
	var id [16]byte
	_, _ = rand.Read(id[:]) // never fails
	return hex.EncodeToString(id[:])
}

func (p *DNSRecords) confirm(ctx context.Context, id string) error {
	// The record exists now, also when the caller's time is over.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := p.database.Pool().Exec(ctx, `UPDATE paperboat.dns_records SET added_at=now() WHERE id=$1`, id)
	return err
}

func (p *DNSRecords) forget(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := p.database.Pool().Exec(ctx, `DELETE FROM paperboat.dns_records WHERE id=$1`, id)
	return err
}

// ErrDNSWriteOutsideBase is a write the WriteBase forbids; nothing was sent.
var ErrDNSWriteOutsideBase = errors.New("DNS write outside the configured write base refused")

// txtWriteAllowed reports whether a TXT record name may be written or deleted under WriteBase.
func (p *DNSRecords) txtWriteAllowed(name string) bool {
	if p.writeBase == "" {
		return true
	}
	name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	return name == p.writeBase || strings.HasSuffix(name, "."+p.writeBase)
}

func (p *DNSRecords) Present(ctx context.Context, record DNS01Record) (DNS01Record, error) {
	ctx = certificateContext(ctx)
	if p == nil || !validDNS01Record(record) {
		return DNS01Record{}, ErrDNSChallengeUnavailable
	}
	if !p.txtWriteAllowed(record.Name) {
		return DNS01Record{}, fmt.Errorf("%w: %w", ErrDNSChallengeUnavailable, ErrDNSWriteOutsideBase)
	}
	record.Name = strings.TrimSuffix(record.Name, ".")
	id, err := p.Create(ctx, challengeOwner, dnsrecords.Record{Name: strings.ToLower(record.Name), Type: "TXT", Value: record.Value})
	if err != nil {
		return DNS01Record{}, err
	}
	record.ProviderID = id
	return record, nil
}

// writeAllowed refuses what WriteBase forbids.
func (p *DNSRecords) writeAllowed(record dnsrecords.Record) error {
	if p.writeBase == "" || record.Type == "TXT" && p.txtWriteAllowed(record.Name) {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrDNSChallengeUnavailable, ErrDNSWriteOutsideBase)
}

// Create makes one record for owner beside those the name has, and returns its id. Address records of names the server serves go
// through CreateAddressRecord.
func (p *DNSRecords) Create(ctx context.Context, owner string, record dnsrecords.Record) (string, error) {
	if err := p.writeAllowed(record); err != nil {
		return "", err
	}
	zone, err := p.zone(ctx, record.Name)
	if err != nil {
		return "", dnsFailure(ErrDNSChallengeUnavailable, "the record's zone was not found", 0, err)
	}
	id, exists, err := p.remember(ctx, zone, record, owner, 1)
	if err != nil {
		return "", dnsFailure(ErrDNSChallengeUnavailable, "the record could not be noted", 0, err)
	}
	if exists {
		return id, nil
	}
	call, status := withCallStatus(ctx, nil)
	if err = p.account.Add(call, zone, record); err != nil && !p.listed(ctx, zone, record) {
		return "", dnsFailure(ErrDNSChallengeUnavailable, err.Error(), status.code(), err, status.cause())
	}
	if err = p.confirm(ctx, id); err != nil {
		return "", dnsFailure(ErrDNSChallengeUnavailable, "the record could not be noted", 0, err)
	}
	return id, nil
}

// listed tells whether a record that could not be added is there already: an earlier try whose answer was lost made it.
func (p *DNSRecords) listed(ctx context.Context, zone string, record dnsrecords.Record) bool {
	ctx, _ = withCallStatus(ctx, nil)
	records, err := p.account.List(ctx, zone, record.Name)
	return err == nil && slices.Contains(records, record)
}

func (p *DNSRecords) Wait(ctx context.Context, record DNS01Record) error {
	ctx = certificateContext(ctx)
	if p == nil || !validDNS01Record(record) || !validProviderID(record.ProviderID) {
		return ErrDNSChallengeUnavailable
	}
	waitCtx, cancel := context.WithTimeout(ctx, p.propagationWait)
	defer cancel()
	var lastLookupErr error
	for {
		values, err := p.resolver.LookupTXT(waitCtx, record.Name)
		if err == nil {
			if slices.Contains(values, record.Value) {
				return nil
			}
		} else if err != waitCtx.Err() && !expectedDNSPropagationMiss(err) {
			lastLookupErr = err
		}
		if waitContext(waitCtx, p.pollInterval) == nil {
			continue
		}
		if ctx.Err() != nil {
			parentCause := context.Cause(ctx)
			if lastLookupErr == nil && ctx.Err() == context.Canceled && parentCause == context.Canceled {
				return context.Canceled
			}
			causes := []error{lastLookupErr, ctx.Err()}
			if parentCause != ctx.Err() {
				causes = append(causes, parentCause)
			}
			return dnsFailure(ErrDNSChallengePending, "DNS TXT record did not propagate", 0, causes...)
		}
		if lastLookupErr == nil {
			return ErrDNSChallengePending
		}
		return dnsFailure(ErrDNSChallengePending, "DNS TXT record did not propagate", 0, lastLookupErr)
	}
}

func expectedDNSPropagationMiss(err error) bool {
	dnsErr, ok := err.(*net.DNSError)
	return ok && dnsErr != nil && dnsErr.IsNotFound && dnsErr.Unwrap() == nil
}

// Cleanup deletes the certificate record that Present made. A failed one stays in the table for SweepStale.
func (p *DNSRecords) Cleanup(ctx context.Context, record DNS01Record) error {
	ctx = certificateContext(ctx)
	if p == nil || !validProviderID(record.ProviderID) {
		return ErrDNSChallengeUnavailable
	}
	if !p.txtWriteAllowed(record.Name) {
		return fmt.Errorf("%w: %w", ErrDNSChallengeUnavailable, ErrDNSWriteOutsideBase)
	}
	return p.Delete(ctx, challengeOwner, record.ProviderID)
}

// Made returns a record of owner by its id.
func (p *DNSRecords) Made(ctx context.Context, owner, id string) (record dnsrecords.Record, found bool, err error) {
	record, _, found, err = p.made(ctx, owner, id)
	return record, found, err
}

func (p *DNSRecords) made(ctx context.Context, owner, id string) (record dnsrecords.Record, zone string, found bool, err error) {
	err = p.database.Pool().QueryRow(ctx, `SELECT zone,name,type,value FROM paperboat.dns_records WHERE id=$1 AND owner_id=$2`, id, owner).Scan(&zone, &record.Name, &record.Type, &record.Value)
	if errors.Is(err, pgx.ErrNoRows) {
		return record, "", false, nil
	}
	return record, zone, err == nil, err
}

// Delete deletes a record of owner. One that is not noted is gone.
func (p *DNSRecords) Delete(ctx context.Context, owner, id string) error {
	record, zone, found, err := p.made(ctx, owner, id)
	if err != nil {
		return dnsFailure(ErrDNSChallengeUnavailable, "the record could not be read", 0, err)
	}
	if !found {
		return nil
	}
	if err = p.writeAllowed(record); err != nil {
		return err
	}
	call, status := withCallStatus(ctx, nil)
	if err = p.account.Delete(call, zone, record); err != nil {
		return dnsFailure(ErrDNSChallengeUnavailable, err.Error(), status.code(), err, status.cause())
	}
	return p.forget(ctx, id)
}

// sweepRecords bounds one sweep; the rest wait for the next one.
const sweepRecords = 100

// SweepStale deletes certificate records made more than age ago (cert-manager and lego clean up only in-process; this
// retries what they would leak). Every deletion is tried; failures are joined.
func (p *DNSRecords) SweepStale(ctx context.Context, age time.Duration) error {
	ctx = certificateContext(ctx)
	if p == nil || age <= 0 {
		return ErrDNSChallengeUnavailable
	}
	rows, err := p.database.Pool().Query(ctx, `SELECT id,name FROM paperboat.dns_records WHERE owner_id=$1 AND created_at<now()-make_interval(secs=>$2)
 AND ($3='' OR name=$3 OR right(name,length($3)+1)='.'||$3) ORDER BY created_at LIMIT $4`, challengeOwner, age.Seconds(), p.writeBase, sweepRecords)
	if err != nil {
		return dnsFailure(ErrDNSChallengeUnavailable, "old certificate records could not be read", 0, err)
	}
	stale, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record DNS01Record, err error) {
		return record, row.Scan(&record.ProviderID, &record.Name)
	})
	if err != nil {
		return dnsFailure(ErrDNSChallengeUnavailable, "old certificate records could not be read", 0, err)
	}
	var errs []error
	for _, record := range stale {
		errs = append(errs, p.Cleanup(ctx, record))
	}
	return errors.Join(errs...)
}

// ReserveAddressStep funds the list and one deletion before any request. A pending reservation consumes no
// budget and sends nothing.
func (p *DNSRecords) ReserveAddressStep(ctx context.Context, hostname string) (context.Context, func(), error) {
	zone, err := p.zone(ctx, hostname)
	if err != nil {
		return nil, nil, addressErrorWithCauses(AddressPublicationPending, "the zone was not found", 0, err)
	}
	admission, err := p.zoneAdmission(zone)
	if err != nil {
		return nil, nil, err
	}
	return admission.Reserve(ctx, addressStepCalls)
}

func (p *DNSRecords) zoneAdmission(zone string) (AddressAdmission, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if a := p.admissions[zone]; a != nil {
		return a, nil
	}
	a, err := p.admission(zone)
	if err != nil {
		return nil, addressErrorWithCauses(AddressPublicationPending, "provider admission is unavailable", 0, err)
	}
	p.admissions[zone] = a
	return a, nil
}

// addressCall runs one address operation within the zone's budget.
func (p *DNSRecords) addressCall(parent context.Context, hostname string, call func(ctx context.Context, zone string) error) error {
	zone, err := p.zone(parent, hostname)
	if err != nil {
		return addressErrorWithCauses(AddressPublicationPending, "the zone was not found", 0, err)
	}
	admission, err := p.zoneAdmission(zone)
	if err != nil {
		return err
	}
	if !p.perRequest {
		release, err := admission.Acquire(parent)
		if err != nil {
			return addressErrorWithCauses(AddressPublicationPending, "provider admission failed", 0, err)
		}
		defer release()
	}
	ctx, cancel := context.WithTimeout(parent, addressCallTimeout)
	defer cancel()
	ctx, status := withCallStatus(ctx, admission)
	if err = call(ctx, zone); err != nil {
		var known *AddressPublicationError
		if errors.As(err, &known) {
			return err
		}
		return addressErrorWithCauses(AddressPublicationPending, err.Error(), status.code(), err, status.cause())
	}
	return nil
}

// ListAddressRecords returns the A and AAAA records of exactly hostname, all of them made here for owner.
func (p *DNSRecords) ListAddressRecords(ctx context.Context, hostname, owner string) ([]AddressRecord, error) {
	host, err := validAddressIdentity(hostname, owner, 1)
	if err != nil {
		return nil, err
	}
	var found []dnsrecords.Record
	if err = p.addressCall(ctx, host, func(ctx context.Context, zone string) (err error) {
		found, err = p.account.List(ctx, zone, host)
		return err
	}); err != nil {
		return nil, err
	}
	rows, err := p.database.Pool().Query(ctx, `SELECT id,type,value,owner_id,generation,created_at<now()-interval '1 hour' FROM paperboat.dns_records WHERE name=$1 AND type IN ('A','AAAA')`, host)
	if err != nil {
		return nil, err
	}
	type row struct {
		id, kind, value, owner string
		generation             int64
		old                    bool
	}
	ours, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (o row, err error) {
		return o, r.Scan(&o.id, &o.kind, &o.value, &o.owner, &o.generation, &o.old)
	})
	if err != nil {
		return nil, err
	}
	result := make([]AddressRecord, 0, len(found))
	for _, item := range found {
		if item.Type == "CNAME" {
			return nil, addressError(AddressPublicationConflict, "exact hostname has a CNAME record")
		}
		if item.Type != "A" && item.Type != "AAAA" {
			continue
		}
		i := slices.IndexFunc(ours, func(o row) bool { return o.kind == item.Type && o.value == item.Value && o.owner == owner })
		if i < 0 {
			return nil, addressError(AddressPublicationConflict, "exact hostname has an address record owned by another writer")
		}
		result = append(result, AddressRecord{ProviderID: ours[i].id, Hostname: host, Address: item.Value, Owner: owner, Generation: uint64(ours[i].generation)})
	}
	// Somebody deleted the record at the company: a later one with the same address is not ours.
	for _, o := range ours {
		if o.old && !slices.ContainsFunc(result, func(r AddressRecord) bool { return r.ProviderID == o.id }) {
			if err = p.forget(ctx, o.id); err != nil {
				return nil, err
			}
		}
	}
	return result, nil
}

// CreateAddressRecord performs one write attempt. A request error is pending:
// callers must list and reconcile before deciding whether to try again.
func (p *DNSRecords) CreateAddressRecord(ctx context.Context, record AddressRecord, ipv6ReachabilityVerified bool) (AddressRecord, error) {
	if p.writeBase != "" {
		return AddressRecord{}, addressErrorWithCauses(AddressPublicationUnsupported, "address records are refused under a DNS write base", 0, ErrDNSWriteOutsideBase)
	}
	host, ip, err := validateAddressRecord(record, false)
	if err != nil {
		return AddressRecord{}, err
	}
	made := dnsrecords.Record{Name: host, Type: "A", Value: ip.String()}
	if ip.Is6() {
		if !ipv6ReachabilityVerified {
			return AddressRecord{}, addressError(AddressPublicationUnsupported, "AAAA requires verified public IPv6 reachability")
		}
		made.Type = "AAAA"
	}
	if err = p.addressCall(ctx, host, func(ctx context.Context, zone string) error {
		id, waiting, err := p.remember(ctx, zone, made, record.Owner, record.Generation)
		if err != nil {
			return err
		}
		if waiting {
			return addressError(AddressPublicationPending, notConvergedDetail)
		}
		if err = p.account.Add(ctx, zone, made); err != nil {
			return err
		}
		record.ProviderID = id
		return p.confirm(ctx, id)
	}); err != nil {
		return AddressRecord{}, err
	}
	record.Hostname, record.Address = host, ip.String()
	return record, nil
}

// DeleteAddressRecord deletes the record only when it is still noted here with every identity field of the caller. A missing
// record is complete.
func (p *DNSRecords) DeleteAddressRecord(ctx context.Context, record AddressRecord) error {
	if p.writeBase != "" {
		return addressErrorWithCauses(AddressPublicationUnsupported, "address records are refused under a DNS write base", 0, ErrDNSWriteOutsideBase)
	}
	record.Private = true // whatever was made may be deleted
	host, ip, err := validateAddressRecord(record, true)
	if err != nil {
		return err
	}
	made := dnsrecords.Record{Name: host, Type: "A", Value: ip.String()}
	if ip.Is6() {
		made.Type = "AAAA"
	}
	var owner, name, value string
	var generation int64
	err = p.database.Pool().QueryRow(ctx, `SELECT owner_id,generation,name,value FROM paperboat.dns_records WHERE id=$1`, record.ProviderID).Scan(&owner, &generation, &name, &value)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if owner != record.Owner || uint64(generation) != record.Generation || name != made.Name || value != made.Value {
		return addressError(AddressPublicationConflict, "provider record identity changed")
	}
	return p.addressCall(ctx, host, func(ctx context.Context, zone string) error {
		if err := p.account.Delete(ctx, zone, made); err != nil {
			return err
		}
		return p.forget(ctx, record.ProviderID)
	})
}

var (
	_ DNS01Provider         = (*DNSRecords)(nil)
	_ AddressRecordProvider = (*DNSRecords)(nil)
)
