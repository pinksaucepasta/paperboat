package enrollment

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/backoff"
)

// A renewal the server refuses with 401 (and a Date within a minute of our clock) will be refused again: the machine
// was removed or its credential revoked (prod 2026-11-11: six orphan daemons retried every ~65 s for hours; rehearsal
// 2026-11-30: stale copies on one network sent about one refused renewal a second). The refusal is written to the state
// root against the credential it was for, and every process (the daemon, a restarted one, a one-shot pb command)
// reads it before any renewal: no renewal request is made for that credential again. Pairing or signing in again
// writes a new credential, which the record does not match. Transient failures back off from the first one, doubling
// with jitter to a cap (shared/backoff) and honoring Retry-After; the schedule is written to the state root too, so
// a new process waits out the window an earlier one opened.
const (
	renewalRefusedFile    = "renewal-refused.json"
	renewalBackoffFile    = "renewal-backoff.json"
	renewalBackoffStart   = 5 * time.Second
	renewalBackoffMaximum = 2 * time.Minute // well inside RenewBefore: a credential still has time to be renewed
	// renewalRetryAfterMaximum bounds a server's Retry-After, so a wrong header cannot stop renewal past expiry.
	renewalRetryAfterMaximum = 5 * time.Minute // Tailscale control/controlclient auto.go maxRetryWindow
	renewalStateFileMaximum  = 4096
)

type renewalRefusal struct {
	HelperID         string    `json:"helper_id"`
	CredentialSHA256 string    `json:"credential_sha256"`
	At               time.Time `json:"at"`
}

func refusalFor(identity RuntimeIdentity) renewalRefusal {
	sum := sha256.Sum256([]byte(identity.Credential))
	return renewalRefusal{HelperID: identity.HelperID, CredentialSHA256: hex.EncodeToString(sum[:])}
}

func (r renewalRefusal) matches(identity RuntimeIdentity) bool {
	want := refusalFor(identity)
	return r.HelperID == want.HelperID && r.CredentialSHA256 == want.CredentialSHA256
}

// refusals and backoffs are per state root: several token sources are built over one identity (the machine-control
// source builds one per recovery), and all of them share what the control plane said. The files share it with other
// processes.
var (
	refusals   sync.Map // state root -> renewalRefusal
	backoffs   sync.Map // state root -> *renewalBackoff
	backoffNow = time.Now
)

func readStateFile(root, name string, into any) bool {
	body, err := os.ReadFile(filepath.Join(root, name))
	return err == nil && len(body) <= renewalStateFileMaximum && json.Unmarshal(body, into) == nil
}

