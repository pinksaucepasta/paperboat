package tailnet

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	mrand "math/rand/v2"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/shared/backoff"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

type NetworkAPI interface {
	RegisterPeerNetwork(context.Context, api.PeerNetworkRegistration) (api.PeerNetworkRegistrationResult, error)
	PeerNetworkConfiguration(context.Context, api.PeerNetworkConfigurationRequest) (api.PeerNetworkConfigurationResult, error)
}

// Register persists a proposed key before sending its public half. Deterministic
// operation identity makes a lost response retryable after process restart.
// Only a verified configuration commits the staged key.
func (a *Authority) Register(ctx context.Context, client NetworkAPI, rotate bool) error {
	if err := a.registerKey(ctx, client, rotate); err != nil {
		return err
	}
	return a.Refresh(ctx, client)
}

// registerKey sends the public registration material; the server keeps the network key generation when only the
// endpoint certificate changed.
func (a *Authority) registerKey(ctx context.Context, client NetworkAPI, rotate bool) error {
	if client == nil || ctx == nil {
		return ErrAuthority
	}
	public, generation, err := a.PrepareKey(rotate)
	if err != nil {
		return err
	}
	// Rebind an unchanged WireGuard key when the endpoint certificate was
	// renewed. The server keeps the network key generation in that case.
	discovery, err := a.discoveryPublicKey(public)
	if err != nil {
		return err
	}
	hash := sha256.Sum256([]byte(a.options.Issuer + "\x00" + a.options.Self.AccountID + "\x00" + a.options.Self.EndpointID + "\x00" + a.options.Self.QUICCertificateFingerprint + "\x00" + strconv.FormatUint(generation, 10) + "\x00" + public))
	_, err = client.RegisterPeerNetwork(ctx, api.PeerNetworkRegistration{OperationID: "network_" + hex.EncodeToString(hash[:]), WireGuardPublicKey: public, DiscoPublicKey: discovery, ExpectedKeyGeneration: generation, QUICCertificateFingerprint: a.options.Self.QUICCertificateFingerprint})
	if err != nil {
		return a.rejectRefusedAuthority(err)
	}
	return nil
}

// reregisterAfter bounds how often a refused identity is registered again.
const reregisterAfter = 5 * time.Minute

// refusedConfiguration is what a refresh does with a configuration this authority refuses: it names why in the log and to the
// daemon's health, and re-registers when the server holds another identity for this machine than the pinned one
// (a renewed certificate), so every later refresh is not refused for the same reason.
func (a *Authority) refusedConfiguration(ctx context.Context, client NetworkAPI, err error) {
	diagnosticlog.TryWarn("peer network configuration refused", "reason", err)
	if a.options.OnAuthority != nil {
		a.options.OnAuthority(err)
	}
	last := a.reregistered.Load()
	if !errors.Is(err, ErrSelfMismatch) || last != nil && time.Since(*last) < reregisterAfter {
		return
	}
	now := time.Now()
	a.reregistered.Store(&now)
	if regErr := a.registerKey(ctx, client, false); regErr != nil {
		diagnosticlog.TryWarn("registering this machine again failed", "error", regErr)
	}
}

// An explicit denial revokes the restart cache too; an outage never does.
func (a *Authority) rejectRefusedAuthority(err error) error {
	var response *api.APIError
	// A refused credential renewal is the same denial, answered before the request could be sent.
	if !errors.Is(err, api.ErrUnauthenticated) && !errors.Is(err, enrollment.ErrRenewalRefused) && !(errors.As(err, &response) && (response.Status == 401 || response.Status == 403)) {
		return err
	}
	a.updateMu.Lock()
	defer a.updateMu.Unlock()
	cacheErr := a.options.Store.SavePeerNetworkConfiguration(a.options.Issuer, a.options.Self.AccountID, a.options.Self.EndpointID, "")
	a.mu.Lock()
	a.dropLocked()
	a.mu.Unlock()
	return errors.Join(err, cacheErr)
}

