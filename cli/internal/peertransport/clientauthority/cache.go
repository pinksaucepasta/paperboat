package clientauthority

import (
	"context"
	"crypto/ed25519"
	"errors"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/peertransport/endpointidentity"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

type cacheKey struct {
	account, client, machine string
	generation               uint64
}

type cacheEntry struct {
	authority   Authority
	refreshedAt time.Time
}

const trustRefreshInterval = 15 * time.Second

// localCertificateMargin: ResolveLocal answers from the cached local identity while its certificate
// has more than this left, and one background refresh replaces an entry older than
// trustRefreshInterval. The identity stays usable until revoked or replaced, not until it ages: with
// Paperboat unreachable a wait for the server hung every new session (F21-01, a staging relay-only
// cut failed every exec from ~2 min). Only a certificate about to expire makes resolution wait.
const localCertificateMargin = 2 * time.Minute

// localRefreshTimeout bounds one background local refresh.
const localRefreshTimeout = 30 * time.Second

// Cache retains endpoint authority metadata for the daemon lifetime. It never
// owns a carrier; machine-specific transport state is created only by an
// active consumer.
type Cache struct {
	mu         sync.Mutex
	entries    map[cacheKey]cacheEntry
	refreshing map[cacheKey]bool
	// resolveLocal is ResolveLocal; tests replace it to count and pace control-plane work.
	resolveLocal func(context.Context, Request) (Authority, error)
	// resolveSaved is ResolveSavedLocal: the identity last verified with Paperboat, from disk.
	resolveSaved func(Request) (Authority, error)
}

func NewCache() *Cache {
	return &Cache{entries: make(map[cacheKey]cacheEntry), refreshing: make(map[cacheKey]bool), resolveLocal: ResolveLocal, resolveSaved: ResolveSavedLocal}
}

func (c *Cache) Resolve(ctx context.Context, request Request) (Authority, error) {
	if c == nil {
		return Resolve(ctx, request)
	}
	key := cacheKey{account: request.AccountID, client: request.CLIClientSessionID, machine: request.MachineID, generation: request.MachineGeneration}
	now := request.Now.UTC()
	c.mu.Lock()
	if cached, ok := c.entries[key]; ok && cacheAge(now, cached.refreshedAt) < trustRefreshInterval &&
		cached.authority.MachineCertificate.Claims.ExpiresAt.After(now.Add(time.Second)) &&
		cached.authority.LocalCertificate.Claims.ExpiresAt.After(now.Add(time.Second)) {
		clone := cloneAuthority(cached.authority)
		c.mu.Unlock()
		return clone, nil
	}
	c.mu.Unlock()
	resolved, err := Resolve(ctx, request)
	if err != nil {
		return Authority{}, err
	}
	c.mu.Lock()
	if previous, ok := c.entries[key]; ok {
		previous.authority.Clear()
	}
	c.entries[key] = cacheEntry{authority: cloneAuthority(resolved), refreshedAt: now}
	c.mu.Unlock()
	return resolved, nil
}

// ResolveLocal caches this endpoint's own verified identity. Remote peers, including a
// teammate's shared machine, are authenticated by the native network bindings, so no machine
// is named here and nothing account-private to its owner is read.
func (c *Cache) ResolveLocal(ctx context.Context, request Request) (Authority, error) {
	if c == nil {
		return ResolveLocal(ctx, request)
	}
	key := cacheKey{account: request.AccountID, client: request.CLIClientSessionID}
	now := request.Now.UTC()
	c.mu.Lock()
	if cached, ok := c.entries[key]; ok &&
		cached.authority.LocalCertificate.Claims.ExpiresAt.After(now.Add(time.Second)) {
		age := cacheAge(now, cached.refreshedAt)
		if age < trustRefreshInterval || cached.authority.LocalCertificate.Claims.ExpiresAt.After(now.Add(localCertificateMargin)) {
			if age >= trustRefreshInterval && !c.refreshing[key] {
				c.refreshing[key] = true
				go c.refreshLocal(key, request)
			}
			clone := cloneAuthority(cached.authority)
			c.mu.Unlock()
			return clone, nil
		}
	}
	c.mu.Unlock()
	// Nothing cached since this daemon started: serve the identity last verified with Paperboat at once and confirm it
	// in the background (a refusal there drops it), so a restart while Paperboat is unreachable is like a sleep and
	// a dropped API port cannot hold the caller (F21-01). A certificate close to expiry waits for the renewal below.
	if saved, err := c.resolveSaved(request); err == nil && saved.LocalCertificate.Claims.ExpiresAt.After(now.Add(localCertificateMargin)) {
		c.mu.Lock()
		if _, ok := c.entries[key]; !ok {
			c.entries[key] = cacheEntry{authority: cloneAuthority(saved), refreshedAt: now.Add(-trustRefreshInterval)}
		}
		if !c.refreshing[key] {
			c.refreshing[key] = true
			go c.refreshLocal(key, request)
		}
		c.mu.Unlock()
		return saved, nil
	} else if err == nil {
		saved.Clear()
	}
	resolved, err := c.resolveLocal(ctx, request)
	if err != nil {
		// With Paperboat unreachable or overloaded (408/429/5xx, the answers refreshLocal keeps the entry on) the
		// verified identity stays usable until its certificate ends, so sessions between paired machines keep
		// starting (F21-11). Only a refusal (401/403/404/410) reaches the caller.
		if api.Unreachable(err) || transientServerFailure(err) {
			c.mu.Lock()
			cached, ok := c.entries[key]
			if ok && cached.authority.LocalCertificate.Claims.ExpiresAt.After(now.Add(time.Second)) {
				clone := cloneAuthority(cached.authority)
				c.mu.Unlock()
				return clone, nil
			}
			c.mu.Unlock()
		}
		return Authority{}, err
	}
	c.storeLocal(key, resolved, now)
	return resolved, nil
}

// refreshLocal replaces a stale local identity in the background. An unanswered refresh keeps the
// entry, and so does a 408/429 or a 5xx; a refusal the server answered (401/403/404/410: revoked, signed
// out, removed) drops it, so the next resolution waits for the server and reports the refusal.
func (c *Cache) refreshLocal(key cacheKey, request Request) {
	defer func() {
		c.mu.Lock()
		delete(c.refreshing, key)
		c.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), localRefreshTimeout)
	defer cancel()
	request.Now = serverclock.Now().UTC()
	resolved, err := c.resolveLocal(ctx, request)
	var refused *api.APIError
	if errors.As(err, &refused) && (refused.Status == 401 || refused.Status == 403 || refused.Status == 404 || refused.Status == 410) {
		c.mu.Lock()
		if cached, ok := c.entries[key]; ok {
			cached.authority.Clear()
			delete(c.entries, key)
		}
		c.mu.Unlock()
		// Nor may a restart serve it from disk again.
		if err := request.Store.DeletePeerLocalTrust(request.Issuer, request.AccountID, request.CLIClientSessionID); err != nil {
			diagnosticlog.TryWarn("peer local trust not removed", "error", err)
		}
	}
	if err != nil {
		return
	}
	c.storeLocal(key, resolved, request.Now)
	resolved.Clear()
}

