package tunnellease

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// ownerRefusalWindow is how long renewals that the server refuses with 401, 403 or 412 are retried. A host just back
// from sleep is refused (401: its short-lived machine credential expired during the sleep and is not renewed yet;
// 403: its presence is not yet re-established; 412: a readiness step moved the generation) until it is online again,
// a few seconds later (X-26; the 401 ended a background temporary tunnel at once on 2026-11-16). A machine removed from
// Paperboat is told so (machine_not_active) and asks no more.
var ownerRefusalWindow = 2 * time.Minute

// renewAttemptTimeout bounds one renew request of a foreground session, which has no deadline of its own.
const renewAttemptTimeout = 30 * time.Second

func ownerRefusal(err error) bool {
	var refusal *api.APIError
	return errors.As(err, &refusal) && refusal.Code != "machine_not_active" && (refusal.Status == http.StatusUnauthorized ||
		refusal.Status == http.StatusForbidden || refusal.Status == http.StatusPreconditionFailed)
}

// end is the earlier of the lease and user deadlines. bounded is false for a foreground lease (no user
// deadline): it persists for as long as its command runs, however long the machine sleeps, so this machine's
// wall clock passing LeaseDeadline during a sleep must not end it before the first renew after the wake reaches
// the server. Only the server's answer (stopped, expired, owner_disconnected, 404 or a refusal that outlasts
// ownerRefusalWindow) ends it.
func (t LeaseTerm) end() (end time.Time, bounded bool) {
	end = t.LeaseDeadline
	if t.UserDeadline != nil && t.UserDeadline.Before(end) {
		end = *t.UserDeadline
	}
	return end, t.UserDeadline != nil
}

// permanentCheckTimeout bounds the question at a time limit: a temporary tunnel that ended may not stay up longer for it.
const permanentCheckTimeout = 5 * time.Second

// backgroundOwnerGrace keeps the owner session of a served background temporary tunnel past its limit: the temporary tunnel asks first
// (permanentCheckTimeout), and one without a limit on the server renews once more (every 10 s, sent within a second).
const backgroundOwnerGrace = 3 * permanentCheckTimeout

// renewLoop renews until the lease ends. At its time limit it asks the server once more: the tunnel may have been made
// permanent, or got more time, since the last renewal.
func (k *Keeper) renewLoop(ctx context.Context, held *heldLease) error {
	for {
		err := k.renewUntilEnd(ctx, held)
		if !errors.Is(err, ErrLeaseExpired) {
			return err
		}
		askCtx, cancel := context.WithTimeout(ctx, permanentCheckTimeout)
		again := k.renew(askCtx, held)
		cancel()
		if errors.Is(again, ErrLeasePermanent) {
			return again
		}
		if again != nil {
			return err
		}
	}
}

func (k *Keeper) renewUntilEnd(ctx context.Context, held *heldLease) error {
	attempt := 0
	for {
		term := held.current()
		expiresAt, bounded := term.end()
		remaining := expiresAt.Sub(k.config.Now())
		if bounded && remaining <= 0 {
			return ErrLeaseExpired
		}
		// A foreground lease already past its deadline (a wake) renews at once.
		timer := time.NewTimer(max(0, min(renewIntervalFor(held.ownerSessionKind, term.UserDeadline), remaining/2)))
		select {
		case <-timer.C:
		case <-held.renewNow:
			timer.Stop()
			continue // the list moved the time limit
		case <-ctx.Done():
			timer.Stop()
			return nil
		}
		var refusedSince time.Time
		for {
			expiresAt, bounded = held.current().end()
			attemptCtx, cancel := context.WithTimeout(ctx, renewAttemptTimeout)
			if bounded {
				cancel()
				attemptCtx, cancel = context.WithTimeout(ctx, max(0, expiresAt.Sub(k.config.Now())))
			}
			err := k.renew(attemptCtx, held)
			cancel()
			if err == nil {
				attempt = 0
				break
			}
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, ErrLeasePermanent) {
				return err
			}
			// Whatever the renewal answered, a lease now past its deadline has expired.
			if bounded && !expiresAt.After(k.config.Now()) {
				return ErrLeaseExpired
			}
			if !retryableLeaseError(err) {
				if !ownerRefusal(err) {
					return errors.Join(ErrLeaseLost, err)
				}
				if refusedSince.IsZero() {
					refusedSince = k.config.Now()
				}
				if k.config.Now().Sub(refusedSince) >= ownerRefusalWindow {
					return errors.Join(ErrLeaseLost, err)
				}
			}
			delay := reconnectDelay(TunnelLeaseDefaultReconnect, TunnelLeaseMaxReconnect, attempt)
			if bounded {
				delay = min(delay, expiresAt.Sub(k.config.Now()))
			}
			if err := waitReconnect(ctx, delay); err != nil {
				return nil
			}
			attempt++
		}
	}
}

// renew asks once; an answer whose own time limit has passed is an expired lease.
func (k *Keeper) renew(ctx context.Context, held *heldLease) error {
	term, err := k.config.Leases.RenewLease(ctx, held.tunnelID, held.ownerSessionID)
	if err != nil {
		return err
	}
	if end, bounded := term.end(); term.Generation < 1 || end.IsZero() || bounded && !end.After(k.config.Now()) {
		return ErrLeaseExpired
	}
	held.renewed(term)
	k.remember(held)
	return nil
}