// RestoreOrRegister resumes exact verified authority before doing control-plane work.
// Run renews it immediately; a new identity must register before it can listen.
func (a *Authority) RestoreOrRegister(ctx context.Context, client NetworkAPI) error {
	if ctx == nil || client == nil {
		return ErrAuthority
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := a.Restore(ctx); err == nil {
		diagnosticlog.TryInfo("native packet lifecycle", "stage", "restore_ok")
		return nil
	}
	diagnosticlog.TryInfo("native packet lifecycle", "stage", "restore_failed")
	return a.Register(ctx, client, false)
}

// registerBeforeRestore is how long RegisterOrRestore waits for Paperboat before it keeps an expired configuration
// restored from this machine; a reachable control plane answers well within it.
const registerBeforeRestore = 2 * time.Second

// RegisterOrRestore resumes the configuration last verified on this machine. While that configuration is within its
// signed lifetime it is used at once and Run renews it in the background: the first command after a restart dials
// without a control-plane round trip (P-15 finding 1; Tailscale dials from its cached netmap). Past its lifetime, or
// with none, Paperboat is asked first, so a peer revoked while this process was down is refused at once; only when
// Paperboat cannot be reached (no answer within registerBeforeRestore, or a 5xx) is the expired configuration kept,
// so a restart during an outage keeps its peers (F21-01). An answer refusing this endpoint (4xx), or a sign-in refused
// before the request went out, is returned: refused authority is never kept. Run keeps refreshing either way.
func (a *Authority) RegisterOrRestore(ctx context.Context, client NetworkAPI, rotate bool) error {
	if ctx == nil || client == nil {
		return ErrAuthority
	}
	restored := a.Restore(ctx) == nil
	if restored && !a.restoredExpired() {
		diagnosticlog.TryInfo("native packet lifecycle", "stage", "restore_ok")
		return nil
	}
	registerCtx := ctx
	if restored {
		var cancel context.CancelFunc
		registerCtx, cancel = context.WithTimeout(ctx, registerBeforeRestore)
		defer cancel()
	}
	err := a.Register(registerCtx, client, rotate)
	var answered *api.APIError
	if err == nil || !restored || errors.As(err, &answered) && answered.Status < 500 || a.dropped() {
		return err
	}
	diagnosticlog.TryWarn("Paperboat is unreachable; using the last verified peer network configuration", "error", err)
	a.renewalFailing.Store(true)
	return nil
}

// dropped reports whether a refusal answered before the request went out (signed out, renewal refused) dropped the
// restored configuration; that error is returned as it is, never treated as an outage.
func (a *Authority) dropped() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.current == nil
}

// restoredExpired reports whether the configuration in force is past its signed lifetime (or there is none).
func (a *Authority) restoredExpired() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.current == nil || serverclock.Now().Unix() >= a.current.ExpiresAt
}

// Refresh renews the signed configuration now. A machine engine waits for a token of the process's renewal
// budget first (bounded by ctx): per-operation refreshes for new grants bypassed it and ran a host at 15 a
// minute under inspect load (Linux test machine 2026-10-27).
func (a *Authority) Refresh(ctx context.Context, client NetworkAPI) error {
	if err := a.awaitBudget(ctx, false); err != nil {
		return err
	}
	return a.refresh(ctx, client, time.Time{})
}

// awaitBudget holds a machine engine's renewal for the process budget (urgent: only for a 429's hold). The server's
// Retry-After holds every role in refresh itself.
func (a *Authority) awaitBudget(ctx context.Context, urgent bool) error {
	if !a.budgeted() {
		return nil
	}
	return renewalBudget.wait(ctx, urgent)
}

