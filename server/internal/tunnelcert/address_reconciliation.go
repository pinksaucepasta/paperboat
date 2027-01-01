package tunnelcert

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

// MaxDesiredAddressRecords bounds one hostname's IPv4 and its IPv6 addresses, each: they are two DNS answers,
// and 32 IPv6 addresses are about 960 bytes, below the 1,232 that pass every network. The wildcard names fit their answer to it (app edge_wildcard_dns.go).
const MaxDesiredAddressRecords = 32

type AddressRecordProvider interface {
	ListAddressRecords(context.Context, string, string) ([]AddressRecord, error)
	CreateAddressRecord(context.Context, AddressRecord, bool) (AddressRecord, error)
	DeleteAddressRecord(context.Context, AddressRecord) error
}

type AddressResolver interface {
	LookupHost(context.Context, string) ([]string, error)
}

type DesiredAddressPublication struct {
	Owner                    string
	Hostname                 string
	ResourceGeneration       uint64
	ReadinessVersion         string
	ObservedAt               time.Time
	ValidUntil               time.Time
	Addresses                []string
	IPv6ReachabilityVerified bool
	// AllowPrivate accepts addresses of a private network: only for machines an admin added.
	AllowPrivate bool
}

type AddressReconciler struct {
	database *db.DB
	provider AddressRecordProvider
	resolver AddressResolver
	now      func() time.Time

	mu sync.Mutex
	// waiting: since when a hostname finds no room for a step; the zero time once that was reported.
	waiting map[string]time.Time
}

// The budget statements take their numbers from the two constants in address_admission.go.
var (
	acquireBudgetSQL = fmt.Sprintf(`INSERT INTO edge_dns_provider_budgets(zone_id,tokens,refilled_at,blocked_until)
VALUES($1,%[1]d-1,statement_timestamp(),statement_timestamp())
ON CONFLICT(zone_id) DO UPDATE SET
tokens=LEAST(%[1]d,edge_dns_provider_budgets.tokens+EXTRACT(EPOCH FROM (statement_timestamp()-edge_dns_provider_budgets.refilled_at))/%[2]g)-1,
refilled_at=statement_timestamp()
WHERE edge_dns_provider_budgets.blocked_until<=statement_timestamp()
  AND LEAST(%[1]d,edge_dns_provider_budgets.tokens+EXTRACT(EPOCH FROM (statement_timestamp()-edge_dns_provider_budgets.refilled_at))/%[2]g)>=1
RETURNING tokens`, addressBurst, addressRefillSeconds)
	reserveBudgetSQL = fmt.Sprintf(`INSERT INTO edge_dns_provider_budgets(zone_id,tokens,refilled_at,blocked_until)
VALUES($1,%[1]d-$2,statement_timestamp(),statement_timestamp())
ON CONFLICT(zone_id) DO UPDATE SET
 tokens=LEAST(%[1]d,edge_dns_provider_budgets.tokens+EXTRACT(EPOCH FROM(statement_timestamp()-edge_dns_provider_budgets.refilled_at))/%[2]g)-$2,
 refilled_at=statement_timestamp()
WHERE edge_dns_provider_budgets.blocked_until<=statement_timestamp()
 AND LEAST(%[1]d,edge_dns_provider_budgets.tokens+EXTRACT(EPOCH FROM(statement_timestamp()-edge_dns_provider_budgets.refilled_at))/%[2]g)>=$2
RETURNING tokens`, addressBurst, addressRefillSeconds)
	budgetWaitSQL   = fmt.Sprintf(`SELECT GREATEST(0,EXTRACT(EPOCH FROM (blocked_until-statement_timestamp())),(1-tokens)*%g-EXTRACT(EPOCH FROM (statement_timestamp()-refilled_at))) FROM edge_dns_provider_budgets WHERE zone_id=$1`, addressRefillSeconds)
	refundBudgetSQL = fmt.Sprintf(`UPDATE edge_dns_provider_budgets SET tokens=LEAST(%d,tokens+$2) WHERE zone_id=$1`, addressBurst)
)

type databaseAddressAdmission struct {
	database *db.DB
	zoneID   string
}