func (c *Cache) storeLocal(key cacheKey, resolved Authority, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if previous, ok := c.entries[key]; ok {
		if at.Before(previous.refreshedAt) {
			return
		}
		previous.authority.Clear()
	}
	c.entries[key] = cacheEntry{authority: cloneAuthority(resolved), refreshedAt: at}
}

func (c *Cache) InvalidateMachine(machineID string) {
	if c == nil || machineID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, authority := range c.entries {
		if key.machine == machineID {
			authority.authority.Clear()
			delete(c.entries, key)
		}
	}
}

func (c *Cache) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, authority := range c.entries {
		authority.authority.Clear()
		delete(c.entries, key)
	}
}

func cloneAuthority(value Authority) Authority {
	return Authority{
		RootPublic:              append(ed25519.PublicKey(nil), value.RootPublic...),
		TrustedKeys:             cloneTrustedKeys(value.TrustedKeys),
		LocalKeys:               cloneKeys(value.LocalKeys),
		LocalCertificate:        value.LocalCertificate,
		LocalCertificateRaw:     append([]byte(nil), value.LocalCertificateRaw...),
		MachineCertificate:      value.MachineCertificate,
		MachineCertificateKeyID: value.MachineCertificateKeyID,
		MachineCertificateRaw:   append([]byte(nil), value.MachineCertificateRaw...),
	}
}

func cloneTrustedKeys(values []endpointidentity.TrustedKey) []endpointidentity.TrustedKey {
	result := make([]endpointidentity.TrustedKey, len(values))
	for i, value := range values {
		result[i] = value
		result[i].PublicKey = append([]byte(nil), value.PublicKey...)
	}
	return result
}

func cloneKeys(value config.PeerIdentityKeys) config.PeerIdentityKeys {
	value.RootPrivate = append([]byte(nil), value.RootPrivate...)
	value.QUICPrivate = append([]byte(nil), value.QUICPrivate...)
	return value
}

// cacheAge is how long ago an entry was refreshed. A refresh stamped after now (the server-adjusted clock moved
// between two reads, or a background refresh read it later than this caller) counts as just refreshed: such an
// entry is the newest there is, and treating it as missing sent the caller to the server and failed it when the
// server did not answer.
func cacheAge(now, refreshedAt time.Time) time.Duration {
	if age := now.Sub(refreshedAt); age > 0 {
		return age
	}
	return 0
}

func transientServerFailure(err error) bool {
	var apiErr *api.APIError
	return errors.As(err, &apiErr) && (apiErr.Status == 408 || apiErr.Status == 429 || apiErr.Status >= 500)
}