// RefreshForAdmission renews before admitting a stream whose server-signed credential names a grant this host does
// not hold yet (a grant just added). Like a server-announced change it never waits for the budget, only for a 429's
// hold: it is one request per new grant, and waiting for a token let admission time out (F9-04, Linux test machine 2026-10-27).
//
// Like Tailscale's controlclient updateRoutine, a 429 waits the server's Retry-After and retries within ctx
// instead of refusing the stream, and every admission whose stream arrived before a renewal started shares
// that renewal: a burst of new operations is one request, not one each (a test VM feat9: per-stream renewals hit
// the machine's 429, refused a stream and held every admission 12 s).
func (a *Authority) RefreshForAdmission(ctx context.Context, client NetworkAPI) error {
	since := time.Now()
	for refused := 0; ; {
		if err := a.awaitBudget(ctx, true); err != nil {
			return err
		}
		err := a.refresh(ctx, client, since)
		var apiErr *api.APIError
		switch {
		case errors.As(err, &apiErr) && apiErr.Status == http.StatusTooManyRequests:
		case errors.Is(err, ErrRegionalAuthority) && refused < admissionRefusedRetries:
			// The answer's candidate set was refused (a pair signed under another generation, a set not yet
			// valid): the next answer is signed afresh, so an operation waits a moment for it instead of failing.
			refused++
			since = time.Time{} // the refused renewal satisfies nobody: ask again
			select {
			case <-time.After(backoff.Jitter(admissionRefusedWait)):
			case <-ctx.Done():
				return ctx.Err()
			}
		default:
			return err
		}
	}
}

// admissionRefusedRetries and admissionRefusedWait bound how often an admission renewal whose signed regional
// candidate set the authority refused is asked again, and the wait before each ask.
const (
	admissionRefusedRetries = 2
	admissionRefusedWait    = 250 * time.Millisecond
)

// budgeted reports whether this engine's renewals count against the machine's renewal budget: every engine
// on a machine credential. The CLI daemon renews on the user's credential and a user command must not wait.
func (a *Authority) budgeted() bool { return budgetedEngine(a) }

var budgetedEngine = func(a *Authority) bool { return a.options.Self.Role != "cli" }

// inForce reports whether the configuration of this generation is the one loaded in this process.
func (a *Authority) inForce(generation uint64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.current != nil && a.current.Generation == generation
}

// catchUpTimeout bounds how long CatchUp holds a stream for Paperboat's answer.
const catchUpTimeout = 2 * time.Second

// CatchUp renews before a stream is dialed or admitted when the configuration held here may miss a revocation: the
// server announced a change that is not applied yet (Run spaces and spreads those renewals over up to ~2.5 s), or
// this machine hears no announcements (hearing false: its event stream broke and reconnects within seconds). A
// refusal drops the configuration, so the caller's own checks then refuse the stream. Without an answer the held one
// stays in force (offline until revoked, F21-01), and once a renewal failed nothing waits again while the event
// stream is down too. Streams that wait together share one request.
func (a *Authority) CatchUp(ctx context.Context, client NetworkAPI, hearing bool) {
	since := time.Now()
	if hearing {
		announced := a.announced.Load()
		if announced == nil {
			return
		}
		since = *announced
	} else if a.renewalFailing.Load() {
		return
	}
	// Not the stream's own cancellation: a caller that gives up must not make Paperboat look unreachable.
	request, cancel := context.WithTimeout(context.WithoutCancel(ctx), catchUpTimeout)
	defer cancel()
	if err := a.refresh(request, client, since); err != nil {
		diagnosticlog.TryWarn("peer network was not brought up to date before a stream", "error", err)
	}
}

// refreshedSince records an applied renewal that sent its request at started: the server signed it after every change
// it had announced before. Callers hold refreshSlot.
func (a *Authority) refreshedSince(started time.Time) {
	a.refreshedFrom = started
	if announced := a.announced.Load(); announced != nil && started.After(*announced) {
		a.announced.CompareAndSwap(announced, nil)
	}
}