// NewDatabaseAddressAdmission creates the shared per-zone provider
// budget used by every server replica configured with the same database.
func NewDatabaseAddressAdmission(database *db.DB, zoneID string) (AddressAdmission, error) {
	if database == nil || database.Direct() == nil || !validMetadata(zoneID, 128) {
		return nil, fmt.Errorf("%w: address admission database and zone are required", ErrInvalid)
	}
	return &databaseAddressAdmission{database: database, zoneID: zoneID}, nil
}

func (a *databaseAddressAdmission) Acquire(ctx context.Context) (func(), error) {
	if reservation, ok := ctx.Value(addressReservationKey{}).(*addressReservation); ok && reservation.owner == a {
		return reservation.acquire(ctx)
	}
	for {
		conn, err := a.database.Direct().Acquire(ctx)
		if err != nil {
			return nil, err
		}
		slot := -1
		for candidate := 0; candidate < 2; candidate++ {
			var locked bool
			if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1,173)+$2)`, a.zoneID, candidate).Scan(&locked); err != nil {
				conn.Release()
				return nil, err
			}
			if locked {
				slot = candidate
				break
			}
		}
		if slot < 0 {
			conn.Release()
			if err := waitContext(ctx, 25*time.Millisecond); err != nil {
				return nil, err
			}
			continue
		}
		release := databaseAdmissionRelease(conn, a.zoneID, slot)
		var remaining float64
		err = conn.QueryRow(ctx, acquireBudgetSQL, a.zoneID).Scan(&remaining)
		if err == nil {
			return release, nil
		}
		release()
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		wait, err := a.budgetWait(ctx)
		if err != nil {
			return nil, err
		}
		if err := waitContext(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// budgetWait is how long to wait before the zone's provider budget can admit a call (at least 25 ms). It holds no
// session state, so it runs on the pooled handle.
func (a *databaseAddressAdmission) budgetWait(ctx context.Context) (time.Duration, error) {
	var waitSeconds float64
	if err := a.database.Pool().QueryRow(ctx, budgetWaitSQL, a.zoneID).Scan(&waitSeconds); err != nil {
		return 0, err
	}
	return max(time.Duration(waitSeconds*float64(time.Second)), 25*time.Millisecond), nil
}

func (a *databaseAddressAdmission) Reserve(ctx context.Context, count int) (context.Context, func(), error) {
	if count < 1 || count > addressBurst {
		return nil, nil, ErrInvalid
	}
	conn, err := a.database.Direct().Acquire(ctx)
	if err != nil {
		return nil, nil, err
	}
	slot := -1
	for candidate := 0; candidate < 2; candidate++ {
		var locked bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1,173)+$2)`, a.zoneID, candidate).Scan(&locked); err != nil {
			conn.Release()
			return nil, nil, err
		}
		if locked {
			slot = candidate
			break
		}
	}
	if slot < 0 {
		conn.Release()
		return nil, nil, addressError(AddressPublicationPending, stepSlotDetail)
	}
	release := databaseAdmissionRelease(conn, a.zoneID, slot)
	var remaining float64
	err = conn.QueryRow(ctx, reserveBudgetSQL, a.zoneID, count).Scan(&remaining)
	if err != nil {
		release()
		if errors.Is(err, pgx.ErrNoRows) {
			err = addressError(AddressPublicationPending, stepBudgetDetail)
		}
		return nil, nil, err
	}
	reservation := &addressReservation{owner: a, remaining: count, concurrent: make(chan struct{}, 1)}
	reservation.check = func(ctx context.Context) error {
		var blocked bool
		err := conn.QueryRow(ctx, `SELECT blocked_until>statement_timestamp() FROM edge_dns_provider_budgets WHERE zone_id=$1`, a.zoneID).Scan(&blocked)
		if err != nil {
			return err
		}
		if blocked {
			return addressError(AddressPublicationPending, "provider retry after active")
		}
		return nil
	}
	reservation.refund = func(unused int) {
		if unused > 0 {
			refundCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, _ = conn.Exec(refundCtx, refundBudgetSQL, a.zoneID, unused)
		}
		release()
	}
	return context.WithValue(ctx, addressReservationKey{}, reservation), reservation.close, nil
}

func databaseAdmissionRelease(conn *pgxpool.Conn, zoneID string, slot int) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			var unlocked bool
			if err := conn.QueryRow(ctx, `SELECT pg_advisory_unlock(hashtextextended($1,173)+$2)`, zoneID, slot).Scan(&unlocked); err != nil || !unlocked {
				_ = conn.Conn().Close(ctx)
			}
			conn.Release()
		})
	}
}

