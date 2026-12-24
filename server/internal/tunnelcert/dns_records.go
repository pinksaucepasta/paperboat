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
	// lostAnswer is how long a record that then appears is taken for the one whose answer was lost. It was not there before the try.
	lostAnswer = 10 * time.Minute
	// nameLock is the seed of a name's lock, which AddressReconciler takes too: whoever looks at a name's records and then changes
	// them holds it, on every server.
	nameLock = 172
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

// note is a row of dns_records: a record this server made, or tried to.
type note struct {
	id, zone, owner string
	record          dnsrecords.Record
	generation      int64
	confirmed       bool // the company confirmed it; only such a record is ever deleted
	recent          bool // tried within lostAnswer
}

func (p *DNSRecords) notes(ctx context.Context, where string, args ...any) ([]note, error) {
	rows, err := p.database.Pool().Query(ctx, fmt.Sprintf(`SELECT id,zone,owner_id,name,type,value,generation,added_at IS NOT NULL,created_at>now()-interval '%d seconds'
 FROM paperboat.dns_records WHERE `, int(lostAnswer.Seconds()))+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (n note, err error) {
		return n, row.Scan(&n.id, &n.zone, &n.owner, &n.record.Name, &n.record.Type, &n.record.Value, &n.generation, &n.confirmed, &n.recent)
	})
}

// others are the other records made here of the name and type of n.
func (p *DNSRecords) others(ctx context.Context, n note) ([]dnsrecords.Record, error) {
	noted, err := p.notes(ctx, `name=$1 AND type=$2 AND id<>$3 AND added_at IS NOT NULL`, n.record.Name, n.record.Type, n.id)
	records := make([]dnsrecords.Record, len(noted))
	for i, o := range noted {
		records[i] = o.record
	}
	return records, err
}