// refresh renews the signed configuration. A non-zero since is satisfied without a request by a renewal
// that sent its request after since: the server signed that configuration after anything committed before.
func (a *Authority) refresh(ctx context.Context, client NetworkAPI, since time.Time) error {
	if client == nil || ctx == nil {
		return ErrAuthority
	}
	select {
	case a.refreshSlot <- struct{}{}:
		defer func() { <-a.refreshSlot }()
	case <-ctx.Done():
		return ctx.Err()
	case <-a.done:
		return ErrAuthority
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !since.IsZero() && a.refreshedFrom.After(since) {
		return nil
	}
	// Inside the slot: renewals queued behind one the server answered with a Retry-After wait it out too, every role.
	if err := renewalBudget.waitRetryAfter(ctx); err != nil {
		return err
	}
	started := time.Now()
	// The configuration held here is the base of a delta answer (peernetwork.ConfigurationDelta); an answer that does
	// not rebuild into a configuration this authority accepts is asked again in full, once.
	held, _ := a.options.Store.LoadPeerNetworkConfiguration(a.options.Issuer, a.options.Self.AccountID, a.options.Self.EndpointID, MaxConfigurationBytes)
	var result api.PeerNetworkConfigurationResult
	for full := false; ; full = true {
		operation, err := uuid.NewRandom()
		if err != nil {
			return err
		}
		request := api.PeerNetworkConfigurationRequest{OperationID: "operation_" + operation.String(), AdmittedScopes: a.AdmittedScopes()}
		request.Endpoints = a.endpointReportDue()
		request.HomeRelay = a.homeRelayReport()
		a.saveHome(request.HomeRelay)
		request.Authority = api.PeerNetworkAuthorityUntilRevoked
		// A base is named only for the configuration in force here: a restarted process has it on disk but not loaded.
		if generation := peernetwork.ConfigurationGeneration(held); !full && a.inForce(generation) {
			request.BaseGeneration = generation
		}
		result, err = client.PeerNetworkConfiguration(ctx, request)
		a.renewalFailing.Store(err != nil) // every renewal path (Run, Refresh, admission) says whether Paperboat answered
		diagnosticlog.TryInfo("native packet lifecycle", "stage", "refresh_answered", "failed", err != nil, "delta", err == nil && result.ConfigurationDelta != nil, "duration_ms", time.Since(started).Milliseconds())
		if err == nil && request.Endpoints != nil {
			a.endpointsReported(*request.Endpoints)
		}
		if err != nil {
			var apiErr *api.APIError
			// 429 (rate limited) and 503 with a Retry-After (the server shedding a restart's reconnect burst) both name
			// when to come back: the server's jittered delay spreads the fleet, a fixed backoff would not.
			if errors.As(err, &apiErr) && (apiErr.Status == http.StatusTooManyRequests || apiErr.Status == http.StatusServiceUnavailable && apiErr.RetryAfter > 0) {
				renewalBudget.hold(time.Now(), apiErr.RetryAfter)
			}
			return a.rejectRefusedAuthority(err)
		}
		if result.Unchanged {
			if full {
				return refused("unchanged answer to a request without a base")
			}
			if !a.inForce(request.BaseGeneration) {
				continue // dropped while the request ran: nothing here for "unchanged" to keep
			}
			// Nothing changed since the held configuration: it, its candidates and its grants stand.
			if a.options.OnAuthority != nil {
				a.options.OnAuthority(nil)
			}
			a.refreshedSince(started)
			return nil
		}
		token := result.Configuration
		if result.ConfigurationDelta != nil {
			if token, err = result.ConfigurationDelta.Rebuild(held); err != nil {
				if !full {
					diagnosticlog.TryInfo("native packet lifecycle", "stage", "refresh_delta_refused", "error", err)
					continue
				}
				return refused("configuration delta does not apply: %v", err)
			}
		}
		if err := a.knowSigningKeys(ctx, append([]string{token, result.CandidateSet}, result.RelayGrants...)); err != nil {
			return err
		}
		if err := a.Apply(ctx, token); err != nil {
			if errors.Is(err, errBehindAuthority) { // it may lack a revocation
				if !full {
					continue
				}
				return err
			}
			if errors.Is(err, ErrStaleAuthority) {
				a.refreshedSince(started)
				return nil
			}
			if errors.Is(err, ErrAuthority) && result.ConfigurationDelta != nil && !full {
				diagnosticlog.TryInfo("native packet lifecycle", "stage", "refresh_delta_refused", "error", err)
				continue
			}
			if errors.Is(err, ErrAuthority) {
				a.refusedConfiguration(ctx, client, err)
			}
			return err
		}
		break
	}
	if a.options.OnAuthority != nil {
		a.options.OnAuthority(nil)
	}
	a.saveRelays(result.CandidateSet, result.RelayGrants)
	if result.CandidateSet == "" {
		a.refreshedSince(started)
		a.relay.mu.Lock()
		a.relay.tokens = nil
		a.relay.grants = nil
		a.relay.mu.Unlock()
		return nil
	}
	if err := a.ApplyRegionalCandidates(ctx, result.CandidateSet); err != nil {
		a.relay.mu.Lock()
		a.relay.tokens = nil
		a.relay.grants = nil
		a.relay.mu.Unlock()
		return err
	}
	// Only a renewal whose candidate set was applied too is shared with the admissions that asked before it.
	a.refreshedSince(started)
	return a.ApplyRelayGrants(ctx, result.RelayGrants)
}

// Run refreshes current authority with bounded requests. Cancellation releases
// every attached engine. Transient control-plane loss never extends cached expiry.
// A failed renewal is reported once per failure streak (errorreport.Streak), its recovery once.
func (a *Authority) Run(ctx context.Context, client NetworkAPI) error {
	if ctx == nil || client == nil {
		return ErrAuthority
	}
	// The native owner closes QUIC sessions before closing this packet authority.
	ctx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	watchDone := make(chan struct{})
	defer close(watchDone)
	go func() {
		select {
		case <-a.done:
			cancelRun()
		case <-watchDone:
		}
	}()
	timer := time.NewTimer(0)
	defer timer.Stop()
	due := time.Now() // when timer fires
	reset := func(wait time.Duration) {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(wait)
		due = time.Now().Add(wait)
	}
	// An on-demand request or an applied configuration may bring the next refresh forward, never push it
	// back: the wake from the configuration a refresh had just applied re-armed the regular cadence over a
	// pending on-demand refresh (an announced withdrawal then waited for the next renewal), and earlier
	// over the regional recovery renewal (every relay withdrawn about every 17 s).
	earlier := func(wait time.Duration) {
		if time.Now().Add(wait).Before(due) {
			reset(wait)
		}
	}
	var lastRefresh, lastUrgent time.Time
	unreached := false // the last renewal failed before it reached any server
	stopProbe := func() {}
	defer func() { stopProbe() }()
	urgent := false // the pending renewal was announced by the server: it skips the budget's wait
	failures := 0
	unusable := 0 // consecutive successful renewals that brought no usable relay
	// A refused or failing renewal leaves this machine's peers stale or missing: once per failure streak.
	streak := errorreport.Streak{Operation: "peer_network", Code: "peer_authority_failed"}
	for {
		select {
		case <-a.done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-a.relayAnswered:
			if failures > 0 { // one retry now; the failure count stays, so a failing server keeps its backoff
				reset(0)
			}
			// The relays answer: dial them now from the last known list, alongside the renewal, not after it.
			a.relay.mu.Lock()
			recovery := a.relay.recovery
			a.relay.mu.Unlock()
			if recovery != nil {
				recovery.poke()
			}
		case <-a.networkMoved:
			if failures > 0 { // a working renewal keeps its schedule; a failing one tries the new network now
				failures = 0
				reset(0)
			}
		case <-a.refreshNow:
			if failures > 0 && a.announced.Load() == nil {
				// The server is failing: the backoff schedule already decides when to retry. One that announces a
				// change answers again: waiting out the backoff (up to 90 s) kept a revoked peer that long.
				continue
			}
			earlier(max(0, onDemandRefreshSpacing-time.Since(lastRefresh)))
		case <-a.refreshUrgent:
			// A server-announced change (revocation, peer change) is renewed at once while the budget has tokens
			// for those (takeAnnounced), and spaced: a request inside the spacing is deferred to its end, and
			// requests while one is pending coalesce into it. A storm then waits for tokens like any renewal.
			// A failing server keeps its backoff until it announces a change.
			if (failures == 0 || a.announced.Load() != nil) && !urgent {
				// Every endpoint of an account hears one change at once; a random spread keeps their renewals
				// (and the server's signing) from arriving as one burst, like NetBird's debounced peer updates.
				wait := max(0, urgentRefreshSpacing-time.Since(lastUrgent)) + urgentSpread()
				lastUrgent, urgent = time.Now().Add(wait), true
				earlier(wait)
			}
		case <-a.refreshWake:
			// A configuration applied elsewhere may expire sooner than the current schedule.
			earlier(a.nextRefresh(nil, 0, unusable))
		case <-timer.C:
			if wait := renewalBudget.retryAfter(time.Now()); wait > 0 {
				// The server's 429/503 Retry-After holds every renewal of every role, whatever woke this one.
				reset(wait)
				continue
			}
			if a.budgeted() {
				var wait time.Duration
				if urgent {
					wait = renewalBudget.takeAnnounced(time.Now())
				} else {
					wait = renewalBudget.take(time.Now(), false)
				}
				if wait > 0 {
					reset(wait)
					continue
				}
			}
			urgent = false
			bound := 10 * time.Second
			if unreached {
				bound = unreachedAttempt
			}
			var connected atomic.Bool
			request, cancel := context.WithTimeout(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
				GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
			}), bound)
			select { // this renewal answers an on-demand request already queued: no second one a second later
			case <-a.refreshNow:
			default:
			}
			select { // nor does a relay answer queued before it skip the next failure's wait
			case <-a.relayAnswered:
			default:
			}
			err := a.refresh(request, client, time.Time{})
			lastRefresh = time.Now()
			cancel()
			unreached = err != nil && !connected.Load() && ctx.Err() == nil
			if err != nil {
				failures++
				if failures == 1 {
					// Once per failure streak: the first relay answer proves the network is back and ends the backoff;
					// a server that is down while relays answer gets one extra renewal, not one per answer.
					stopProbe = a.startRelayProbe(ctx)
				}
			} else {
				failures = 0
				stopProbe()
			}
			if err != nil && ctx.Err() == nil {
				streak.Fail(ctx, "peer_authority", err)
			} else if err == nil {
				streak.Succeed(ctx)
			}
			if err == nil {
				if _, usable := a.regionalRenewalDelay(serverclock.Now()); usable {
					unusable = 0
				} else {
					unusable++
				}
			}
			reset(a.nextRefresh(err, failures, unusable))
		}
	}
}