func (a *databaseAddressAdmission) Block(_ context.Context, retryAfter string) error {
	delay := providerBlockDelay(retryAfter, time.Now().UTC())
	if delay <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := a.database.Pool().Exec(ctx, `INSERT INTO edge_dns_provider_budgets(zone_id,tokens,refilled_at,blocked_until)
VALUES($1,5,statement_timestamp(),statement_timestamp()+$2::interval) ON CONFLICT(zone_id) DO UPDATE SET blocked_until=GREATEST(edge_dns_provider_budgets.blocked_until,EXCLUDED.blocked_until)`, a.zoneID, delay.String())
	return err
}

func NewAddressReconciler(database *db.DB, provider AddressRecordProvider, resolver AddressResolver) (*AddressReconciler, error) {
	if database == nil || database.Direct() == nil || provider == nil || resolver == nil {
		return nil, fmt.Errorf("%w: address reconciler dependencies are required", ErrInvalid)
	}
	return &AddressReconciler{database: database, provider: provider, resolver: resolver, now: time.Now}, nil
}

func (r *AddressReconciler) OwnedHostnames(ctx context.Context, owner string) ([]string, error) {
	if r == nil || r.database == nil || !validMetadata(owner, 128) {
		return nil, fmt.Errorf("%w: publication owner is invalid", ErrInvalid)
	}
	hostnames, err := r.database.Queries().ListEdgeDNSPublicationHostnamesByOwner(ctx, owner)
	if err != nil {
		return nil, err
	}
	if len(hostnames) > 128 {
		return nil, addressError(AddressPublicationConflict, "publication hostname ownership exceeds bounds")
	}
	return hostnames, nil
}

// Reconcile serializes one hostname from durable desired state through
// provider mutation and resolver verification. Provider errors are returned
// unchanged so pending publication is never mistaken for readiness.
func (r *AddressReconciler) Reconcile(ctx context.Context, desired DesiredAddressPublication) error {
	return r.overdue(desired.Hostname, r.converge(ctx, desired, false))
}

// stepWaitLimit bounds how long a missing budget or slot counts as waiting: held slots or a spent zone budget would
// otherwise leave names unpublished in silence.
const stepWaitLimit = 10 * time.Minute

// overdue turns a wait for a step that lasted longer than stepWaitLimit into a failure, once per wait.
func (r *AddressReconciler) overdue(hostname string, err error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var typed *AddressPublicationError
	if !errors.As(err, &typed) || typed.Detail != stepBudgetDetail && typed.Detail != stepSlotDetail {
		delete(r.waiting, hostname)
		return err
	}
	since, ok := r.waiting[hostname]
	if !ok {
		if r.waiting == nil {
			r.waiting = map[string]time.Time{}
		}
		r.waiting[hostname] = r.now()
		return err
	}
	if since.IsZero() || r.now().Sub(since) <= stepWaitLimit {
		return err
	}
	r.waiting[hostname] = time.Time{}
	return addressError(AddressPublicationPending, stepOverdueDetail)
}

// readbackRequiredDetail marks the pass that changed provider records and stopped to read them back.
const (
	readbackRequiredDetail = "provider changes require independent readback"
	notConvergedDetail     = "provider records have not converged"
	stepBudgetDetail       = "provider step budget unavailable"
	stepSlotDetail         = "provider concurrency unavailable"
	stepOverdueDetail      = "no provider step for over ten minutes"
	resolverWaitDetail     = "authoritative address results have not converged"
	lookupFailedDetail     = "authoritative address lookup failed"
)

// maxAddressPasses covers replacing every record of a full set of both kinds, one provider mutation per pass.
const maxAddressPasses = 4*MaxDesiredAddressRecords + 8

// WaitingForDNS reports whether err only means "not yet", as opposed to a failure: DNS has not caught up with records the provider
// holds (normal for about one TTL after every change), or this server's own pace for the zone has no room for the step right now
// (normal when a start publishes every name at once).
func WaitingForDNS(err error) bool {
	var typed *AddressPublicationError
	if !errors.As(err, &typed) || typed.Kind != AddressPublicationPending {
		return false
	}
	return typed.Detail == readbackRequiredDetail || typed.Detail == notConvergedDetail || typed.Detail == resolverWaitDetail ||
		typed.Detail == stepBudgetDetail || typed.Detail == stepSlotDetail ||
		typed.Detail == lookupFailedDetail && slices.ContainsFunc(typed.Unwrap(), isDNSNotFound)
}