func writeStateFile(root, name string, value any) {
	if encoded, err := json.Marshal(value); err == nil { // best effort: the in-process record still holds
		_ = atomicfile.Write(filepath.Join(root, name), encoded, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
	}
}

func recordRenewalRefusal(ctx context.Context, root string, identity RuntimeIdentity, refusal error) {
	if renewalRefused(root, identity) {
		return // already recorded (another source or process): reported once
	}
	record := refusalFor(identity)
	record.At = backoffNow().UTC()
	refusals.Store(root, record)
	writeStateFile(root, renewalRefusedFile, record)
	if reporter := errorreport.Current(); reporter != nil {
		reporter.ObserveFailure(ctx, "paperboat-daemon", "identity_renewal", "control_request", "control_request_failed", refusal)
	}
}

// renewalRefused reports whether a renewal for exactly this credential was refused, by this process or any other.
func renewalRefused(root string, identity RuntimeIdentity) bool {
	if recorded, ok := refusals.Load(root); ok && recorded.(renewalRefusal).matches(identity) {
		return true
	}
	var recorded renewalRefusal
	if readStateFile(root, renewalRefusedFile, &recorded) && recorded.matches(identity) {
		refusals.Store(root, recorded)
		return true
	}
	return false
}

func clearRenewalRefusal(root string) {
	refusals.Delete(root)
	_ = os.Remove(filepath.Join(root, renewalRefusedFile))
}

// RenewalRefused is what pb doctor and pb status ask: the control plane refused this machine's credential and no
// process renews it any more, so the machine must sign in (pair) again.
func RenewalRefused(root string, now time.Time) bool {
	identity, err := LoadRuntimeIdentityForRenewal(root, now)
	if err != nil {
		return false
	}
	var recorded renewalRefusal
	return readStateFile(root, renewalRefusedFile, &recorded) && recorded.matches(identity)
}

// refusedRenewalError is the observed 401, returned without a request so callers classify it as before (a removed
// machine reads as refused, not as an unreachable control plane).
func refusedRenewalError() error {
	return renewalRefusedError{errorreport.HTTPStatusFailure(&http.Response{StatusCode: http.StatusUnauthorized})}
}

// ErrRenewalRefused matches the terminal 401 refusal above (and its repeats while held): the machine was removed or
// its credential revoked. The error keeps the refusal's own message and HTTP status.
var ErrRenewalRefused = errors.New("machine credential renewal refused")

type renewalRefusedError struct{ error }

func (e renewalRefusedError) Unwrap() error      { return e.error }
func (renewalRefusedError) Is(target error) bool { return target == ErrRenewalRefused }

type renewalBackoff struct {
	mu       sync.Mutex
	root     string
	failures int
	retryAt  time.Time
	last     error
}

type renewalBackoffRecord struct {
	Failures int       `json:"failures"`
	RetryAt  time.Time `json:"retry_at"`
}

var errRenewalBackingOff = errors.New("identity renewal is backing off after failed attempts")

func backoffFor(root string) *renewalBackoff {
	value, _ := backoffs.LoadOrStore(root, &renewalBackoff{root: root})
	return value.(*renewalBackoff)
}

// load merges the window another process wrote: the later one wins.
func (b *renewalBackoff) load() {
	var record renewalBackoffRecord
	if readStateFile(b.root, renewalBackoffFile, &record) && record.RetryAt.After(b.retryAt) && record.Failures > 0 {
		// A window far beyond anything we write is a broken file, not a schedule.
		if record.RetryAt.Sub(backoffNow()) <= renewalRetryAfterMaximum*3/2 {
			b.failures, b.retryAt = max(b.failures, record.Failures), record.RetryAt
		}
	}
}

// wait returns the last failure while the retry window is open, so no request is made.
func (b *renewalBackoff) wait() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.load()
	if backoffNow().Before(b.retryAt) {
		if b.last == nil {
			return unavailableEnrollment(errRenewalBackingOff)
		}
		return unavailableEnrollment(b.last)
	}
	return nil
}

// fail opens a retry window from the first failure: doubling with jitter, never shorter than the server's Retry-After.
// A first failure that corrected the clock (clockAnswer) is retried at once: the next proof is signed with the
// server's time.
func (b *renewalBackoff) fail(err error, retryAfter time.Duration, clockAnswer bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.load()
	b.failures++
	b.last = err
	delay := backoff.Retry(b.failures, renewalBackoffStart, renewalBackoffMaximum)
	if retryAfter > delay {
		delay = min(retryAfter, renewalRetryAfterMaximum) + backoff.Jitter(renewalBackoffStart)/2
	}
	if clockAnswer && b.failures == 1 && retryAfter <= 0 {
		delay = 0
	}
	b.retryAt = backoffNow().Add(delay)
	writeStateFile(b.root, renewalBackoffFile, renewalBackoffRecord{Failures: b.failures, RetryAt: b.retryAt.UTC()})
}

// failed reports whether this attempt follows failed ones (a retry after backoff).
func (b *renewalBackoff) failed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.failures > 0
}

func (b *renewalBackoff) succeed(root string) {
	clearRenewalRefusal(root)
	b.mu.Lock()
	b.failures, b.last, b.retryAt = 0, nil, time.Time{}
	_ = os.Remove(filepath.Join(root, renewalBackoffFile))
	b.mu.Unlock()
}

// retryAfter reads a Retry-After header (seconds or an HTTP date); 0 when absent or unusable.
func retryAfter(response *http.Response, now time.Time) time.Duration {
	value := strings.TrimSpace(response.Header.Get("Retry-After"))
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds <= 0 {
			return 0
		}
		return min(time.Duration(min(seconds, 86400))*time.Second, renewalRetryAfterMaximum)
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return min(at.Sub(now), renewalRetryAfterMaximum)
	}
	return 0
}