// knowSigningKeys fetches the key set only when a token names a key the cache does not hold (a rotation, or
// the cache's own lifetime ending). Every refresh fetched it before, about twice a minute per engine; the
// set now changes on rotation only, and the server says how long a fetched one stays current (F21-18).
func (a *Authority) knowSigningKeys(ctx context.Context, tokens []string) error {
	refresher, ok := a.options.Keys.(interface{ Refresh(context.Context) error })
	if !ok {
		return nil
	}
	for _, token := range tokens {
		encoded, _, found := strings.Cut(token, ".")
		if !found {
			continue
		}
		header, err := base64.RawURLEncoding.DecodeString(encoded)
		var h struct {
			KeyID string `json:"kid"`
		}
		if err != nil || json.Unmarshal(header, &h) != nil || h.KeyID == "" {
			continue // the token's own verification refuses it
		}
		if _, known, err := a.options.Keys.Lookup(ctx, h.KeyID); err == nil && known {
			continue
		}
		return refresher.Refresh(ctx)
	}
	return nil
}

// regionalUnusableRetry and regionalUnusableRetryMaximum space renewals while the signed configuration
// names no usable relay (a relay outage, or relays withheld): every engine renewing every ~9 s, or every
// second before, for as long as that lasted is the whole fleet polling. No topic announces a relay coming
// back, so the cap bounds how long a recovered relay waits to be used; direct paths do not wait for it. At a
// minute an idle machine with no relay to use (staging has none) made ~11 renewals per 10 minutes, a fifth of
// its request budget (PR-03).
const (
	regionalUnusableRetry        = 8 * time.Second
	regionalUnusableRetryMaximum = 5 * time.Minute
)