// Publish writes the desired records to the provider and returns once the provider holds exactly
// them, without waiting for resolver verification: a caller that must not wait on DNS (a new
// tunnel) proceeds on the written record, and the periodic Reconcile verifies it afterwards. An
// unchanged publication that is already written returns without touching the provider.
func (r *AddressReconciler) Publish(ctx context.Context, desired DesiredAddressPublication) error {
	return r.converge(ctx, desired, true)
}

// converge runs passes until the provider holds the desired records, or, for the periodic Reconcile, its budget is used up: the next
// one goes on from there.
func (r *AddressReconciler) converge(ctx context.Context, desired DesiredAddressPublication, publishOnly bool) error {
	failed := &addressFailures{writes: map[string]bool{}}
	var last error
	for range maxAddressPasses {
		err := r.reconcile(ctx, desired, publishOnly, failed)
		var typed *AddressPublicationError
		if !errors.As(err, &typed) || err == failed.first {
			return err
		}
		if last != nil && !publishOnly && (typed.Detail == stepBudgetDetail || typed.Detail == stepSlotDetail) {
			if failed.first != nil {
				return failed.first
			}
			return last
		}
		if typed.Kind != AddressPublicationPending || typed.Detail != notConvergedDetail {
			return err
		}
		last = err
	}
	return addressError(AddressPublicationPending, "provider records did not converge")
}

// addressFailures are the writes the provider refused in this run: they are left out, so that the others go on.
type addressFailures struct {
	writes map[string]bool // addresses to create and provider IDs to delete
	first  error
}