// remember writes the row of a record that is about to be made: the caller looked, and the name does not have it. waiting is true
// when the company confirmed the same record a moment ago and may not list it yet.
func (p *DNSRecords) remember(ctx context.Context, zone string, record dnsrecords.Record, owner string, generation uint64) (id string, waiting bool, err error) {
	err = p.database.Pool().QueryRow(ctx, `INSERT INTO paperboat.dns_records AS r (id,zone,name,type,value,owner_id,generation) VALUES ($1,$2,$3,$4,$5,$6,$7)
 ON CONFLICT (name,type,value) DO UPDATE SET generation=excluded.generation,created_at=now(),kept_at=NULL WHERE r.owner_id=excluded.owner_id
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

// add sends a remembered record. When the company refuses it, a record like it that appears later is somebody else's, so the row
// goes; only after a lost answer (lost) it stays.
func (p *DNSRecords) add(ctx context.Context, zone, id string, record dnsrecords.Record) (lost bool, err error) {
	if err = p.account.Add(ctx, zone, record); err == nil {
		return false, p.confirm(ctx, id)
	}
	var failure *dnsrecords.Error
	status, _ := ctx.Value(callStatusKey{}).(*callStatus)
	if errors.As(err, &failure) && failure.Lost || status.sentAgain() {
		return true, err
	}
	return false, errors.Join(err, p.write(ctx, `DELETE FROM paperboat.dns_records WHERE id=$1 AND added_at IS NULL`, id))
}

// write changes one row to what is so at the company, also when the caller's time is over.
func (p *DNSRecords) write(ctx context.Context, statement string, args ...any) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := p.database.Pool().Exec(ctx, statement, args...)
	return err
}

func (p *DNSRecords) confirm(ctx context.Context, id string) error {
	return p.write(ctx, `UPDATE paperboat.dns_records SET added_at=now(),created_at=now() WHERE id=$1`, id)
}

func (p *DNSRecords) forget(ctx context.Context, n note) error {
	return p.write(ctx, `DELETE FROM paperboat.dns_records WHERE id=$1 AND owner_id=$2 AND generation=$3`, n.id, n.owner, n.generation)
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
	id := ""
	err = p.database.UnderSessionLock(ctx, p.lockKey(zone, record.Name), nameLock, func(ctx context.Context) error {
		id, err = p.create(ctx, zone, owner, record)
		return err
	})
	var failure *dnsRequestFailure
	if err != nil && !errors.As(err, &failure) {
		err = dnsFailure(ErrDNSChallengeUnavailable, "the record could not be noted", 0, err)
	}
	return id, err
}

// create looks first: a record that is there and was not made here stays somebody else's.
func (p *DNSRecords) create(ctx context.Context, zone, owner string, record dnsrecords.Record) (string, error) {
	listed, err := p.listed(ctx, zone, record)
	if err != nil {
		return "", err
	}
	if listed {
		noted, err := p.notes(ctx, `name=$1 AND type=$2 AND value=$3 AND owner_id=$4`, record.Name, record.Type, record.Value, owner)
		if err != nil {
			return "", err
		}
		if len(noted) == 0 || !noted[0].confirmed && !noted[0].recent {
			return "", dnsFailure(ErrDNSChallengeUnavailable, "the name already has this record, and this server did not make it", 0, dnsrecords.ErrOthersRecords)
		}
		return noted[0].id, p.confirm(ctx, noted[0].id)
	}
	id, exists, err := p.remember(ctx, zone, record, owner, 1)
	if err != nil || exists {
		return id, err
	}
	call, status := withCallStatus(ctx, nil)
	lost, err := p.add(call, zone, id, record)
	if err == nil {
		return id, nil
	}
	if lost {
		if listed, listErr := p.listed(ctx, zone, record); listErr == nil && listed {
			return id, p.confirm(ctx, id)
		}
	}
	return "", companyFailure(err, status)
}

// companyFailure is a failed call at the company; its text is ours (dnsrecords.Error).
func companyFailure(err error, status *callStatus) error {
	return dnsFailure(ErrDNSChallengeUnavailable, err.Error(), companyStatus(err), err, status.cause())
}

func companyStatus(err error) int {
	var failure *dnsrecords.Error
	if errors.As(err, &failure) {
		return failure.Status
	}
	return 0
}

func (p *DNSRecords) listed(ctx context.Context, zone string, record dnsrecords.Record) (bool, error) {
	ctx, status := withCallStatus(ctx, nil)
	records, err := p.account.List(ctx, zone, record.Name)
	if err != nil {
		return false, companyFailure(err, status)
	}
	return slices.Contains(records, record), nil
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

// Cleanup deletes the certificate record that Present made. A failed one stays in the table for SweepStale. One that has to stay
// because of somebody else's record beside it harms nobody: it is no failure, and the operators see how many there are (kept_at).
func (p *DNSRecords) Cleanup(ctx context.Context, record DNS01Record) error {
	ctx = certificateContext(ctx)
	if p == nil || !validProviderID(record.ProviderID) {
		return ErrDNSChallengeUnavailable
	}
	if !p.txtWriteAllowed(record.Name) {
		return fmt.Errorf("%w: %w", ErrDNSChallengeUnavailable, ErrDNSWriteOutsideBase)
	}
	if err := p.Delete(ctx, challengeOwner, record.ProviderID); !errors.Is(err, dnsrecords.ErrOthersRecords) {
		return err
	}
	return nil
}

// lockKey is what a change of a name locks: the whole zone at a company that writes whole zones.
func (p *DNSRecords) lockKey(zone, name string) string {
	if p.account.WritesWholeZone() {
		return "zone:" + zone // never the lock of the zone's own name, which AddressReconciler may hold
	}
	return name
}

// Made returns a record of owner by its id.
func (p *DNSRecords) Made(ctx context.Context, owner, id string) (record dnsrecords.Record, found bool, err error) {
	noted, err := p.notes(ctx, `id=$1 AND owner_id=$2`, id, owner)
	if err != nil || len(noted) == 0 {
		return record, false, err
	}
	return noted[0].record, true, nil
}

// Delete deletes a record of owner. One that is not noted is gone.
func (p *DNSRecords) Delete(ctx context.Context, owner, id string) error {
	noted, err := p.notes(ctx, `id=$1 AND owner_id=$2`, id, owner)
	if err == nil && len(noted) != 0 {
		n := noted[0]
		if err = p.writeAllowed(n.record); err != nil {
			return err
		}
		err = p.database.UnderSessionLock(ctx, p.lockKey(n.zone, n.record.Name), nameLock, func(ctx context.Context) error { return p.delete(ctx, owner, id) })
	}
	var failure *dnsRequestFailure
	if err != nil && !errors.As(err, &failure) {
		err = dnsFailure(ErrDNSChallengeUnavailable, "the note of the record could not be read or changed", 0, err)
	}
	return err
}

func (p *DNSRecords) delete(ctx context.Context, owner, id string) error {
	noted, err := p.notes(ctx, `id=$1 AND owner_id=$2`, id, owner) // again: another server may have been here before the lock
	if err != nil || len(noted) == 0 {
		return err
	}
	n := noted[0]
	if n.confirmed {
		others, err := p.others(ctx, n)
		if err != nil {
			return err
		}
		call, status := withCallStatus(ctx, nil)
		if err = p.account.Delete(call, n.zone, n.record, others); err != nil {
			if errors.Is(err, dnsrecords.ErrOthersRecords) {
				err = errors.Join(err, p.write(ctx, `UPDATE paperboat.dns_records SET kept_at=now() WHERE id=$1`, id))
			}
			return companyFailure(err, status)
		}
	}
	return p.forget(ctx, n)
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
 AND ($3='' OR name=$3 OR right(name,length($3)+1)='.'||$3) ORDER BY kept_at NULLS FIRST,created_at LIMIT $4`, challengeOwner, age.Seconds(), p.writeBase, sweepRecords)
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
	var status *callStatus
	limited := func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, addressCallTimeout)
		defer cancel()
		ctx, status = withCallStatus(ctx, admission)
		return call(ctx, zone)
	}
	if p.account.WritesWholeZone() {
		err = p.database.UnderSessionLock(parent, p.lockKey(zone, hostname), nameLock, limited)
	} else {
		err = limited(parent) // AddressReconciler holds the lock of the name
	}
	if err != nil {
		var known *AddressPublicationError
		if errors.As(err, &known) {
			return err
		}
		return addressErrorWithCauses(AddressPublicationPending, err.Error(), companyStatus(err), err, status.cause())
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
	noted, err := p.notes(ctx, `name=$1 AND type IN ('A','AAAA')`, host)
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
		i := slices.IndexFunc(noted, func(n note) bool { return n.record == item && n.owner == owner && (n.confirmed || n.recent) })
		if i < 0 {
			return nil, addressError(AddressPublicationConflict, othersAddressDetail)
		}
		if !noted[i].confirmed {
			if err = p.confirm(ctx, noted[i].id); err != nil {
				return nil, err
			}
		}
		result = append(result, AddressRecord{ProviderID: noted[i].id, Hostname: host, Address: item.Value, Owner: owner, Generation: uint64(noted[i].generation)})
	}
	// Somebody deleted the record at the company, or it never got there: a later one with the same address is not ours.
	for _, n := range noted {
		if !n.recent && !slices.ContainsFunc(result, func(r AddressRecord) bool { return r.ProviderID == n.id }) {
			if err = p.forget(ctx, n); err != nil {
				return nil, err
			}
		}
	}
	return result, nil
}