// nextRefresh is the wait before the next refresh after one that ended with err (nil on success),
// failures consecutive failures and unusable consecutive renewals that brought no usable relay.
func (a *Authority) nextRefresh(err error, failures, unusable int) time.Duration {
	delay := a.idleRefreshDelay()
	a.relay.mu.Lock()
	recovery := a.relay.recovery
	a.relay.mu.Unlock()
	// Signed health observations are judged as of signing and a set stays usable until it expires (eligible), so a
	// bound pair with a working path renews on the idle cadence: relay health changes arrive as peer_network events.
	// Only a lost path (repair) renews before the earliest observation ends, so its relays are not withdrawn.
	// F21-18: the bound pair alone kept every engine with an open stream renewing every 4-12 s.
	recovering := recovery != nil && recovery.repair.Load()
	switch {
	case recovering:
		delay = backoff.Retry(unusable, regionalUnusableRetry, regionalUnusableRetryMaximum)
		if due, ok := a.regionalRenewalDelay(serverclock.Now()); ok {
			delay = due
		}
	case unusable > 0:
		// No relay is usable and no topic announces one coming back: retry on the regional backoff.
		delay = backoff.Retry(unusable, regionalUnusableRetry, regionalUnusableRetryMaximum)
	}
	// A signed configuration may be much shorter than the regional cadence.
	// Reserve half its remaining lifetime for renewal. A failed refresh retries after a short, growing, jittered
	// delay; cached authority still expires independently, including while a
	// request is pending.
	if err != nil {
		delay = min(delay, refreshRetryDelay(failures))
		if a.expiresAt.Load() == 0 {
			// No configuration yet: refreshDelay would clamp to 1 s, so a 429 or an outage before the first
			// configuration retried every second forever (2 req/s per carrier install, prod 2026-10-27).
			return delay
		}
	}
	return a.refreshDelay(delay)
}