// reconcile is one pass, with at most one provider mutation.
func (r *AddressReconciler) reconcile(ctx context.Context, desired DesiredAddressPublication, publishOnly bool, failed *addressFailures) error {
	if r == nil || r.database == nil || r.provider == nil || r.resolver == nil {
		return fmt.Errorf("%w: address reconciler is unavailable", ErrInvalid)
	}
	host, addresses, err := validateDesiredAddressPublication(desired)
	if err != nil {
		return err
	}
	desired.Hostname, desired.Addresses = host, addresses

	conn, err := r.database.Direct().Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err = conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 172))`, host); err != nil {
		return err
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var unlocked bool
		if err := conn.QueryRow(unlockCtx, `SELECT pg_advisory_unlock(hashtextextended($1, 172))`, host).Scan(&unlocked); err != nil || !unlocked {
			_ = conn.Conn().Close(unlockCtx)
		}
	}()

	generation, err := r.persistDesired(ctx, conn.Conn(), desired)
	if err != nil {
		return err
	}
	// Reuse unchanged verified publication for one DNS TTL. Fresh resource
	// authority is persisted above; any changed tuple clears verified state.
	current, readErr := dbsqlc.New(conn.Conn()).GetEdgeDNSPublication(ctx, host)
	if readErr != nil {
		return readErr
	}
	if current.State == "verified" && current.VerifiedAt.Valid && r.now().Sub(current.VerifiedAt.Time) < 60*time.Second {
		return nil
	}
	if publishOnly && (current.State == "submitted" || current.State == "verified") && len(addresses) != 0 {
		return nil
	}
	if provider, ok := r.provider.(interface {
		ReserveAddressStep(context.Context, string) (context.Context, func(), error)
	}); ok {
		reserved, release, reserveErr := provider.ReserveAddressStep(ctx, host)
		if reserveErr != nil {
			return reserveErr
		}
		defer release()
		ctx = reserved
	}
	records, err := r.provider.ListAddressRecords(ctx, host, desired.Owner)
	if err != nil {
		return r.recordFailure(ctx, conn.Conn(), desired, generation, nil, err)
	}
	wanted := stringSet(addresses)
	fail := func(failed []AddressRecord, cause error) error {
		return r.recordFailure(ctx, conn.Conn(), desired, generation, failed, cause)
	}
	records, mutated, err := r.applyAddressStep(ctx, desired, generation, records, wanted, failed, fail)
	if err != nil {
		return err
	}
	if !addressRecordsMatch(records, desired.Owner, generation, wanted) {
		err = addressError(AddressPublicationPending, notConvergedDetail)
		if !mutated && failed.first != nil {
			err = failed.first // nothing is left but what was refused
		}
		return r.recordFailure(ctx, conn.Conn(), desired, generation, records, err)
	}
	if err := r.markState(ctx, conn.Conn(), desired, generation, records, "submitted", ""); err != nil {
		return err
	}
	if publishOnly {
		// The provider confirmed every write above; the periodic reconcile reads them back.
		return nil
	}
	if mutated {
		return addressError(AddressPublicationPending, readbackRequiredDetail)
	}
	if err := r.verifyAddressResolution(ctx, host, wanted); err != nil {
		return err
	}
	return r.markState(ctx, conn.Conn(), desired, generation, records, "verified", "")
}

// nextAddressStep is the next write: the address to create, or the stale record to delete. Stale records go as soon as an address of
// their kind that is wanted is there, so replacing a set never leaves the name without an address, and dead ones do not wait for the
// whole set. What failed is left out.
func nextAddressStep(desired []string, records []AddressRecord, wanted map[string]struct{}, failed map[string]bool) (create string, remove *AddressRecord) {
	isIPv4 := func(address string) bool { return !strings.Contains(address, ":") }
	present, serves := map[string]bool{}, map[bool]bool{}
	var stale []AddressRecord
	for _, record := range records {
		if _, ok := wanted[record.Address]; ok && !present[record.Address] {
			present[record.Address], serves[isIPv4(record.Address)] = true, true
		} else {
			stale = append(stale, record)
		}
	}
	missing := map[bool]string{}
	for _, address := range desired {
		if ipv4 := isIPv4(address); !present[address] && !failed[address] && missing[ipv4] == "" {
			missing[ipv4] = address
		}
	}
	for _, record := range stale {
		ipv4 := isIPv4(record.Address)
		if !failed[record.ProviderID] && (serves[ipv4] || missing[ipv4] == "" && (len(wanted) == 0 || len(present) > 0)) {
			return "", &record
		}
	}
	if missing[true] != "" && (!serves[true] || missing[false] == "" || serves[false]) {
		return missing[true], nil
	}
	return missing[false], nil
}

// applyAddressStep makes at most one provider mutation (nextAddressStep). A write that failed is left out from then on; its error ends
// the run only when no other write is left.
func (r *AddressReconciler) applyAddressStep(ctx context.Context, desired DesiredAddressPublication, generation uint64, records []AddressRecord, wanted map[string]struct{}, failed *addressFailures, fail func([]AddressRecord, error) error) ([]AddressRecord, bool, error) {
	for _, record := range records {
		if record.Generation > generation {
			return records, false, fail(records, addressError(AddressPublicationConflict, "provider record has a future publication generation"))
		}
	}
	create, remove := nextAddressStep(desired.Addresses, records, wanted, failed.writes)
	if create == "" && remove == nil {
		return records, false, nil
	}
	writeCtx, cancel, err := publicationWriteContext(ctx, desired)
	if err != nil {
		return records, false, err
	}
	defer cancel()
	write := create
	if remove != nil {
		write = remove.ProviderID
		if err = r.provider.DeleteAddressRecord(writeCtx, *remove); err == nil {
			return slices.DeleteFunc(slices.Clone(records), func(record AddressRecord) bool { return record.ProviderID == remove.ProviderID }), true, nil
		}
	} else {
		var created AddressRecord
		if created, err = r.provider.CreateAddressRecord(writeCtx, AddressRecord{Hostname: desired.Hostname, Address: create, Owner: desired.Owner, Generation: generation, Private: desired.AllowPrivate}, desired.IPv6ReachabilityVerified); err == nil {
			return append(slices.Clone(records), created), true, nil
		}
	}
	failed.writes[write] = true
	if failed.first == nil {
		failed.first = err
	}
	if create, remove = nextAddressStep(desired.Addresses, records, wanted, failed.writes); create != "" || remove != nil {
		err = addressError(AddressPublicationPending, notConvergedDetail)
	} else {
		err = failed.first
	}
	return records, false, fail(records, err)
}

func (r *AddressReconciler) verifyAddressResolution(ctx context.Context, host string, wanted map[string]struct{}) error {
	resolved, lookupErr := r.resolver.LookupHost(ctx, addressLookupHostname(host))
	if lookupErr != nil && !(len(wanted) == 0 && isDNSNotFound(lookupErr)) {
		return addressErrorWithCauses(AddressPublicationPending, lookupFailedDetail, 0, lookupErr)
	}
	if !resolvedAddressesMatch(resolved, wanted) {
		// Provider readback above proved that the exact A/AAAA records are gone.
		// A parent wildcard can still answer this name; independently compare a
		// fresh sibling before accepting that inherited response as withdrawal.
		_, parent, exact := strings.Cut(host, ".")
		if len(wanted) != 0 || !exact || strings.HasPrefix(host, "*.") {
			return addressError(AddressPublicationPending, resolverWaitDetail)
		}
		inherited, err := r.resolver.LookupHost(ctx, addressLookupHostname("*."+parent))
		if err != nil {
			return addressErrorWithCauses(AddressPublicationPending, "parent wildcard lookup failed", 0, err)
		}
		if len(inherited) == 0 || !resolvedAddressesMatch(resolved, stringSet(inherited)) {
			return addressError(AddressPublicationPending, "withdrawn address does not match the parent wildcard")
		}
	}
	return nil
}

func (r *AddressReconciler) persistDesired(ctx context.Context, conn *pgx.Conn, desired DesiredAddressPublication) (uint64, error) {
	encoded, _ := json.Marshal(desired.Addresses)
	row, err := dbsqlc.New(conn).UpsertEdgeDNSPublicationDesired(ctx, dbsqlc.UpsertEdgeDNSPublicationDesiredParams{
		Hostname: desired.Hostname, OwnerID: desired.Owner, ResourceGeneration: int64(desired.ResourceGeneration),
		ReadinessVersion: desired.ReadinessVersion, ObservedAt: desired.ObservedAt.UTC(),
		ValidUntil:       sql.NullTime{Time: desired.ValidUntil.UTC(), Valid: !desired.ValidUntil.IsZero()},
		DesiredAddresses: encoded, Now: r.now().UTC(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, addressError(AddressPublicationConflict, "hostname is owned by another resource or newer generation")
	}
	if err != nil {
		return 0, err
	}
	return uint64(row.PublicationGeneration), nil
}

func (r *AddressReconciler) recordFailure(ctx context.Context, conn *pgx.Conn, desired DesiredAddressPublication, generation uint64, records []AddressRecord, cause error) error {
	kind := "provider_failure"
	var publicationError *AddressPublicationError
	if errors.As(cause, &publicationError) && publicationError != nil {
		kind = string(publicationError.Kind)
	} else {
		publicationError = nil
	}
	// The caller's context is often what ran out (a temporary tunnel's 4 s publish): the failure is recorded on a context of
	// its own, or the row would stay "desired" with no trace of the attempt.
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := r.markState(recordCtx, conn, desired, generation, records, "failed", kind); err != nil {
		publicationKind := AddressPublicationPending
		if publicationError != nil {
			publicationKind = publicationError.Kind
		}
		return addressErrorWithCauses(publicationKind, "provider failure could not be recorded", 0, cause, err)
	}
	return cause
}

func (r *AddressReconciler) markState(ctx context.Context, conn *pgx.Conn, desired DesiredAddressPublication, generation uint64, records []AddressRecord, state, failure string) error {
	if records == nil {
		records = []AddressRecord{}
	}
	encoded, _ := json.Marshal(records)
	now := r.now().UTC()
	queries := dbsqlc.New(conn)
	var rows int64
	var err error
	switch state {
	case "submitted":
		rows, err = queries.MarkEdgeDNSPublicationSubmitted(ctx, dbsqlc.MarkEdgeDNSPublicationSubmittedParams{ProviderRecords: encoded, Now: now, Hostname: desired.Hostname, OwnerID: desired.Owner, PublicationGeneration: int64(generation)})
	case "verified":
		rows, err = queries.MarkEdgeDNSPublicationVerified(ctx, dbsqlc.MarkEdgeDNSPublicationVerifiedParams{ProviderRecords: encoded, Now: sql.NullTime{Time: now, Valid: true}, Hostname: desired.Hostname, OwnerID: desired.Owner, PublicationGeneration: int64(generation)})
	case "failed":
		rows, err = queries.MarkEdgeDNSPublicationFailed(ctx, dbsqlc.MarkEdgeDNSPublicationFailedParams{ProviderRecords: encoded, FailureCode: sql.NullString{String: failure, Valid: failure != ""}, Now: now, Hostname: desired.Hostname, OwnerID: desired.Owner, PublicationGeneration: int64(generation)})
	default:
		return fmt.Errorf("%w: publication state is invalid", ErrInvalid)
	}
	if err != nil {
		return err
	}
	if rows != 1 {
		return addressError(AddressPublicationConflict, "publication generation changed")
	}
	return nil
}

func validateDesiredAddressPublication(desired DesiredAddressPublication) (string, []string, error) {
	host, _, err := normalizeHostname(desired.Hostname)
	if err != nil || !validMetadata(desired.Owner, 128) || desired.ResourceGeneration == 0 || desired.ResourceGeneration > maxPlatformGeneration || desired.ObservedAt.IsZero() {
		return "", nil, fmt.Errorf("%w: desired address publication is invalid", ErrInvalid)
	}
	set := make(map[string]struct{}, len(desired.Addresses))
	addresses, ipv4 := make([]string, 0, len(desired.Addresses)), 0
	for _, raw := range desired.Addresses {
		ip, parseErr := netip.ParseAddr(raw)
		if parseErr != nil || !allowedAddress(ip, desired.AllowPrivate) || ip.Is6() && !desired.IPv6ReachabilityVerified {
			return "", nil, fmt.Errorf("%w: desired address is invalid", ErrInvalid)
		}
		canonical := ip.Unmap().String()
		if _, exists := set[canonical]; exists {
			continue
		}
		set[canonical] = struct{}{}
		addresses = append(addresses, canonical)
		if ip.Unmap().Is4() {
			ipv4++
		}
	}
	if max(ipv4, len(addresses)-ipv4) > MaxDesiredAddressRecords {
		return "", nil, fmt.Errorf("%w: too many desired addresses", ErrInvalid)
	}
	sort.Strings(addresses)
	if len(addresses) > 0 && (!validMetadata(desired.ReadinessVersion, 256) || desired.ValidUntil.IsZero() || !desired.ValidUntil.After(time.Now())) {
		return "", nil, fmt.Errorf("%w: ready address authority is invalid or expired", ErrInvalid)
	}
	return host, addresses, nil
}

func publicationWriteContext(parent context.Context, desired DesiredAddressPublication) (context.Context, context.CancelFunc, error) {
	if len(desired.Addresses) == 0 {
		ctx, cancel := context.WithCancel(parent)
		return ctx, cancel, nil
	}
	if !desired.ValidUntil.After(time.Now()) {
		return nil, nil, addressError(AddressPublicationPending, "ready address authority expired before provider write")
	}
	ctx, cancel := context.WithDeadline(parent, desired.ValidUntil)
	return ctx, cancel, nil
}

func stringSet(values []string) map[string]struct{} {
	result := make(map[string]struct{}, len(values))
	for _, value := range values {
		result[value] = struct{}{}
	}
	return result
}

func addressRecordsMatch(records []AddressRecord, owner string, generation uint64, wanted map[string]struct{}) bool {
	if len(records) != len(wanted) {
		return false
	}
	seen := make(map[string]struct{}, len(records))
	for _, record := range records {
		if record.Owner != owner || record.Generation == 0 || record.Generation > generation {
			return false
		}
		if _, ok := wanted[record.Address]; !ok {
			return false
		}
		seen[record.Address] = struct{}{}
	}
	return len(seen) == len(wanted)
}

func addressLookupHostname(host string) string {
	if !strings.HasPrefix(host, "*.") {
		return host
	}
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return "pb-verify." + strings.TrimPrefix(host, "*.")
	}
	return "pb-" + hex.EncodeToString(random) + "." + strings.TrimPrefix(host, "*.")
}

func isDNSNotFound(err error) bool {
	dnsError, ok := err.(*net.DNSError)
	return ok && dnsError != nil && dnsError.IsNotFound
}

func resolvedAddressesMatch(values []string, wanted map[string]struct{}) bool {
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		ip, err := netip.ParseAddr(value)
		if err != nil {
			return false
		}
		address := ip.Unmap().String()
		if _, ok := wanted[address]; !ok {
			return false
		}
		seen[address] = struct{}{}
	}
	return len(seen) == len(wanted)
}
