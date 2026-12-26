package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
)

// Refused helper-identity renewals (rehearsal 2026-11-30: stale pb copies on one home network sent about one refused
// renewal a second; their 401s used up that network's sign-in budget, so neighbours' real sign-ins were answered 429).
//
// A renewal whose proof names a helper is charged to a bucket of its own, keyed by the client network and the helper the
// proof claims, never to the network's sign-in budget: one broken machine slows only itself. The key includes the
// network, so a forged proof naming another machine can only slow that machine's renewals from the forger's own
// network. Over budget the answer is 429 with Retry-After, before any database work. Renewals with no readable
// helper claim keep the network failure bucket (guessing protection unchanged).
//
// The answer to a refused renewal is final: 401 needs_login, which clients treat as "stop, sign in again". Log lines
// for one key are sampled after the first few, every refusal still counts (renewalRefusalsTotal), and a key that keeps
// being refused raises one alert an hour naming the machine (GlitchTip through supportreport), so a storm is visible
// without packet captures.
const (
	renewalNeedsLoginCode    = "needs_login"
	renewalNeedsLoginMessage = "This machine's credential is no longer accepted. Sign in again: run pb pair on the machine."
	defaultRetryAfter        = "60"

	// A real machine renews about once an hour; three refusals at once, then one a minute, is plenty to recover from a
	// blip and caps a stale copy at about one database lookup a minute.
	renewalFailuresPerMinute = 1
	renewalFailuresBurst     = 3
	renewalFailureKeys       = 50_000

	renewalLoggedPerKey  = 3   // log lines per key before sampling
	renewalLogEvery      = 100 // then one line per this many refusals
	renewalAlertAfter    = 20  // refusals of one key inside renewalAlertWindow raise the alert
	renewalAlertWindow   = 10 * time.Minute
	renewalAlertInterval = time.Hour
)

var renewalRefusalsTotal atomic.Int64

type renewalRefusals struct {
	limiter *ratelimit.Limiter
	now     func() time.Time
	alert   func(ctx context.Context, helperID string, refusals int)

	mu   sync.Mutex
	keys map[string]*renewalRefusalKey
}

type renewalRefusalKey struct {
	total         int
	windowStart   time.Time
	windowCount   int
	alertedAt     time.Time
	lastRefusalAt time.Time
}

func newRenewalRefusals(now func() time.Time, alert func(context.Context, string, int)) *renewalRefusals {
	if now == nil {
		now = time.Now
	}
	if alert == nil {
		alert = alertRenewalStorm
	}
	return &renewalRefusals{limiter: ratelimit.NewWithClock(renewalFailuresPerMinute, renewalFailuresBurst, renewalFailureKeys, now), now: now, alert: alert, keys: map[string]*renewalRefusalKey{}}
}

type quietRefusalKey struct{}

// quietly marks a request whose refusal is a plain answer ("none"): no log line and no support record.
func quietly(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), quietRefusalKey{}, true))
}

// quietRefusal reports whether this request's refusal log lines are sampled out (the refusal is still counted).
func quietRefusal(r *http.Request) bool {
	quiet, _ := r.Context().Value(quietRefusalKey{}).(bool)
	return quiet
}

// serve handles a renewal whose proof names a helper and reports true; false leaves the request to the network
// failure bucket.
func (t *renewalRefusals) serve(w http.ResponseWriter, r *http.Request, next http.Handler) bool {
	proof, err := base64url.Decode(r.Header.Get("X-Paperboat-Machine-Proof"))
	if err != nil {
		return false
	}
	helperID, ok := controlplane.RenewalProofHelperID(proof)
	if !ok {
		return false
	}
	sum := sha256.Sum256([]byte(helperID))
	key := "renewal-failure:" + limitedAddress(r) + ":" + hex.EncodeToString(sum[:12])
	ctx := context.WithValue(r.Context(), quietRefusalKey{}, !t.logged(key))
	if allowed, wait := t.limiter.Check(key); !allowed {
		t.refused(ctx, key, helperID)
		writeRateLimited(w, r.WithContext(ctx), wait)
		return true
	}
	recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	next.ServeHTTP(recorder, r.WithContext(ctx))
	if recorder.status >= 400 && recorder.status < 500 {
		t.limiter.Allow(key)
		t.refused(ctx, key, helperID)
	} else if recorder.status < 300 {
		t.mu.Lock()
		delete(t.keys, key)
		t.mu.Unlock()
	}
	return true
}

// logged reports whether the next refusal of key is logged: the first few, then one in renewalLogEvery.
func (t *renewalRefusals) logged(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	entry := t.keys[key]
	return entry == nil || entry.total < renewalLoggedPerKey || entry.total%renewalLogEvery == 0
}

func (t *renewalRefusals) refused(ctx context.Context, key, helperID string) {
	renewalRefusalsTotal.Add(1)
	now := t.now()
	t.mu.Lock()
	entry := t.keys[key]
	if entry == nil {
		if len(t.keys) >= renewalFailureKeys {
			for old, e := range t.keys { // bounded: drop the quietest keys first
				if now.Sub(e.lastRefusalAt) > renewalAlertWindow || len(t.keys) >= renewalFailureKeys {
					delete(t.keys, old)
				}
				if len(t.keys) < renewalFailureKeys*9/10 {
					break
				}
			}
		}
		entry = &renewalRefusalKey{windowStart: now}
		t.keys[key] = entry
	}
	entry.total++
	entry.lastRefusalAt = now
	if now.Sub(entry.windowStart) > renewalAlertWindow {
		entry.windowStart, entry.windowCount = now, 0
	}
	entry.windowCount++
	fire := entry.windowCount >= renewalAlertAfter && (entry.alertedAt.IsZero() || now.Sub(entry.alertedAt) >= renewalAlertInterval)
	if fire {
		entry.alertedAt = now
	}
	count := entry.windowCount
	t.mu.Unlock()
	if fire {
		t.alert(ctx, helperID, count)
	}
}

var errRenewalStorm = errors.New("a machine keeps renewing a refused credential")

func alertRenewalStorm(ctx context.Context, helperID string, refusals int) {
	slog.WarnContext(ctx, "renewal_refusal_storm", "helper_id", helperID, "refusals", refusals, "window", renewalAlertWindow.String())
	supportreport.CaptureFromContext(context.WithoutCancel(ctx), "paperboat-server", "identity_renewal", "http_handler", "renewal_refusal_storm", errRenewalStorm)
}