// regionalRenewBefore is how long before the earliest signed observation ends a renewal starts;
// regionalMinimumRenewal bounds renewals when the server's observations arrive already old.
const (
	regionalRenewBefore    = 3 * time.Second
	regionalMinimumRenewal = 4 * time.Second
)

// regionalRenewalDelay is when to renew so the eligible relays' observations stay fresh. It
// reports false when no relay is eligible.
func (a *Authority) regionalRenewalDelay(now time.Time) (time.Duration, bool) {
	a.mu.Lock()
	candidates := a.regional
	a.mu.Unlock()
	nodes, _, err := eligible(candidates, "relay", "derp_quic", nil, now)
	if err != nil || len(nodes) == 0 {
		return 0, false
	}
	return regionalRenewalAfter(nodes, now), true
}

func regionalRenewalAfter(nodes []RegionalNode, now time.Time) time.Duration {
	earliest := time.Unix(min(nodes[0].ObservedAt, nodes[0].CapacityObservedAt), 0)
	for _, n := range nodes[1:] {
		if observed := time.Unix(min(n.ObservedAt, n.CapacityObservedAt), 0); observed.Before(earliest) {
			earliest = observed
		}
	}
	return max(earliest.Add(peernetwork.RegionalObservationMaxAge-regionalRenewBefore).Sub(now), regionalMinimumRenewal)
}