const othersAddressDetail = "exact hostname has an address record owned by another writer"

// CreateAddressRecord performs one write attempt of a record that ListAddressRecords just did not show, under the lock of the name
// (AddressReconciler). A request error is pending: callers must list and reconcile before deciding whether to try again.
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
		record.ProviderID = id
		_, err = p.add(ctx, zone, id, made)
		return err
	}); err != nil {
		return AddressRecord{}, err
	}
	record.Hostname, record.Address = host, ip.String()
	return record, nil
}

// DeleteAddressRecord deletes the record only when it is still noted here with every identity field of the caller, who holds the lock
// of the name. A missing record is complete.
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
	return p.addressCall(ctx, host, func(ctx context.Context, zone string) error {
		noted, err := p.notes(ctx, `id=$1`, record.ProviderID)
		if err != nil || len(noted) == 0 {
			return err
		}
		n := noted[0]
		if n.owner != record.Owner || uint64(n.generation) != record.Generation || n.record != made || !n.confirmed {
			return addressError(AddressPublicationConflict, "provider record identity changed")
		}
		others, err := p.others(ctx, n)
		if err != nil {
			return err
		}
		if err = p.account.Delete(ctx, zone, made, others); errors.Is(err, dnsrecords.ErrOthersRecords) {
			return addressErrorWithCauses(AddressPublicationConflict, othersAddressDetail, 0, err)
		}
		if err != nil {
			return err
		}
		return p.forget(ctx, n)
	})
}

var (
	_ DNS01Provider         = (*DNSRecords)(nil)
	_ AddressRecordProvider = (*DNSRecords)(nil)
)