// refreshRetryDelay is the wait after the failures-th consecutive failed refresh: one second,
// doubling to a one-minute ceiling, each spread over half to one and a half times (backoff.Retry)
// so clients that failed together do not retry together.
func refreshRetryDelay(failures int) time.Duration {
	return backoff.Retry(failures, time.Second, time.Minute)
}

// unreachedAttempt bounds a renewal after one that reached no server (no connection: the network drops everything,
// or nothing listens). Such an attempt waits for a lookup or connect sent into the outage, and the full 10 s bound
// kept a returned network unused that long (F21-49). The retry schedule stays the failure backoff, so a server that is
// down is not asked more often; a local network change ends the backoff (NetworkChanged).
const unreachedAttempt = 3 * time.Second

// urgentRefreshSpacing spaces the renewals server-announced changes start (on top of the renewal budget). A revoked
// CLI session must end its running exec and terminal within about 2 s, so a revoke that follows another
// announcement waits at most this long plus urgentRefreshSpread.
const urgentRefreshSpacing = 2 * time.Second

// urgentRefreshSpread bounds the random delay an announced renewal waits so an account's endpoints spread out;
// with the spacing above a revoke still lands within about 2.5 s.
const urgentRefreshSpread = 500 * time.Millisecond

func urgentSpreadRandom() time.Duration {
	return time.Duration(mrand.Int64N(int64(urgentRefreshSpread)))
}

var urgentSpread = urgentSpreadRandom

// onDemandRefreshSpacing bounds how often RequestRefresh can make Run call the server.
const onDemandRefreshSpacing = time.Second

// idleRefreshDelay is the fallback renewal of a configuration nobody announced a change to, 15 to 25 minutes
// by default (three quarters to five quarters of the engine's IdleRefresh).
// The signed network stays in force until a newer one or a revocation replaces it (Tailscale's netmap has no
// expiry), every change wakes a renewal through machine events, and an event stream that reconnects wakes one
// too, so this only bounds how long a missed event can leave an endpoint stale.
func (a *Authority) idleRefreshDelay() time.Duration {
	base := cmp.Or(a.options.IdleRefresh, IdleRefresh)
	var random [1]byte
	if _, err := rand.Read(random[:]); err != nil {
		return base
	}
	return base*3/4 + time.Duration(uint64(random[0])*uint64(base/2)/255)
}

// refreshDelay never extends signed validity and avoids a busy loop when the
// issuer repeatedly returns a configuration at the end of its grant lifetime.
// A renewal is due with half of the remaining life of the configuration and of the signed regional candidate
// set left, as Teleport announces at two thirds of a TTL (lib/srv/heartbeatv2.go) and not in its last seconds:
// a timer that fires late (a frozen host, coalesced timers) still lands inside the validity.
func (a *Authority) refreshDelay(cadence time.Duration) time.Duration {
	for _, expiry := range []int64{a.expiresAt.Load(), a.regionalExpiresAt()} {
		// Past exp (Paperboat unreachable) the configuration stays in force; retry at the normal cadence
		// instead of every 100 ms.
		if expiry == 0 {
			continue
		}
		if due := serverclock.Until(time.Unix(expiry, 0)) / 2; due > 0 && due < cadence {
			cadence = due
		}
	}
	if a.expiresAt.Load() == 0 && cadence > time.Second {
		cadence = time.Second
	}
	if cadence < 100*time.Millisecond {
		return 100 * time.Millisecond
	}
	return cadence
}

// regionalExpiresAt is when the held regional candidate set expires, or 0 without one.
func (a *Authority) regionalExpiresAt() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.regional == nil {
		return 0
	}
	return a.regional.ExpiresAt
}
